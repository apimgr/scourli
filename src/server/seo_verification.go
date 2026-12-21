package server

import (
	"encoding/json"
	"html/template"

	"github.com/apimgr/scourli/src/config"
)

func seoStructuredData(name, description, currentURL string) template.JS {
	value := struct {
		Context     string `json:"@context"`
		Type        string `json:"@type"`
		Name        string `json:"name"`
		Description string `json:"description"`
		URL         string `json:"url"`
	}{
		Context:     "https://schema.org",
		Type:        "WebSite",
		Name:        name,
		Description: description,
		URL:         currentURL,
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return template.JS(encoded)
}

func seoVerificationTags(value config.SEOVerificationConfig) []SEOVerificationMetaTag {
	tags := make([]SEOVerificationMetaTag, 0, 6+len(value.Custom))
	for _, entry := range []struct {
		name    string
		content string
	}{
		{"google-site-verification", value.Google},
		{"msvalidate.01", value.Bing},
		{"yandex-verification", value.Yandex},
		{"baidu-site-verification", value.Baidu},
		{"p:domain_verify", value.Pinterest},
	} {
		if entry.content != "" {
			tags = append(tags, SEOVerificationMetaTag{Name: entry.name, Content: entry.content})
		}
	}
	if value.Facebook != "" {
		tags = append(tags, SEOVerificationMetaTag{Property: "fb:domain_verification", Content: value.Facebook})
	}
	for _, entry := range value.Custom {
		if entry.Content == "" || entry.Name == "" && entry.Property == "" {
			continue
		}
		tags = append(tags, SEOVerificationMetaTag{Name: entry.Name, Property: entry.Property, Content: entry.Content})
	}
	return tags
}
