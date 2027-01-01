// Package main provides CLI logging configuration
// Per AI.md PART 32: Logging configuration (lines 42749-42755)
package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/client/clicfg"
	"github.com/apimgr/scourli/src/client/path"
)

var (
	// cliLogger is the structured logger for CLI operations
	logger     *slog.Logger
	loggerOnce sync.Once
	cliLogFile *cliLogWriter
)

// LogConfig holds logging configuration
// Per AI.md PART 32 lines 42749-42755
type LogConfig struct {
	// debug, info, warn, error (default: warn)
	Level string
	// Log file path (empty = {log_dir}/cli.log)
	File string
	// Rotation trigger (default: weekly,50MB)
	Rotate string
	// Rotated-log retention (default: none)
	Keep string
}

// GetLogConfig returns logging configuration from the config store
func GetLogConfig() LogConfig {
	return LogConfig{
		Level:  clicfg.GetString("logging.level"),
		File:   clicfg.GetString("log.file"),
		Rotate: clicfg.GetString("logging.rotate"),
		Keep:   clicfg.GetString("logging.retention"),
	}
}

// InitLogging initializes the CLI logger with configuration
// Per AI.md PART 32: Comprehensive logging with log rotation
func InitLogging() error {
	var initErr error
	loggerOnce.Do(func() {
		cfg := GetLogConfig()

		// Determine log file path
		logPath := cfg.File
		if logPath == "" {
			var logFileErr error
			logPath, logFileErr = path.LogFile()
			if logFileErr != nil {
				initErr = fmt.Errorf("resolve log file: %w", logFileErr)
				return
			}
		}

		// Expand ~ to home directory
		if len(logPath) > 0 && logPath[0] == '~' {
			home, _ := os.UserHomeDir()
			logPath = filepath.Join(home, logPath[1:])
		}

		rotatingWriter, err := newCLILogWriter(logPath, cfg.Rotate, cfg.Keep)
		if err != nil {
			if cfg.File == "" {
				initErr = fmt.Errorf("initialize CLI log rotation: %w", err)
				return
			}
			fmt.Fprintf(os.Stderr, "Warning: cannot use configured log file %q: %v; using the default CLI log file\n", logPath, err)
			logPath, err = path.LogFile()
			if err == nil {
				rotatingWriter, err = newCLILogWriter(logPath, cfg.Rotate, cfg.Keep)
			}
			if err != nil {
				initErr = fmt.Errorf("initialize default CLI log rotation: %w", err)
				return
			}
		}
		cliLogFile = rotatingWriter

		// Parse log level
		// Per AI.md PART 32: debug, info, warn, error (default: warn)
		var level slog.Level
		switch cfg.Level {
		case "debug":
			level = slog.LevelDebug
		case "info":
			level = slog.LevelInfo
		case "warn", "":
			// Default
			level = slog.LevelWarn
		case "error":
			level = slog.LevelError
		default:
			level = slog.LevelWarn
		}

		// Create handler options
		opts := &slog.HandlerOptions{
			Level: level,
		}

		// Keep the CLI log readable with standard text tools.
		handler := slog.NewTextHandler(rotatingWriter, opts)

		// Create logger
		logger = slog.New(handler)

		// Also set as default logger
		slog.SetDefault(logger)
	})
	return initErr
}

// RecordCLIAudit writes a CLI audit event to cli.log and stderr.
func RecordCLIAudit(event string, fields map[string]string) error {
	line := formatCLIAuditLine(event, fields)
	if cliLogFile == nil {
		return fmt.Errorf("CLI audit log is unavailable")
	}
	if _, err := cliLogFile.Write([]byte(line + "\n")); err != nil {
		return fmt.Errorf("write CLI audit log: %w", err)
	}
	if _, err := fmt.Fprintln(os.Stderr, line); err != nil {
		return fmt.Errorf("write CLI audit event to stderr: %w", err)
	}
	return nil
}

func formatCLIAuditLine(event string, fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var line strings.Builder
	fmt.Fprintf(&line, "timestamp=%s event=%s", time.Now().UTC().Format(time.RFC3339Nano), event)
	for _, key := range keys {
		fmt.Fprintf(&line, " %s=%s", key, strconv.Quote(fields[key]))
	}
	return line.String()
}

type cliLogWriter struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	maxBytes int64
	interval string
	keep     string
}

func newCLILogWriter(path, rotate, keep string) (*cliLogWriter, error) {
	if rotate == "" {
		rotate = "weekly,50MB"
	}
	if keep == "" {
		keep = "none"
	}
	w := &cliLogWriter{path: path, keep: strings.ToLower(strings.TrimSpace(keep))}
	parts := strings.Split(rotate, ",")
	for _, part := range parts {
		part = strings.ToLower(strings.TrimSpace(part))
		switch part {
		case "never", "daily", "weekly", "monthly", "yearly":
			w.interval = part
		default:
			size, err := parseCLILogSize(part)
			if err != nil {
				return nil, fmt.Errorf("invalid rotation trigger %q", part)
			}
			w.maxBytes = size
		}
	}
	if w.keep != "none" && w.keep != "forever" {
		if _, err := strconv.Atoi(w.keep); err != nil {
			if _, ageErr := retentionAge(w.keep); ageErr != nil {
				return nil, fmt.Errorf("invalid retention policy %q", keep)
			}
		} else if count, _ := strconv.Atoi(w.keep); count < 0 {
			return nil, fmt.Errorf("invalid retention policy %q", keep)
		}
	}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func parseCLILogSize(value string) (int64, error) {
	unit := int64(1)
	if strings.HasSuffix(value, "mb") {
		unit, value = 1024*1024, strings.TrimSuffix(value, "mb")
	} else if strings.HasSuffix(value, "gb") {
		unit, value = 1024*1024*1024, strings.TrimSuffix(value, "gb")
	} else {
		return 0, fmt.Errorf("unsupported size")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n <= 0 || n > int64(^uint64(0)>>1)/unit {
		return 0, fmt.Errorf("invalid size")
	}
	return n * unit, nil
}

func (w *cliLogWriter) open() error {
	if !filepath.IsAbs(w.path) {
		return fmt.Errorf("log file path must be absolute")
	}
	parentInfo, err := os.Stat(filepath.Dir(w.path))
	if err != nil {
		return fmt.Errorf("inspect log directory: %w", err)
	}
	if !parentInfo.IsDir() {
		return fmt.Errorf("log parent is not a directory")
	}
	file, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	w.file = file
	return nil
}

func (w *cliLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	info, err := w.file.Stat()
	if err != nil {
		return 0, err
	}
	if w.rotationDue(info, int64(len(p)), time.Now().UTC()) {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	return w.file.Write(p)
}

func (w *cliLogWriter) rotationDue(info os.FileInfo, incoming int64, now time.Time) bool {
	if info.Size() > 0 && w.maxBytes > 0 && info.Size()+incoming > w.maxBytes {
		return true
	}
	if info.Size() == 0 || w.interval == "" || w.interval == "never" {
		return false
	}
	modified := info.ModTime().UTC()
	switch w.interval {
	case "daily":
		return modified.Format("2006-01-02") != now.Format("2006-01-02")
	case "weekly":
		return weekStartUTC(modified).Before(weekStartUTC(now))
	case "monthly":
		return modified.Year() != now.Year() || modified.Month() != now.Month()
	case "yearly":
		return modified.Year() != now.Year()
	default:
		return false
	}
}

func weekStartUTC(t time.Time) time.Time {
	t = t.UTC()
	daysSinceMonday := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-daysSinceMonday, 0, 0, 0, 0, time.UTC)
}

func (w *cliLogWriter) rotate() error {
	if err := w.file.Close(); err != nil {
		return err
	}
	archive := w.path + "." + time.Now().UTC().Format("20060102-150405.000000000")
	if err := os.Rename(w.path, archive); err != nil {
		return err
	}
	if w.keep == "none" {
		if err := os.Remove(archive); err != nil {
			return err
		}
	} else if w.keep != "forever" {
		if err := w.pruneArchives(); err != nil {
			return err
		}
	}
	return w.open()
}

func (w *cliLogWriter) pruneArchives() error {
	archives, err := filepath.Glob(w.path + ".*")
	if err != nil {
		return err
	}
	sort.Strings(archives)
	if age, ageErr := retentionAge(w.keep); ageErr == nil && age > 0 {
		cutoff := time.Now().UTC().Add(-age)
		for _, archive := range archives {
			info, statErr := os.Stat(archive)
			if statErr == nil && info.ModTime().Before(cutoff) {
				if err := os.Remove(archive); err != nil {
					return err
				}
			}
		}
		return nil
	}
	keep, countErr := strconv.Atoi(w.keep)
	if countErr == nil {
		for len(archives) > keep {
			if err := os.Remove(archives[0]); err != nil {
				return err
			}
			archives = archives[1:]
		}
	}
	return nil
}

func retentionAge(value string) (time.Duration, error) {
	if len(value) < 2 {
		return 0, fmt.Errorf("invalid duration")
	}
	amount, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || amount < 1 {
		return 0, fmt.Errorf("invalid duration")
	}
	var unit time.Duration
	switch value[len(value)-1] {
	case 'd':
		unit = 24 * time.Hour
	case 'w':
		unit = 7 * 24 * time.Hour
	case 'm':
		unit = 30 * 24 * time.Hour
	default:
		return 0, fmt.Errorf("invalid duration unit")
	}
	return time.Duration(amount) * unit, nil
}

// Logger returns the CLI logger
func Logger() *slog.Logger {
	if logger == nil {
		// Fallback to stderr if not initialized
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return logger
}

// LogDebug logs a debug message
func LogDebug(msg string, args ...any) {
	Logger().Debug(msg, args...)
}

// LogInfo logs an info message
func LogInfo(msg string, args ...any) {
	Logger().Info(msg, args...)
}

// LogWarn logs a warning message
func LogWarn(msg string, args ...any) {
	Logger().Warn(msg, args...)
}

// LogError logs an error message
func LogError(msg string, args ...any) {
	Logger().Error(msg, args...)
}

// multiWriter creates a writer that writes to multiple destinations
type multiWriter struct {
	writers []io.Writer
}

func (mw *multiWriter) Write(p []byte) (n int, err error) {
	for _, w := range mw.writers {
		n, err = w.Write(p)
		if err != nil {
			return
		}
	}
	return len(p), nil
}
