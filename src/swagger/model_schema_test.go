package swagger

import (
	"testing"
	"time"
)

func TestSchemaFromModelUsesModelTags(t *testing.T) {
	type request struct {
		Query string   `query:"q" required:"true" description:"Search text" minLength:"1" maxLength:"500"`
		Limit int      `json:"limit"`
		Tags  []string `json:"tags"`
	}

	schema := SchemaFromModel(request{})
	if schema == nil || schema.Type != "object" {
		t.Fatalf("schema = %#v, want object", schema)
	}
	query, ok := schema.Properties["q"]
	if !ok || query.Type != "string" || query.Description != "Search text" || query.MinLength != 1 || query.MaxLength != 500 {
		t.Fatalf("q schema = %#v", query)
	}
	limit, ok := schema.Properties["limit"]
	if !ok || limit.Type != "integer" {
		t.Fatalf("limit schema = %#v", limit)
	}
	tags, ok := schema.Properties["tags"]
	if !ok || tags.Type != "array" || tags.Items == nil || tags.Items.Type != "string" {
		t.Fatalf("tags schema = %#v", tags)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "q" {
		t.Fatalf("required = %#v, want [q]", schema.Required)
	}
}

func TestSchemaFromModelTreatsTimeAsDateTime(t *testing.T) {
	type response struct {
		Timestamp time.Time `json:"timestamp"`
	}

	schema := SchemaFromModel(response{})
	timestamp, ok := schema.Properties["timestamp"]
	if !ok || timestamp.Type != "string" || timestamp.Format != "date-time" {
		t.Fatalf("timestamp schema = %#v, want string date-time", timestamp)
	}
}

func TestParametersFromModelUsesRequiredNamedPathAndQueryFields(t *testing.T) {
	type params struct {
		ID  string `path:"id" required:"true" format:"uuid" description:"Resource ID"`
		Q   string `query:"q" required:"true" description:"Search text"`
		Off int    `query:"offset"`
	}
	model := params{}
	path := ParametersFromModel(model, "path")
	query := ParametersFromModel(model, "query")
	if len(path) != 1 || path[0].Name != "id" || !path[0].Required || path[0].Schema.Format != "uuid" {
		t.Fatalf("path params = %#v", path)
	}
	if len(query) != 2 || query[0].Name != "q" || !query[0].Required || query[1].Name != "offset" || query[1].Schema.Type != "integer" {
		t.Fatalf("query params = %#v", query)
	}
}
