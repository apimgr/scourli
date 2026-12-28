package cmd

import (
	"reflect"
	"testing"

	"github.com/apimgr/scourli/src/client/surface"
)

func TestParseSearchArgumentsIncludesFilters(t *testing.T) {
	previousPage, previousLimit, previousOutput := page, limit, output
	page, limit, output = 1, 20, ""
	defer func() { page, limit, output = previousPage, previousLimit, previousOutput }()

	options, err := parseSearchArguments([]string{
		"privacy", "tools", "category=news", "language=fr", "region=ca", "engines=google,bing",
		"safe_search=2", "time_range=custom", "time_from=2026-12-01", "time_to=2026-12-27",
		"--page", "3", "--limit=40", "--output", "json",
	})
	if err != nil {
		t.Fatalf("parseSearchArguments() error = %v", err)
	}
	if options.Query != "privacy tools" || options.Category != "news" || options.Language != "fr" || options.Region != "ca" {
		t.Errorf("parsed query filters = %#v", options)
	}
	if options.SafeSearch == nil || *options.SafeSearch != 2 || options.TimeRange != "custom" || options.TimeFrom != "2026-12-01" || options.TimeTo != "2026-12-27" {
		t.Errorf("parsed time and safe-search filters = %#v", options)
	}
	if !reflect.DeepEqual(options.Engines, []string{"google", "bing"}) || options.Page != 3 || options.Limit != 40 || output != "json" {
		t.Errorf("parsed engines, pagination, and output = %#v, output=%q", options, output)
	}
}

func TestParseSearchArgumentsRejectsInvalidValues(t *testing.T) {
	for _, args := range [][]string{
		{"safe_search=3", "privacy"},
		{"page=0", "privacy"},
		{"limit=251", "privacy"},
		{"--output=csv", "privacy"},
		{"category=news"},
	} {
		if _, err := parseSearchArguments(args); err == nil {
			t.Errorf("parseSearchArguments(%q) error = nil", args)
		} else if ExitCodeForError(err) != 2 {
			t.Errorf("parseSearchArguments(%q) exit code = %d, want 2", args, ExitCodeForError(err))
		}
	}
}

func TestSearchSurfaceBuildArgsIncludesFilters(t *testing.T) {
	var searchSurface *surface.Command
	for _, command := range surface.Commands() {
		if command.Name() == "search" {
			searchSurface = &command
			break
		}
	}
	if searchSurface == nil {
		t.Fatal("search surface is not registered")
	}
	args, err := surface.BuildArgs(*searchSurface, map[string]string{
		"query": "privacy tools", "category": "news", "engines": "google;bing",
		"time_range": "custom", "time_from": "2026-12-01", "time_to": "2026-12-27",
	})
	if err != nil {
		t.Fatalf("BuildArgs() error = %v", err)
	}
	want := []string{"privacy tools", "category=news", "engines=google", "engines=bing", "time_range=custom", "time_from=2026-12-01", "time_to=2026-12-27"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("BuildArgs() = %#v, want %#v", args, want)
	}
}
