package graphql

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/apiroute"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/swagger"
	"github.com/graphql-go/graphql"
)

type graphQLRouteArgument struct {
	name     string
	location string
}

type graphQLRESTError struct {
	code    string
	status  int
	message string
}

func (err graphQLRESTError) Error() string {
	return err.message
}

func (err graphQLRESTError) Extensions() map[string]interface{} {
	return map[string]interface{}{"code": err.code, "status": err.status}
}

var graphQLPathParameterPattern = regexp.MustCompile(`\{([^{}]+)\}`)

func publicReadFields(lang string, jsonScalar *graphql.Scalar) (graphql.Fields, error) {
	routes := api.CanonicalRouteDefinitions()
	fields := make(graphql.Fields)
	usedNames := make(map[string]struct{})
	for _, route := range routes {
		if route.Method != "GET" || route.Auth != "none" || route.Internal || route.DebugOnly || route.Binary != "" || !route.Listed || route.Handler == nil || strings.Contains(route.Path, "/{token}") || excludedPublicGraphQLRead(route) {
			continue
		}
		if isHealthRoute(route) && route.OperationID != "getHealth" {
			continue
		}
		fieldName := graphQLFieldName(route.OperationID)
		if _, exists := usedNames[fieldName]; exists {
			fieldName = lowerCamel(route.OperationID)
		}
		if _, exists := usedNames[fieldName]; exists {
			return nil, fmt.Errorf("public read routes derive duplicate GraphQL field %q", fieldName)
		}
		usedNames[fieldName] = struct{}{}

		responseSchema := swagger.ResponseSchema(route.Response)
		if responseSchema == nil {
			return nil, fmt.Errorf("public read route %s %s has no response schema", route.Method, route.Path)
		}
		dataSchema, hasData := responseSchema.Properties["data"]
		if hasData {
			responseSchema = &dataSchema
		}
		if isHealthRoute(route) {
			healthSchema := healthGraphQLResponseSchema(*responseSchema)
			responseSchema = &healthSchema
		}
		fieldType := graphQLTypeFromOpenAPI(*responseSchema, upperCamel(fieldName)+"Result", graphqlTypeCache{}, jsonScalar, lang)
		arguments, argumentSources := graphQLRouteArguments(route, jsonScalar, lang)
		fields[fieldName] = &graphql.Field{
			Type:        fieldType,
			Description: graphQLRouteDescription(lang, route.Summary),
			Args:        arguments,
			Resolve: func(params graphql.ResolveParams) (interface{}, error) {
				value, err := resolvePublicReadRoute(params, route, argumentSources)
				if err != nil {
					return nil, err
				}
				return transformGraphQLValue(*responseSchema, value), nil
			},
		}
	}
	return fields, nil
}

func excludedPublicGraphQLRead(route apiroute.Route) bool {
	switch route.OperationID {
	case "getPreferences", "getPreferencesExport", "getPreferencesImport", "getContactInfo", "getWidgetData", "getInstant", "getDirectAnswer":
		return true
	}
	switch route.Path {
	case "/api/swagger", "/api/graphql":
		return true
	}
	return strings.HasSuffix(route.Path, "/server/swagger") || strings.HasSuffix(route.Path, "/server/graphql")
}

type graphqlTypeCache map[string]*graphql.Object

func graphQLTypeFromOpenAPI(schema swagger.Schema, name string, cache graphqlTypeCache, jsonScalar *graphql.Scalar, lang string) graphql.Output {
	var result graphql.Output
	switch schema.Type {
	case "array":
		if schema.Items == nil {
			result = graphql.NewList(jsonScalar)
		} else {
			result = graphql.NewList(graphQLTypeFromOpenAPI(*schema.Items, name+"Item", cache, jsonScalar, lang))
		}
	case "object":
		if schema.AdditionalProperties != nil {
			result = graphQLMapEntryType(*schema.AdditionalProperties, name, cache, jsonScalar, lang)
			break
		}
		if len(schema.Properties) == 0 {
			result = jsonScalar
			break
		}
		objectName := upperCamel(name)
		if existing := cache[objectName]; existing != nil {
			result = existing
			break
		}
		var object *graphql.Object
		object = graphql.NewObject(graphql.ObjectConfig{
			Name: objectName,
			Fields: graphql.FieldsThunk(func() graphql.Fields {
				fields := make(graphql.Fields, len(schema.Properties))
				for propertyName, property := range schema.Properties {
					fieldName := lowerCamel(propertyName)
					fieldType := graphQLTypeFromOpenAPI(property, objectName+upperCamel(fieldName), cache, jsonScalar, lang)
					if containsString(schema.Required, propertyName) && !property.Nullable {
						fieldType = graphql.NewNonNull(fieldType)
					}
					jsonName := propertyName
					fields[fieldName] = &graphql.Field{
						Type:        fieldType,
						Description: graphQLRouteDescription(lang, property.Description),
						Resolve: func(params graphql.ResolveParams) (interface{}, error) {
							if value, ok := params.Source.(map[string]interface{}); ok {
								return value[jsonName], nil
							}
							return graphql.DefaultResolveFn(params)
						},
					}
				}
				return fields
			}),
		})
		cache[objectName] = object
		result = object
	case "string":
		result = graphql.String
	case "boolean":
		result = graphql.Boolean
	case "integer":
		result = graphql.Int
	case "number":
		result = graphql.Float
	default:
		result = jsonScalar
	}
	if schema.Nullable {
		return result
	}
	return result
}

func graphQLMapEntryType(valueSchema swagger.Schema, name string, cache graphqlTypeCache, jsonScalar *graphql.Scalar, lang string) graphql.Output {
	objectName := upperCamel(name) + "Entry"
	if existing := cache[objectName]; existing != nil {
		return graphql.NewList(existing)
	}
	entry := graphql.NewObject(graphql.ObjectConfig{
		Name: objectName,
		Fields: graphql.FieldsThunk(func() graphql.Fields {
			valueType := graphQLTypeFromOpenAPI(valueSchema, objectName+"Value", cache, jsonScalar, lang)
			if !valueSchema.Nullable {
				valueType = graphql.NewNonNull(valueType)
			}
			return graphql.Fields{
				"key":   &graphql.Field{Type: graphql.NewNonNull(graphql.String)},
				"value": &graphql.Field{Type: valueType},
			}
		}),
	})
	cache[objectName] = entry
	return graphql.NewList(entry)
}

func transformGraphQLValue(schema swagger.Schema, value interface{}) interface{} {
	if value == nil {
		return nil
	}
	switch schema.Type {
	case "array":
		if schema.Items == nil {
			return value
		}
		items, ok := value.([]interface{})
		if !ok {
			return value
		}
		transformed := make([]interface{}, len(items))
		for index, item := range items {
			transformed[index] = transformGraphQLValue(*schema.Items, item)
		}
		return transformed
	case "object":
		values, ok := value.(map[string]interface{})
		if !ok {
			return value
		}
		if schema.AdditionalProperties != nil {
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			entries := make([]interface{}, 0, len(keys))
			for _, key := range keys {
				entries = append(entries, map[string]interface{}{
					"key": key, "value": transformGraphQLValue(*schema.AdditionalProperties, values[key]),
				})
			}
			return entries
		}
		if len(schema.Properties) == 0 {
			return value
		}
		transformed := make(map[string]interface{}, len(values))
		for key, item := range values {
			property, exists := schema.Properties[key]
			if exists {
				item = transformGraphQLValue(property, item)
			}
			transformed[key] = item
		}
		return transformed
	default:
		return value
	}
}

func graphQLRouteArguments(route apiroute.Route, jsonScalar *graphql.Scalar, lang string) (graphql.FieldConfigArgument, map[string]graphQLRouteArgument) {
	arguments := make(graphql.FieldConfigArgument)
	sources := make(map[string]graphQLRouteArgument)
	parameters := append(swagger.ParametersFromModel(route.PathParams, "path"), swagger.ParametersFromModel(route.Request, "query")...)
	for _, parameter := range parameters {
		if parameter.Schema == nil {
			continue
		}
		name := lowerCamel(parameter.Name)
		if name == "" {
			continue
		}
		argumentType := graphQLTypeFromOpenAPI(*parameter.Schema, upperCamel(name)+"Argument", graphqlTypeCache{}, jsonScalar, lang)
		if parameter.Required && !parameter.Schema.Nullable {
			argumentType = graphql.NewNonNull(argumentType)
		}
		arguments[name] = &graphql.ArgumentConfig{Type: argumentType, Description: graphQLRouteDescription(lang, parameter.Description)}
		sources[name] = graphQLRouteArgument{name: parameter.Name, location: parameter.In}
	}
	return arguments, sources
}

func resolvePublicReadRoute(params graphql.ResolveParams, route apiroute.Route, sources map[string]graphQLRouteArgument) (interface{}, error) {
	dependencies := dependenciesFromContext(params.Context)
	if dependencies.API == nil {
		return nil, fmt.Errorf("API route is unavailable")
	}
	request := requestFromContext(params.Context)
	if request == nil {
		return nil, fmt.Errorf("GraphQL request is unavailable")
	}
	path := route.Path
	query := url.Values{}
	for argumentName, argumentValue := range params.Args {
		source, ok := sources[argumentName]
		if !ok {
			continue
		}
		values := graphQLArgumentStrings(argumentValue)
		if source.location == "path" {
			if len(values) == 0 {
				continue
			}
			path = strings.ReplaceAll(path, "{"+source.name+"}", url.PathEscape(values[0]))
			continue
		}
		for _, value := range values {
			query.Add(source.name, value)
		}
	}
	if graphQLPathParameterPattern.MatchString(path) {
		return nil, graphQLRESTError{code: "BAD_REQUEST", status: 400, message: "Required path parameter is missing"}
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	result, err := dependencies.API.APIRequestForGraphQL(params.Context, request, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	status, _ := result["status"].(int)
	body, _ := result["body"].(map[string]interface{})
	if status < 200 || status >= 300 {
		code, _ := body["error"].(string)
		message, _ := body["message"].(string)
		if code == "" {
			code = "INTERNAL_ERROR"
		}
		if message == "" {
			message = "The REST request failed"
		}
		return nil, graphQLRESTError{code: code, status: status, message: message}
	}
	if data, ok := body["data"]; ok {
		if isHealthRoute(route) {
			return transformHealthGraphQLData(data), nil
		}
		return data, nil
	}
	if isHealthRoute(route) {
		return transformHealthGraphQLData(body), nil
	}
	return body, nil
}

func isHealthRoute(route apiroute.Route) bool {
	return route.Method == "GET" && (strings.HasSuffix(route.Path, "/healthz") || strings.HasSuffix(route.Path, "/healthz.txt"))
}

func healthGraphQLResponseSchema(schema swagger.Schema) swagger.Schema {
	entry := swagger.Schema{Type: "object", Properties: map[string]swagger.Schema{
		"name": {Type: "string"}, "status": {Type: "string"}, "message": {Type: "string", Nullable: true},
	}, Required: []string{"name", "status"}}
	stat := swagger.Schema{Type: "object", Properties: map[string]swagger.Schema{
		"name": {Type: "string"}, "value": {Type: "number"},
	}, Required: []string{"name", "value"}}
	schema.Properties["checks"] = swagger.Schema{Type: "array", Items: &entry}
	schema.Properties["stats"] = swagger.Schema{Type: "array", Items: &stat}
	return schema
}

func transformHealthGraphQLData(value interface{}) interface{} {
	data, ok := value.(map[string]interface{})
	if !ok {
		return value
	}
	for _, key := range []string{"checks", "stats"} {
		values, ok := data[key].(map[string]interface{})
		if !ok {
			continue
		}
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := make([]map[string]interface{}, 0, len(names))
		for _, name := range names {
			entry := map[string]interface{}{"name": name}
			if key == "checks" {
				entry["status"] = values[name]
				entry["message"] = nil
			} else {
				entry["value"] = values[name]
			}
			entries = append(entries, entry)
		}
		data[key] = entries
	}
	return data
}

func graphQLRouteDescription(lang, description string) string {
	if description == "" {
		return ""
	}
	key := descriptionKey(description)
	if translated := i18n.T(lang, "swagger.text."+key); translated != "swagger.text."+key {
		return translated
	}
	return graphQLDescription(lang, description)
}

func descriptionKey(english string) string {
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
	return prefix + "_" + hex.EncodeToString(digest[:6])
}

func graphQLArgumentStrings(value interface{}) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case []interface{}:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			values = append(values, fmt.Sprint(item))
		}
		return values
	case []string:
		return typed
	case bool:
		return []string{strconv.FormatBool(typed)}
	default:
		return []string{fmt.Sprint(value)}
	}
}

func graphQLFieldName(operationID string) string {
	name := lowerCamel(operationID)
	for _, prefix := range []string{"get", "list", "read", "fetch"} {
		if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
			return lowerCamel(name[len(prefix):])
		}
	}
	return name
}

func lowerCamel(value string) string {
	parts := strings.FieldsFunc(value, func(char rune) bool {
		return char == '_' || char == '-' || char == ' ' || char == '.'
	})
	if len(parts) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(strings.ToLower(parts[0][:1]))
	builder.WriteString(parts[0][1:])
	for _, part := range parts[1:] {
		if part == "" {
			continue
		}
		builder.WriteString(strings.ToUpper(part[:1]))
		builder.WriteString(part[1:])
	}
	return builder.String()
}

func upperCamel(value string) string {
	if value == "" {
		return "RouteResult"
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
