package swagger

import (
	"reflect"
	"strconv"
	"strings"
	"time"
)

// SchemaFromModel derives an OpenAPI schema from a concrete Go request or
// response model. JSON names are used for body models; query tags take
// precedence for query parameter models.
func SchemaFromModel(model any) *Schema {
	if model == nil {
		return nil
	}
	typeOf := reflect.TypeOf(model)
	for typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	return schemaFromType(typeOf, make(map[reflect.Type]bool))
}

func schemaFromType(typeOf reflect.Type, ancestors map[reflect.Type]bool) *Schema {
	for typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	if typeOf == reflect.TypeOf(time.Time{}) {
		return &Schema{Type: "string", Format: "date-time"}
	}
	if typeOf.Kind() == reflect.Struct {
		if ancestors[typeOf] {
			return &Schema{Type: "object"}
		}
		ancestors[typeOf] = true
		defer delete(ancestors, typeOf)
	}
	switch typeOf.Kind() {
	case reflect.Struct:
		schema := &Schema{Type: "object", Properties: make(map[string]Schema)}
		for index := 0; index < typeOf.NumField(); index++ {
			field := typeOf.Field(index)
			if field.PkgPath != "" {
				continue
			}
			name, options := modelFieldName(field)
			if name == "-" || name == "" {
				continue
			}
			property := schemaFromType(field.Type, ancestors)
			property.Description = field.Tag.Get("description")
			if format := field.Tag.Get("format"); format != "" {
				property.Format = format
			}
			if minimum, err := strconv.Atoi(field.Tag.Get("minLength")); err == nil {
				property.MinLength = minimum
			}
			if maximum, err := strconv.Atoi(field.Tag.Get("maxLength")); err == nil {
				property.MaxLength = maximum
			}
			if example := field.Tag.Get("example"); example != "" {
				property.Example = example
			}
			schema.Properties[name] = *property
			if field.Tag.Get("required") == "true" || strings.Contains(field.Tag.Get("validate"), "required") || strings.Contains(options, "required") {
				schema.Required = append(schema.Required, name)
			}
		}
		if len(schema.Properties) == 0 {
			schema.Properties = nil
		}
		return schema
	case reflect.Slice, reflect.Array:
		return &Schema{Type: "array", Items: schemaFromType(typeOf.Elem(), ancestors)}
	case reflect.Map:
		return &Schema{Type: "object", AdditionalProperties: schemaFromType(typeOf.Elem(), ancestors)}
	case reflect.String:
		return &Schema{Type: "string"}
	case reflect.Bool:
		return &Schema{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &Schema{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return &Schema{Type: "number"}
	case reflect.Interface:
		return &Schema{}
	default:
		return &Schema{}
	}
}

func modelFieldName(field reflect.StructField) (string, string) {
	if queryName := field.Tag.Get("query"); queryName != "" {
		parts := strings.Split(queryName, ",")
		return parts[0], strings.Join(parts[1:], ",")
	}
	jsonName := field.Tag.Get("json")
	parts := strings.Split(jsonName, ",")
	if len(parts) > 0 && parts[0] != "" {
		return parts[0], strings.Join(parts[1:], ",")
	}
	return field.Name, ""
}

// ParametersFromModel derives named path or query parameters from a model's
// tags while preserving the model's declared field order.
func ParametersFromModel(model any, location string) []Parameter {
	if model == nil || (location != "path" && location != "query") {
		return nil
	}
	typeOf := reflect.TypeOf(model)
	for typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	if typeOf.Kind() != reflect.Struct {
		return nil
	}
	parameters := make([]Parameter, 0, typeOf.NumField())
	for index := 0; index < typeOf.NumField(); index++ {
		field := typeOf.Field(index)
		if field.PkgPath != "" {
			continue
		}
		var name string
		if location == "path" {
			name = field.Tag.Get("path")
		} else {
			name = field.Tag.Get("query")
		}
		if name == "" {
			continue
		}
		parts := strings.Split(name, ",")
		name = parts[0]
		schema := schemaFromType(field.Type, make(map[reflect.Type]bool))
		schema.Description = field.Tag.Get("description")
		schema.Format = field.Tag.Get("format")
		parameters = append(parameters, Parameter{
			Name:        name,
			In:          location,
			Description: schema.Description,
			Required:    field.Tag.Get("required") == "true" || strings.Contains(field.Tag.Get("validate"), "required"),
			Schema:      schema,
		})
	}
	return parameters
}

// RequestBodyFromModel derives the JSON body schema for a concrete model.
func RequestBodyFromModel(model any, required bool) *RequestBody {
	schema := SchemaFromModel(model)
	if schema == nil {
		return nil
	}
	return &RequestBody{
		Required: required,
		Content:  map[string]MediaType{"application/json": {Schema: schema}},
	}
}
