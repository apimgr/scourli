package graphql

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/swagger"
	"github.com/graphql-go/graphql"
)

func TestGraphQLQueryFieldsMatchPublicReadRoutes(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	expected, err := publicReadFields("en", graphql.NewScalar(graphql.ScalarConfig{Name: "JSON"}))
	if err != nil {
		t.Fatal(err)
	}
	actual := Schema.QueryType().Fields()
	if len(actual) != len(expected) {
		t.Fatalf("query fields = %v, want exactly route-derived fields %v", fieldNames(actual), fieldNames(expected))
	}
	for name := range expected {
		if actual[name] == nil {
			t.Errorf("route-derived GraphQL field %q is missing", name)
		}
	}
}

func TestGraphQLSchemaExcludesArbitraryJSONReads(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	if _, exists := Schema.TypeMap()["JSON"]; exists {
		t.Fatal("GraphQL schema exposes the forbidden arbitrary JSON scalar")
	}
	fields := Schema.QueryType().Fields()
	for _, name := range []string{"directAnswer", "instant", "widgetData"} {
		if fields[name] != nil {
			t.Errorf("GraphQL query exposes arbitrary JSON field %q", name)
		}
	}
}

func TestHealthRouteAliasesShareOneGraphQLField(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	fields := Schema.QueryType().Fields()
	if fields["health"] == nil {
		t.Fatal("GraphQL query is missing the canonical health field")
	}
	if fields["apiHealthz"] != nil {
		t.Fatal("GraphQL query exposes a duplicate health alias field")
	}
	healthFields := 0
	for name := range fields {
		if name == "health" || strings.Contains(strings.ToLower(name), "health") {
			healthFields++
		}
	}
	if healthFields != 1 {
		t.Fatalf("GraphQL health fields = %v, want only health", fieldNames(fields))
	}
}

func TestGraphQLExcludesPersonalizedStatefulAndDocumentReads(t *testing.T) {
	if err := InitSchema(); err != nil {
		t.Fatal(err)
	}
	fields := Schema.QueryType().Fields()
	for _, name := range []string{
		"preferences", "preferencesExport", "preferencesImport", "contactInfo",
		"apiV1ServerSwagger", "apiSwagger", "apiV1ServerGraphql", "apiGraphql",
	} {
		if fields[name] != nil {
			t.Errorf("GraphQL query exposes excluded read field %q", name)
		}
	}
}

func TestGraphQLMapsUseSortedKeyValueEntries(t *testing.T) {
	jsonScalar := graphql.NewScalar(graphql.ScalarConfig{Name: "JSON"})
	mapSchema := swagger.Schema{Type: "object", AdditionalProperties: &swagger.Schema{Type: "string"}}
	cache := graphqlTypeCache{}
	fieldType := graphQLTypeFromOpenAPI(mapSchema, "testMap", cache, jsonScalar, "en")
	listType, ok := fieldType.(*graphql.List)
	if !ok {
		t.Fatalf("map GraphQL type = %T, want list", fieldType)
	}
	if cachedType := graphQLTypeFromOpenAPI(mapSchema, "testMap", cache, jsonScalar, "en"); !isGraphQLList(cachedType) {
		t.Fatalf("cached map GraphQL type = %T, want list", cachedType)
	}
	entryType, ok := listType.OfType.(*graphql.Object)
	if !ok {
		t.Fatalf("map entry GraphQL type = %T, want object", listType.OfType)
	}
	entryFields := entryType.Fields()
	for _, name := range []string{"key", "value"} {
		if entryFields[name] == nil {
			t.Errorf("map entry is missing %q field", name)
		}
	}
	got := transformGraphQLValue(mapSchema, map[string]interface{}{"z": "last", "a": "first"})
	want := []interface{}{
		map[string]interface{}{"key": "a", "value": "first"},
		map[string]interface{}{"key": "z", "value": "last"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("transformed map = %#v, want %#v", got, want)
	}
}

func isGraphQLList(value graphql.Output) bool {
	_, ok := value.(*graphql.List)
	return ok
}

func TestProjectGraphQLRouteInventoryMatchesIDEA(t *testing.T) {
	contents, err := os.ReadFile("../../IDEA.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[string][]string)
	for _, line := range strings.Split(string(contents), "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		columns := strings.Split(line, "|")
		if len(columns) < 7 {
			continue
		}
		path := strings.TrimSpace(columns[2])
		path = strings.Trim(path, "`")
		if strings.HasPrefix(path, "/api/") {
			rows[path] = columns
		}
	}
	fields, err := publicReadFields("en", graphql.NewScalar(graphql.ScalarConfig{Name: "JSON"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range api.CanonicalRouteDefinitions() {
		columns, exists := rows[route.Path]
		if !exists || route.Method != "GET" {
			continue
		}
		listedMethods := strings.TrimSpace(columns[1])
		if !strings.Contains(listedMethods, "GET") {
			continue
		}
		inventoryField := strings.TrimSpace(columns[6])
		fieldName := graphQLFieldName(route.OperationID)
		if fields[fieldName] != nil {
			if before, _, found := strings.Cut(inventoryField, "("); found {
				inventoryField = before
			}
			inventoryField = strings.Trim(strings.TrimSpace(inventoryField), "`")
			if inventoryField != fieldName {
				t.Errorf("IDEA GraphQL field for GET %s = %q, want %q", route.Path, inventoryField, fieldName)
			}
			continue
		}
		if !strings.HasPrefix(inventoryField, "`-`") && !strings.HasPrefix(inventoryField, "-") {
			t.Errorf("IDEA GraphQL field for excluded GET %s = %q, want an exclusion reason", route.Path, inventoryField)
		}
	}
}

func fieldNames[Field any](fields map[string]Field) []string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	return names
}
