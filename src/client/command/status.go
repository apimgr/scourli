// Package cmd implements CLI commands for the search client
// Per AI.md PART 32: --status command for health check
package cmd

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	commonformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/i18n"
)

// ErrUnhealthy is returned by runStatus when the server reports an unhealthy
// state or the health endpoint cannot be reached. main() converts this sentinel
// into os.Exit(1) so that os.Exit never appears outside of main().
var ErrUnhealthy error = localizedSentinel("server is unhealthy")

// statusCmd is the "status" subcommand, registered on the root command.
var statusCmd = newStatusCommand()

// newStatusCommand constructs the status subcommand using the stdlib-flag
// command tree, preserving the previous cobra metadata and behavior.
func newStatusCommand() *command {
	return &command{
		Use:   "status",
		Short: "Check server status and health",
		Long: `Check server status and health.
Exits with code 0 if healthy, 1 if unhealthy.

Examples:
  ` + getBinaryName() + ` status
  ` + getBinaryName() + ` status --output json`,
		run: func(args []string) error {
			return runStatus()
		},
	}
}

func init() {
	rootCmd.addCommand("status", statusCmd)
}

// statusView converts the status payload into the format-agnostic view used by
// every output format. Nested check maps are flattened into "check.NAME" rows
// so the table and csv formats stay one value per row.
func statusView(data map[string]interface{}) view {
	keys := make([]string, 0, len(data))
	for k := range data {
		if k != "checks" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	rows := make([][]string, 0, len(data))
	for _, k := range keys {
		rows = append(rows, []string{k, statusDisplayValue(k, data[k])})
	}
	if checks, ok := data["checks"].(map[string]interface{}); ok {
		flattenHealthFields(&rows, "check", checks)
	}

	plain := make([]string, 0, len(rows))
	for _, r := range rows {
		plain = append(plain, r[0]+"="+r[1])
	}
	return view{
		Data:    data,
		Headers: []string{"FIELD", "VALUE"},
		Rows:    rows,
		Plain:   plain,
	}
}

func statusDisplayValue(key string, value interface{}) string {
	if key == "uptime" {
		if raw, ok := value.(string); ok {
			if duration, err := parseStatusUptime(raw); err == nil {
				return formatStatusDuration(duration)
			}
		}
		return fmt.Sprintf("%v", value)
	}
	if key != "response_time" {
		return fmt.Sprintf("%v", value)
	}
	milliseconds, ok := value.(int64)
	if !ok {
		return fmt.Sprintf("%v", value)
	}
	return formatStatusDuration(time.Duration(milliseconds) * time.Millisecond)
}

func formatStatusDuration(value time.Duration) string {
	manager, err := i18n.CachedDefaultManager()
	if err != nil || manager == nil {
		return commonformat.Duration(value, "en", nil)
	}
	lang := manager.DefaultLanguage()
	return commonformat.Duration(value, lang, manager.PluralTranslator(lang))
}

func parseStatusUptime(value string) (time.Duration, error) {
	if parsed, err := time.ParseDuration(value); err == nil {
		return parsed, nil
	}
	var result time.Duration
	for _, part := range strings.Fields(value) {
		if len(part) < 2 {
			return 0, fmt.Errorf("invalid uptime")
		}
		amount, err := strconv.ParseInt(part[:len(part)-1], 10, 64)
		if err != nil || amount < 0 {
			return 0, fmt.Errorf("invalid uptime")
		}
		var unit time.Duration
		switch part[len(part)-1] {
		case 'd':
			unit = 24 * time.Hour
		case 'h':
			unit = time.Hour
		case 'm':
			unit = time.Minute
		case 's':
			unit = time.Second
		default:
			return 0, fmt.Errorf("invalid uptime")
		}
		if amount > int64((time.Duration(1<<63-1)-result)/unit) {
			return 0, fmt.Errorf("uptime is out of range")
		}
		result += time.Duration(amount) * unit
	}
	return result, nil
}

func flattenHealthFields(rows *[][]string, prefix string, values map[string]interface{}) {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		key := prefix + "." + name
		if nested, ok := values[name].(map[string]interface{}); ok {
			flattenHealthFields(rows, key, nested)
			continue
		}
		value := values[name]
		if enabled, ok := value.(bool); ok {
			value = boolCell(enabled)
		}
		*rows = append(*rows, []string{key, fmt.Sprintf("%v", value)})
	}
}

func runStatus() error {
	// Initialize client if not already done
	if apiClient == nil {
		if err := initClient(); err != nil {
			return err
		}
	}

	// Measure response time
	start := time.Now()
	health, err := apiClient.Health()
	elapsed := time.Since(start)

	if err != nil {
		// Transport and API errors flow to main, which prints them on stderr and
		// preserves their specific exit code. They are never rendered as data on
		// stdout.
		return err
	}

	data := map[string]interface{}{
		"status":        health.Status,
		"version":       health.Version,
		"uptime":        health.Uptime,
		"response_time": elapsed.Milliseconds(),
		"checks":        health.Checks,
	}
	if err := render(getOutputFormat(), statusView(data)); err != nil {
		return err
	}

	// Return ErrUnhealthy when status is not ok/healthy so main() can call os.Exit(1)
	if health.Status != "ok" && health.Status != "healthy" {
		return ErrUnhealthy
	}
	return nil
}
