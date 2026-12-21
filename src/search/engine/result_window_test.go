package engine

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/apimgr/scourli/src/model"
)

func TestProviderRequestsHonorConfiguredResultWindow(t *testing.T) {
	t.Run("Google requests configured count and page offset", func(t *testing.T) {
		query := &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral}
		params := googleParams(query, 100)
		if params.Get("num") != "100" || params.Get("start") != "100" {
			t.Fatalf("Google request window num=%q start=%q, want 100/100", params.Get("num"), params.Get("start"))
		}
	})

	t.Run("Yahoo requests configured count and page offset", func(t *testing.T) {
		engine := NewYahoo()
		query := &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral}
		parsed, err := url.Parse(engine.buildURL(query))
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Query().Get("n") != "100" || parsed.Query().Get("b") != "101" {
			t.Fatalf("Yahoo request window n=%q b=%q, want 100/101", parsed.Query().Get("n"), parsed.Query().Get("b"))
		}
	})

	t.Run("Bing requests provider-capped count and page offset", func(t *testing.T) {
		engine := NewBing()
		query := &model.Query{Text: "test", Page: 3, Category: model.CategoryGeneral}
		parsed, err := url.Parse(engine.buildURL(query))
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Query().Get("count") != "50" || parsed.Query().Get("first") != "101" {
			t.Fatalf("Bing request window count=%q first=%q, want 50/101", parsed.Query().Get("count"), parsed.Query().Get("first"))
		}
	})

	for _, test := range []struct {
		name string
		make func() (string, error)
		want map[string]string
	}{
		{
			name: "GitHub API",
			make: func() (string, error) {
				engine := NewGitHub()
				var captured string
				engine.client = &http.Client{Transport: &urlCapturingTransport{captured: &captured}}
				_, err := engine.Search(t.Context(), &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral})
				return captured, err
			},
			want: map[string]string{"per_page": "100", "page": "2"},
		},
		{
			name: "Stack Exchange API",
			make: func() (string, error) {
				engine := NewStackOverflow()
				var captured string
				engine.client = &http.Client{Transport: &urlCapturingTransport{captured: &captured}}
				_, err := engine.Search(t.Context(), &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral})
				return captured, err
			},
			want: map[string]string{"pagesize": "100", "page": "2"},
		},
		{
			name: "Hacker News API",
			make: func() (string, error) {
				engine := NewHackerNews()
				var captured string
				engine.client = &http.Client{Transport: &urlCapturingTransport{captured: &captured}}
				_, err := engine.Search(t.Context(), &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral})
				return captured, err
			},
			want: map[string]string{"hitsPerPage": "100", "page": "1"},
		},
		{
			name: "arXiv API",
			make: func() (string, error) {
				engine := NewArXiv()
				var captured string
				engine.client = &http.Client{Transport: &urlCapturingTransport{captured: &captured}}
				_, err := engine.Search(t.Context(), &model.Query{Text: "test", Page: 2, Category: model.CategoryGeneral})
				return captured, err
			},
			want: map[string]string{"max_results": "100", "start": "100"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			captured, _ := test.make()
			parsed, err := url.Parse(captured)
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range test.want {
				if got := parsed.Query().Get(key); got != want {
					t.Errorf("request %s=%q, want %q", key, got, want)
				}
			}
		})
	}
}
