package graphql

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"
)

// Schema represents the GraphQL schema
var Schema graphql.Schema

var localizedSchemas = struct {
	sync.RWMutex
	values map[string]graphql.Schema
}{values: make(map[string]graphql.Schema)}

func initSchemaImpl() error { return initSchemaLanguage("en") }

func initSchemaLanguage(lang string) error {
	_, err := buildSchema(lang)
	return err
}

func schemaForLanguage(lang string) graphql.Schema {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		lang = "en"
	}
	localizedSchemas.RLock()
	schema, ok := localizedSchemas.values[lang]
	localizedSchemas.RUnlock()
	if ok {
		return schema
	}
	schema, err := buildSchema(lang)
	if err != nil {
		return Schema
	}
	localizedSchemas.Lock()
	if existing, exists := localizedSchemas.values[lang]; exists {
		schema = existing
	} else {
		localizedSchemas.values[lang] = schema
	}
	localizedSchemas.Unlock()
	return schema
}

func graphQLDescription(lang, english string) string {
	var slug strings.Builder
	lastUnderscore := false
	for _, char := range strings.ToLower(english) {
		if slug.Len() >= 48 {
			break
		}
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' {
			slug.WriteRune(char)
			lastUnderscore = false
			continue
		}
		if slug.Len() > 0 && !lastUnderscore {
			slug.WriteByte('_')
			lastUnderscore = true
		}
	}
	prefix := strings.Trim(slug.String(), "_")
	if prefix == "" {
		prefix = "text"
	}
	digest := sha256.Sum256([]byte(english))
	key := "graphql.descriptions." + prefix + "_" + hex.EncodeToString(digest[:6])
	return i18n.T(lang, key)
}

func parseJSONLiteral(value ast.Value) interface{} {
	switch value := value.(type) {
	case *ast.ObjectValue:
		object := make(map[string]interface{}, len(value.Fields))
		for _, field := range value.Fields {
			object[field.Name.Value] = parseJSONLiteral(field.Value)
		}
		return object
	case *ast.ListValue:
		list := make([]interface{}, len(value.Values))
		for index, item := range value.Values {
			list[index] = parseJSONLiteral(item)
		}
		return list
	case *ast.StringValue:
		return value.Value
	case *ast.IntValue:
		parsed, err := strconv.ParseInt(value.Value, 10, 64)
		if err != nil {
			return nil
		}
		return parsed
	case *ast.FloatValue:
		parsed, err := strconv.ParseFloat(value.Value, 64)
		if err != nil {
			return nil
		}
		return parsed
	case *ast.BooleanValue:
		return value.Value
	case *ast.EnumValue:
		if value.Value == "null" {
			return nil
		}
		return value.Value
	default:
		return nil
	}
}

// initSchemaFunc is used for testing - allows injecting errors
// By default, this is set to initSchemaImpl
var initSchemaFunc = initSchemaImpl

// InitSchema initializes the GraphQL schema
func InitSchema() error {
	return initSchemaFunc()
}

// initSchemaImpl is the actual schema initialization implementation
// Per AI.md PART 19: GraphQL must be in sync with REST API
func buildSchema(lang string) (graphql.Schema, error) {
	jsonScalar := graphql.NewScalar(graphql.ScalarConfig{
		Name:         "JSON",
		Description:  graphQLRouteDescription(lang, "Arbitrary JSON object returned by the REST API"),
		Serialize:    func(value interface{}) interface{} { return value },
		ParseValue:   func(value interface{}) interface{} { return value },
		ParseLiteral: parseJSONLiteral,
	})
	fields, err := publicReadFields(lang, jsonScalar)
	if err != nil {
		return graphql.Schema{}, err
	}
	rootQuery := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: fields})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: rootQuery})
	if err != nil {
		return graphql.Schema{}, err
	}
	if lang == "en" {
		Schema = schema
	}
	localizedSchemas.Lock()
	localizedSchemas.values[lang] = schema
	localizedSchemas.Unlock()
	return schema, nil
}
