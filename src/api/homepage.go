package api

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/config"
)

var homepageSectionIDPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// HomepageResponse is the canonical homepage data rendered at / and returned
// by GET /api/{api_version}/homepage.
type HomepageResponse struct {
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Badge         *HomepageBadge    `json:"badge"`
	LeadComponent *string           `json:"lead_component"`
	Actions       []HomepageAction  `json:"actions"`
	Stats         []HomepageStat    `json:"stats"`
	Sections      []HomepageSection `json:"sections"`
}

type HomepageBadge struct {
	Label  string `json:"label"`
	Status string `json:"status"`
}

type HomepageStat struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// HomepageAction is a stable call to action displayed with the homepage title.
type HomepageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
}

// HomepageSection is a stable, addressable group of homepage links.
type HomepageSection struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Items       []HomepageItem `json:"items,omitempty"`
	Component   string         `json:"component,omitempty"`
}

// HomepageItem is a link displayed within a homepage section.
type HomepageItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

// DefaultHomepage returns the IDEA-backed homepage values, using the exact
// AI.md defaults when IDEA.md does not define homepage content.
func DefaultHomepage() HomepageResponse {
	leadComponent := "Search form and suggestions"
	return HomepageResponse{
		Title:         "Search",
		Description:   "Search the web privately with scourli.",
		LeadComponent: &leadComponent,
		Actions:       []HomepageAction{},
		Stats:         []HomepageStat{},
		Sections: []HomepageSection{
			{ID: "history", Title: "Recent searches", Component: "Search history"},
			{ID: "widgets", Title: "Homepage Widgets", Component: "Homepage widget shell"},
		},
	}
}

// LocalizedHomepage builds the canonical homepage model for both JSON and HTML.
func LocalizedHomepage(manager *i18n.Manager, lang, projectName string) HomepageResponse {
	if manager == nil {
		manager, _ = i18n.CachedDefaultManager()
	}
	if manager == nil {
		return DefaultHomepage()
	}
	if projectName == "" {
		projectName = "scourli"
	}
	if lang == "" {
		lang = manager.DefaultLanguage()
	}
	leadComponent := "Search form and suggestions"
	return HomepageResponse{
		Title:         manager.T(lang, "homepage.sections.search.title"),
		Description:   manager.Tf(lang, "homepage.description", "project_name", projectName),
		LeadComponent: &leadComponent,
		Actions:       []HomepageAction{},
		Stats:         []HomepageStat{},
		Sections: []HomepageSection{
			{ID: "history", Title: manager.T(lang, "homepage.sections.history.title"), Description: manager.T(lang, "homepage.sections.history.description"), Component: "Search history"},
			{ID: "widgets", Title: manager.T(lang, "homepage.sections.widgets.title"), Description: manager.T(lang, "homepage.sections.widgets.description"), Component: "Homepage widget shell"},
		},
	}
}

// ValidateHomepage checks the stable IDs and safe link destinations required
// by the homepage data contract.
func ValidateHomepage(homepage HomepageResponse) error {
	if strings.TrimSpace(homepage.Title) == "" {
		return fmt.Errorf("homepage title must not be empty")
	}
	if homepage.Sections == nil {
		return fmt.Errorf("homepage sections must be an array")
	}
	if homepage.Actions == nil {
		return fmt.Errorf("homepage actions must be an array")
	}
	if homepage.Stats == nil {
		return fmt.Errorf("homepage stats must be an array")
	}
	if homepage.Badge != nil {
		if strings.TrimSpace(homepage.Badge.Label) == "" || (homepage.Badge.Status != "ok" && homepage.Badge.Status != "info" && homepage.Badge.Status != "warning" && homepage.Badge.Status != "neutral") {
			return fmt.Errorf("homepage badge is invalid")
		}
	}
	if homepage.LeadComponent != nil && !knownHomepageComponent(*homepage.LeadComponent) {
		return fmt.Errorf("homepage lead component is invalid")
	}
	if len(homepage.Actions) > 2 {
		return fmt.Errorf("homepage may have at most two actions")
	}
	seenActions := make(map[string]struct{}, len(homepage.Actions))
	for index, action := range homepage.Actions {
		if !homepageSectionIDPattern.MatchString(action.ID) {
			return fmt.Errorf("homepage action %d has an invalid ID", index)
		}
		if _, ok := seenActions[action.ID]; ok {
			return fmt.Errorf("homepage action ID %q is duplicated", action.ID)
		}
		seenActions[action.ID] = struct{}{}
		if strings.TrimSpace(action.Label) == "" || !validHomepageURL(action.URL) {
			return fmt.Errorf("homepage action %q is invalid", action.ID)
		}
		if action.Primary && index != 0 {
			return fmt.Errorf("only the first homepage action may be primary")
		}
	}
	seenStats := make(map[string]struct{}, len(homepage.Stats))
	for index, stat := range homepage.Stats {
		if !homepageSectionIDPattern.MatchString(stat.ID) || strings.TrimSpace(stat.Label) == "" || strings.TrimSpace(stat.Value) == "" {
			return fmt.Errorf("homepage stat %d is invalid", index)
		}
		if _, ok := seenStats[stat.ID]; ok {
			return fmt.Errorf("homepage stat ID %q is duplicated", stat.ID)
		}
		seenStats[stat.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(homepage.Sections))
	for sectionIndex, section := range homepage.Sections {
		if !homepageSectionIDPattern.MatchString(section.ID) {
			return fmt.Errorf("homepage section %d has an invalid ID", sectionIndex)
		}
		if _, ok := seen[section.ID]; ok {
			return fmt.Errorf("homepage section ID %q is duplicated", section.ID)
		}
		seen[section.ID] = struct{}{}
		if section.Component != "" {
			if len(section.Items) > 0 || !knownHomepageComponent(section.Component) {
				return fmt.Errorf("homepage section %q has an invalid component", section.ID)
			}
			continue
		}
		if section.Items == nil {
			return fmt.Errorf("homepage section %q items must be an array", section.ID)
		}
		itemIDs := make(map[string]struct{}, len(section.Items))
		for itemIndex, item := range section.Items {
			if !homepageSectionIDPattern.MatchString(item.ID) {
				return fmt.Errorf("homepage section %q item %d has an invalid ID", section.ID, itemIndex)
			}
			if _, ok := itemIDs[item.ID]; ok {
				return fmt.Errorf("homepage section %q item ID %q is duplicated", section.ID, item.ID)
			}
			itemIDs[item.ID] = struct{}{}
			if strings.TrimSpace(item.Label) == "" {
				return fmt.Errorf("homepage section %q item %d has an empty label", section.ID, itemIndex)
			}
			if !validHomepageURL(item.URL) {
				return fmt.Errorf("homepage section %q item %d has an invalid URL", section.ID, itemIndex)
			}
		}
	}
	return nil
}

func knownHomepageComponent(component string) bool {
	switch component {
	case "Search form and suggestions", "Search history", "Homepage widget shell":
		return true
	default:
		return false
	}
}

func validHomepageURL(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil {
		return false
	}
	if strings.HasPrefix(value, "/") {
		return !strings.HasPrefix(value, "//") && parsed.Scheme == "" && parsed.Host == "" && parsed.Path != ""
	}
	return strings.EqualFold(parsed.Scheme, "https") && parsed.Host != "" && parsed.Opaque == ""
}

func (h *Handler) handleHomepage(w http.ResponseWriter, r *http.Request) {
	manager := h.i18nManager
	if manager == nil {
		manager, _ = i18n.CachedDefaultManager()
	}
	lang := "en"
	if manager != nil {
		lang = manager.DetectLanguage(r)
	}
	homepage := LocalizedHomepage(manager, lang, config.ProjectName)
	if err := ValidateHomepage(homepage); err != nil {
		h.errorResponse(w, http.StatusInternalServerError, "Internal server error", err.Error(), r)
		return
	}
	h.jsonResponse(w, http.StatusOK, &routeAPIResponse[HomepageResponse]{
		OK:   true,
		Data: homepage,
		Meta: &APIMeta{Version: h.apiVersion()},
	})
}
