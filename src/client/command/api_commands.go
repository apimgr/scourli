package cmd

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/client/api"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/config"
)

// registerAPICommands wires every server API operation to a subcommand.
// Per AI.md PART 32: "CLI must work 100% with entire server functionality" —
// each operation exposed by src/client/api has a matching command here.
func registerAPICommands() {
	rootCmd.addCommand("search", newSearchCommand())
	rootCmd.addCommand("health", newHealthCommand())
	rootCmd.addCommand("info", newInfoCommand())
	rootCmd.addCommand("engines", newEnginesCommand())
	rootCmd.addCommand("categories", newCategoriesCommand())
	rootCmd.addCommand("bangs", newBangsCommand())
	rootCmd.addCommand("widgets", newWidgetsCommand())
	rootCmd.addCommand("widget", newWidgetCommand())
	rootCmd.addCommand("instant", newInstantCommand())
	rootCmd.addCommand("answer", newAnswerCommand())
	rootCmd.addCommand("related", newRelatedCommand())
	rootCmd.addCommand("autocomplete", newAutocompleteCommand())
	rootCmd.addCommand("preferences", newPreferencesCommand())
	rootCmd.addCommand("alerts", newAlertsCommand())
	rootCmd.addCommand("metrics", newMetricsCommand())
}

func init() {
	registerAPICommands()
}

// withClient initializes the shared API client before running fn.
func withClient(fn func(c *api.Client) error) error {
	if apiClient == nil {
		if err := initClient(); err != nil {
			return err
		}
	}
	return fn(apiClient)
}

// requireArg returns the joined positional arguments or a usage error.
func requireArg(args []string, what string) (string, error) {
	joined := strings.TrimSpace(strings.Join(args, " "))
	if joined == "" {
		return "", fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("{argument} is required", "argument", what))
	}
	return joined, nil
}

// stringListView renders a flat list of strings under a single column.
func stringListView(header string, items []string) view {
	rows := make([][]string, 0, len(items))
	for _, s := range items {
		rows = append(rows, []string{s})
	}
	return view{Data: items, Headers: []string{header}, Rows: rows, Plain: items}
}

func newSearchCommand() *command {
	return &command{
		Use:   "search [query]",
		Short: "Search the index",
		Long: `Search the index and print the results.

Examples:
  ` + getBinaryName() + ` search golang generics
  ` + getBinaryName() + ` search golang --output json --limit 25`,
		run: func(args []string) error {
			query, err := requireArg(args, "a search query")
			if err != nil {
				return err
			}
			return runSearch(query)
		},
	}
}

func newHealthCommand() *command {
	return &command{
		Use:   "health",
		Short: "Show the server health report",
		Long: `Show the extended server health report, including build info,
enabled features, dependency checks and request statistics.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				h, err := c.Health()
				if err != nil {
					return err
				}
				rows := [][]string{
					{"status", h.Status},
					{"version", h.Version},
					{"go_version", h.GoVersion},
					{"mode", h.Mode},
					{"uptime", statusDisplayValue("uptime", h.Uptime)},
				}
				if h.Build != nil {
					rows = append(rows, []string{"commit", h.Build.Commit}, []string{"build_date", formatClientDateTime(h.Build.Date)})
				}
				flattenHealthFields(&rows, "feature", h.Features)
				flattenHealthFields(&rows, "check", h.Checks)
				if h.Stats != nil {
					rows = append(rows,
						[]string{"requests_total", strconv.FormatInt(h.Stats.RequestsTotal, 10)},
						[]string{"active_connections", strconv.Itoa(h.Stats.ActiveConnections)},
					)
				}
				plain := make([]string, 0, len(rows))
				for _, r := range rows {
					plain = append(plain, r[0]+"="+r[1])
				}
				return render(getOutputFormat(), view{
					Data:    h,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   plain,
				})
			})
		},
	}
}

func newInfoCommand() *command {
	return &command{
		Use:   "info",
		Short: "Show server information",
		Long:  `Show the server name, version, health, mode, uptime and feature state.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				info, err := c.Health()
				if err != nil {
					return err
				}
				rows := [][]string{
					{"name", info.Project.Name},
					{"version", info.Version},
					{"status", info.Status},
					{"mode", info.Mode},
					{"uptime", statusDisplayValue("uptime", info.Uptime)},
				}
				for name, value := range info.Features {
					rows = append(rows, []string{"feature." + name, fmt.Sprint(value)})
				}
				plain := make([]string, 0, len(rows))
				for _, r := range rows {
					plain = append(plain, r[0]+"="+r[1])
				}
				return render(getOutputFormat(), view{
					Data:    info,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   plain,
				})
			})
		},
	}
}

func newEnginesCommand() *command {
	return &command{
		Use:   "engines [id]",
		Short: "List search engines or show one engine",
		Long: `List the configured search engines, or show a single engine by id.

Examples:
  ` + getBinaryName() + ` engines
  ` + getBinaryName() + ` engines duckduckgo --output json`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				if len(args) > 0 && args[0] != "" {
					e, err := c.GetEngineByID(args[0])
					if err != nil {
						return err
					}
					rows := [][]string{
						{"id", e.ID},
						{"name", e.Name},
						{"enabled", boolCell(e.Enabled)},
						{"priority", strconv.Itoa(e.Priority)},
						{"categories", strings.Join(e.Categories, ",")},
						{"description", e.Description},
						{"homepage", e.Homepage},
					}
					plain := make([]string, 0, len(rows))
					for _, r := range rows {
						plain = append(plain, r[0]+"="+r[1])
					}
					return render(getOutputFormat(), view{
						Data:    e,
						Headers: []string{"FIELD", "VALUE"},
						Rows:    rows,
						Plain:   plain,
					})
				}

				engines, err := c.GetEngines()
				if err != nil {
					return err
				}
				rows := make([][]string, 0, len(engines))
				plain := make([]string, 0, len(engines))
				for _, e := range engines {
					rows = append(rows, []string{
						e.ID, e.Name, boolCell(e.Enabled),
						strconv.Itoa(e.Priority), strings.Join(e.Categories, ","),
					})
					plain = append(plain, e.ID)
				}
				return render(getOutputFormat(), view{
					Data:    engines,
					Headers: []string{"ID", "NAME", "ENABLED", "PRIORITY", "CATEGORIES"},
					Rows:    rows,
					Plain:   plain,
					Footer:  localizedCLITextf("Total: {count} engines", "count", len(engines)),
				})
			})
		},
	}
}

func newCategoriesCommand() *command {
	return &command{
		Use:   "categories",
		Short: "List search categories",
		Long:  `List the search categories supported by the server.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				cats, err := c.GetCategories()
				if err != nil {
					return err
				}
				rows := make([][]string, 0, len(cats))
				plain := make([]string, 0, len(cats))
				for _, cat := range cats {
					rows = append(rows, []string{cat.ID, cat.Name, cat.Description})
					plain = append(plain, cat.ID)
				}
				return render(getOutputFormat(), view{
					Data:    cats,
					Headers: []string{"ID", "NAME", "DESCRIPTION"},
					Rows:    rows,
					Plain:   plain,
					Footer:  localizedCLITextf("Total: {count} categories", "count", len(cats)),
				})
			})
		},
	}
}

func newBangsCommand() *command {
	return &command{
		Use:   "bangs [filter]",
		Short: "List bang shortcuts",
		Long: `List the bang shortcuts, optionally filtered by a substring match on
the shortcut, name or category.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				bangs, err := c.GetBangs()
				if err != nil {
					return err
				}
				filter := strings.ToLower(strings.TrimSpace(strings.Join(args, " ")))
				matched := make([]api.Bang, 0, len(bangs))
				for _, b := range bangs {
					if filter != "" &&
						!strings.Contains(strings.ToLower(b.Shortcut), filter) &&
						!strings.Contains(strings.ToLower(b.Name), filter) &&
						!strings.Contains(strings.ToLower(b.Category), filter) {
						continue
					}
					matched = append(matched, b)
				}
				rows := make([][]string, 0, len(matched))
				plain := make([]string, 0, len(matched))
				for _, b := range matched {
					rows = append(rows, []string{b.Shortcut, b.Name, b.Category, b.URL})
					plain = append(plain, b.Shortcut)
				}
				return render(getOutputFormat(), view{
					Data:    matched,
					Headers: []string{"SHORTCUT", "NAME", "CATEGORY", "URL"},
					Rows:    rows,
					Plain:   plain,
					Footer:  localizedCLITextf("Total: {count} bangs", "count", len(matched)),
				})
			})
		},
	}
}

func newWidgetsCommand() *command {
	return &command{
		Use:   "widgets",
		Short: "List available widgets",
		Long:  `List the widgets the server can render.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				widgets, err := c.GetWidgets()
				if err != nil {
					return err
				}
				rows := make([][]string, 0, len(widgets))
				plain := make([]string, 0, len(widgets))
				for _, w := range widgets {
					rows = append(rows, []string{w.Type, w.Name, w.Category, strconv.Itoa(w.Order)})
					plain = append(plain, w.Type)
				}
				return render(getOutputFormat(), view{
					Data:    widgets,
					Headers: []string{"TYPE", "NAME", "CATEGORY", "ORDER"},
					Rows:    rows,
					Plain:   plain,
					Footer:  localizedCLITextf("Total: {count} widgets", "count", len(widgets)),
				})
			})
		},
	}
}

func newWidgetCommand() *command {
	return &command{
		Use:   "widget [name] [key=value ...]",
		Short: "Fetch data for one widget",
		Long: `Fetch the rendered data for a single widget. Extra arguments in
key=value form are passed to the server as query parameters.

Examples:
  ` + getBinaryName() + ` widget weather location=Boston`,
		run: func(args []string) error {
			if len(args) == 0 || args[0] == "" {
				return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("a widget name is required"))
			}
			name := args[0]
			params := url.Values{}
			for _, arg := range args[1:] {
				key, value, found := strings.Cut(arg, "=")
				if !found {
					return fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("widget parameter {argument} must be key=value", "argument", strconv.Quote(arg)))
				}
				params.Set(key, value)
			}
			return withClient(func(c *api.Client) error {
				data, err := c.GetWidgetData(name, params)
				if err != nil {
					return err
				}
				rows := [][]string{
					{"type", data.Type},
					{"updated_at", formatClientDateTime(data.UpdatedAt)},
					{"data", string(data.Data)},
				}
				if data.Error != "" {
					rows = append(rows, []string{"error", data.Error})
				}
				plain := make([]string, 0, len(rows))
				for _, r := range rows {
					plain = append(plain, r[0]+"="+r[1])
				}
				return render(getOutputFormat(), view{
					Data:    data,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   plain,
				})
			})
		},
	}
}

func formatClientDateTime(value string) string {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return value
	}
	return localizedformat.FormatTimeInZone(parsed, cliLanguage(), localizedformat.ClientLocation())
}

func newInstantCommand() *command {
	return &command{
		Use:   "instant [query]",
		Short: "Fetch an instant answer",
		Long:  `Fetch the instant answer the server computes for a query.`,
		run: func(args []string) error {
			query, err := requireArg(args, "a query")
			if err != nil {
				return err
			}
			return withClient(func(c *api.Client) error {
				ans, err := c.GetInstantAnswer(query)
				if err != nil {
					return err
				}
				rows := [][]string{
					{"query", ans.Query},
					{"found", boolCell(ans.Found)},
					{"type", ans.Type},
					{"title", ans.Title},
					{"content", ans.Content},
					{"source", ans.Source},
				}
				return render(getOutputFormat(), view{
					Data:    ans,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   []string{ans.Title, ans.Content},
				})
			})
		},
	}
}

func newAnswerCommand() *command {
	return &command{
		Use:   "answer [slug]",
		Short: "Fetch a direct answer by slug",
		Long:  `Fetch the direct answer page the server stores for a slug.`,
		run: func(args []string) error {
			slug, err := requireArg(args, "a slug")
			if err != nil {
				return err
			}
			return withClient(func(c *api.Client) error {
				ans, err := c.GetDirectAnswer(slug)
				if err != nil {
					return err
				}
				rows := [][]string{
					{"type", ans.Type},
					{"term", ans.Term},
					{"found", boolCell(ans.Found)},
					{"title", ans.Title},
					{"description", ans.Description},
					{"content", ans.Content},
					{"source", ans.Source},
					{"source_url", ans.SourceURL},
				}
				return render(getOutputFormat(), view{
					Data:    ans,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   []string{ans.Title, ans.Content},
				})
			})
		},
	}
}

func newRelatedCommand() *command {
	return &command{
		Use:   "related [query]",
		Short: "List related searches for a query",
		Long:  `List the related searches the server suggests for a query.`,
		run: func(args []string) error {
			query, err := requireArg(args, "a query")
			if err != nil {
				return err
			}
			return withClient(func(c *api.Client) error {
				items, err := c.GetRelatedSearches(query)
				if err != nil {
					return err
				}
				return render(getOutputFormat(), stringListView("RELATED", items))
			})
		},
	}
}

func newAutocompleteCommand() *command {
	return &command{
		Use:   "autocomplete [prefix]",
		Short: "List autocomplete suggestions",
		Long:  `List the autocomplete suggestions the server returns for a prefix.`,
		run: func(args []string) error {
			prefix, err := requireArg(args, "a prefix")
			if err != nil {
				return err
			}
			return withClient(func(c *api.Client) error {
				items, err := c.GetAutocomplete(prefix)
				if err != nil {
					return err
				}
				return render(getOutputFormat(), stringListView("SUGGESTION", items))
			})
		},
	}
}

func newPreferencesCommand() *command {
	return &command{
		Use:   "preferences [set key=value ...]",
		Short: "Show or update server-side preferences",
		Long: `Show the server-side search preferences, or update them.

Examples:
  ` + getBinaryName() + ` preferences
  ` + getBinaryName() + ` preferences set storage=cookie fields=safe_search,language`,
		run: func(args []string) error {
			if len(args) > 0 && args[0] == "set" {
				return runPreferencesSet(args[1:])
			}
			if len(args) > 0 {
				return fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("unknown preferences action {action}", "action", strconv.Quote(args[0])))
			}
			return withClient(func(c *api.Client) error {
				prefs, err := c.GetPreferences()
				if err != nil {
					return err
				}
				rows := [][]string{
					{"storage", prefs.Storage},
					{"fields", strings.Join(prefs.Fields, ",")},
				}
				plain := make([]string, 0, len(rows))
				for _, r := range rows {
					plain = append(plain, r[0]+"="+r[1])
				}
				return render(getOutputFormat(), view{
					Data:    prefs,
					Headers: []string{"FIELD", "VALUE"},
					Rows:    rows,
					Plain:   plain,
				})
			})
		},
	}
}

// runPreferencesSet applies key=value pairs to the server-side preferences.
func runPreferencesSet(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("at least one key=value pair is required"))
	}
	prefs := &api.Preferences{}
	for _, arg := range args {
		key, value, found := strings.Cut(arg, "=")
		if !found {
			return fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("preference {argument} must be key=value", "argument", strconv.Quote(arg)))
		}
		switch key {
		case "storage":
			prefs.Storage = value
		case "fields":
			prefs.Fields = strings.Split(value, ",")
		default:
			return fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("unknown preference key {key}", "key", strconv.Quote(key)))
		}
	}
	return withClient(func(c *api.Client) error {
		if err := c.SetPreferences(prefs); err != nil {
			return err
		}
		fmt.Println(localizedCLIText("Preferences updated"))
		return nil
	})
}

func newAlertsCommand() *command {
	return &command{
		Use:   "alerts [create|get|update|delete|rss]",
		Short: "Manage saved search alerts",
		Long: `Create, inspect, update and delete saved search alerts.

Examples:
  ` + getBinaryName() + ` alerts create query="golang release" email=me@example.com frequency=daily
  ` + getBinaryName() + ` alerts get {manage_token}
  ` + getBinaryName() + ` alerts rss {rss_token}
  ` + getBinaryName() + ` alerts update {manage_token} frequency=weekly
  ` + getBinaryName() + ` alerts delete {manage_token}`,
		run: func(args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("alerts requires an action (create, get, update, delete, rss)"))
			}
			switch args[0] {
			case "create":
				return runAlertCreate(args[1:])
			case "get":
				return runAlertGet(args[1:])
			case "update":
				return runAlertUpdate(args[1:])
			case "delete":
				return runAlertDelete(args[1:])
			case "rss":
				return runAlertRSS(args[1:])
			default:
				return fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("unknown alerts action {action}", "action", strconv.Quote(args[0])))
			}
		},
	}
}

// alertFields collects key=value pairs shared by alert create and update.
type alertFields struct {
	Query                     string
	Category                  string
	Language                  string
	Region                    string
	Engines                   []string
	SafeSearch                int
	Frequency                 string
	Email                     string
	DeliverEmail              bool
	DeliverRSS                bool
	DeliverWebhook            bool
	DeliveryChannelsSpecified bool
	WebhookURL                string
}

// parseAlertFields converts key=value arguments into alert fields.
// Boolean values go through config.ParseBool per AI.md PART 32.
func parseAlertFields(args []string) (*alertFields, error) {
	f := &alertFields{}
	for _, arg := range args {
		key, value, found := strings.Cut(arg, "=")
		if !found {
			return nil, fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("alert field {argument} must be key=value", "argument", strconv.Quote(arg)))
		}
		switch key {
		case "query":
			f.Query = value
		case "category":
			f.Category = value
		case "language":
			f.Language = value
		case "region":
			f.Region = value
		case "engines":
			f.Engines = strings.Split(value, ",")
		case "frequency":
			f.Frequency = value
		case "email":
			f.Email = value
		case "webhook_url":
			f.WebhookURL = value
		case "safe_search":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("safe_search must be a number"))
			}
			f.SafeSearch = n
		case "deliver_email", "deliver_rss", "deliver_webhook":
			b, err := config.ParseBool(value, false)
			if err != nil {
				return nil, fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("{field} must be a boolean", "field", key))
			}
			switch key {
			case "deliver_email":
				f.DeliveryChannelsSpecified = true
				f.DeliverEmail = b
			case "deliver_rss":
				f.DeliveryChannelsSpecified = true
				f.DeliverRSS = b
			case "deliver_webhook":
				f.DeliveryChannelsSpecified = true
				f.DeliverWebhook = b
			}
		default:
			return nil, fmt.Errorf("%w: %s", ErrUsage, localizedCLITextf("unknown alert field {field}", "field", strconv.Quote(key)))
		}
	}
	return f, nil
}

func (f *alertFields) applyCreateDefaults() {
	if f.Frequency == "" {
		f.Frequency = "daily"
	}
	if f.Email != "" && !f.DeliveryChannelsSpecified {
		f.DeliverEmail = true
	}
}

// renderAlert prints an alert in the active output format.
func renderAlert(a *api.Alert) error {
	rows := [][]string{
		{"manage_token", a.ManageToken},
		{"manage_url", a.ManageURL},
		{"rss_token", a.RSSToken},
		{"rss_url", a.RSSURL},
	}
	plain := make([]string, 0, len(rows))
	for _, r := range rows {
		plain = append(plain, r[0]+"="+r[1])
	}
	return render(getOutputFormat(), view{
		Data:    a,
		Headers: []string{"FIELD", "VALUE"},
		Rows:    rows,
		Plain:   plain,
	})
}

func runAlertCreate(args []string) error {
	f, err := parseAlertFields(args)
	if err != nil {
		return err
	}
	if f.Query == "" {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("query= is required to create an alert"))
	}
	f.applyCreateDefaults()
	return withClient(func(c *api.Client) error {
		alert, err := c.CreateAlert(&api.CreateAlertRequest{
			Query:          f.Query,
			Category:       f.Category,
			Language:       f.Language,
			Region:         f.Region,
			Engines:        f.Engines,
			SafeSearch:     f.SafeSearch,
			Frequency:      f.Frequency,
			Email:          f.Email,
			DeliverEmail:   strconv.FormatBool(f.DeliverEmail),
			DeliverRSS:     strconv.FormatBool(f.DeliverRSS),
			DeliverWebhook: strconv.FormatBool(f.DeliverWebhook),
			WebhookURL:     f.WebhookURL,
		})
		if err != nil {
			return err
		}
		if alert.OwnerToken != "" && c.Token == "" {
			if err := saveIssuedOwnerToken(alert.OwnerToken); err != nil {
				return err
			}
			alert.OwnerToken = ""
		}
		return renderAlert(alert)
	})
}

func runAlertGet(args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("a manage token is required"))
	}
	return withClient(func(c *api.Client) error {
		alert, err := c.GetAlert(args[0])
		if err != nil {
			return err
		}
		return renderAlert(alert)
	})
}

func runAlertRSS(args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("invalid command-line arguments"))
	}
	rssToken, err := requireArg(args, "RSS token")
	if err != nil {
		return err
	}
	return withClient(func(c *api.Client) error {
		feed, err := c.GetAlertRSS(rssToken)
		if err != nil {
			return err
		}
		if _, err := os.Stdout.Write(feed); err != nil {
			return err
		}
		return nil
	})
}

func runAlertUpdate(args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("a manage token is required"))
	}
	f, err := parseAlertFields(args[1:])
	if err != nil {
		return err
	}
	return withClient(func(c *api.Client) error {
		alert, err := c.UpdateAlert(args[0], &api.UpdateAlertRequest{
			Query:          f.Query,
			Category:       f.Category,
			Language:       f.Language,
			Region:         f.Region,
			Engines:        f.Engines,
			Frequency:      f.Frequency,
			SafeSearch:     f.SafeSearch,
			DeliverEmail:   strconv.FormatBool(f.DeliverEmail),
			DeliverRSS:     strconv.FormatBool(f.DeliverRSS),
			DeliverWebhook: strconv.FormatBool(f.DeliverWebhook),
			WebhookURL:     f.WebhookURL,
		})
		if err != nil {
			return err
		}
		return renderAlert(alert)
	})
}

func runAlertDelete(args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("%w: %s", ErrUsage, localizedCLIText("a manage token is required"))
	}
	return withClient(func(c *api.Client) error {
		if err := c.DeleteAlert(args[0]); err != nil {
			return err
		}
		fmt.Println(localizedCLIText("Alert deleted"))
		return nil
	})
}

func newMetricsCommand() *command {
	return &command{
		Use:   "metrics",
		Short: "Print the server Prometheus metrics",
		Long: `Print the raw Prometheus exposition text served by the server.
Requires a token with metrics access.`,
		run: func(args []string) error {
			return withClient(func(c *api.Client) error {
				body, err := c.GetMetrics()
				if err != nil {
					return err
				}
				_, werr := os.Stdout.WriteString(body)
				return werr
			})
		},
	}
}
