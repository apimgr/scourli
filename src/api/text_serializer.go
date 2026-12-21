package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/swagger"
)

type orderedField struct {
	name  string
	value any
}

type orderedObject []orderedField

func apiResponseTextForRoute(body []byte, route swagger.Route) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	payload, err := decodeOrderedJSON(decoder)
	if err != nil {
		return nil, err
	}
	canonicalPath := strings.TrimSuffix(route.Path, ".txt")
	if canonicalPath == version.APIPrefix+"/server/healthz" || canonicalPath == "/api/healthz" {
		var health HealthResponse
		if err := json.Unmarshal(body, &health); err != nil {
			return nil, err
		}
		return []byte(formatHealthText(health)), nil
	}
	if object, ok := payload.(orderedObject); ok {
		if value, found := orderedValue(object, "ok"); found {
			if success, isBool := value.(bool); isBool && !success {
				codeValue, _ := orderedValue(object, "error")
				messageValue, _ := orderedValue(object, "message")
				code, _ := codeValue.(string)
				message, _ := messageValue.(string)
				return []byte(fmt.Sprintf("ERROR: %s: %s\n", code, message)), nil
			}
		}
		data, hasData := orderedValue(object, "data")
		messageValue, _ := orderedValue(object, "message")
		message, _ := messageValue.(string)
		if message == "" {
			message = routeMessage(route)
		}
		dataSchema := routeDataSchema(route.Response)
		if hasData {
			if route.Primary != "" {
				if dataSchema != nil {
					if _, declared := dataSchema.Properties[route.Primary]; !declared {
						return nil, fmt.Errorf("route primary %q is absent from its response schema", route.Primary)
					}
				}
				if primary, ok := data.(orderedObject); ok {
					if value, exists := orderedValue(primary, route.Primary); exists {
						return []byte(textScalar(value) + "\n"), nil
					}
				}
			}
			return serializeRouteData(data, message, dataSchema), nil
		}
		return []byte("OK: " + message + "\n"), nil
	}
	return serializeRouteData(payload, routeMessage(route), routeDataSchema(route.Response)), nil
}

func routeMessage(route swagger.Route) string {
	if route.Message != "" {
		return route.Message
	}
	switch route.Method {
	case "GET":
		return "Retrieved successfully"
	case "POST":
		if routeDeclaresCreatedResource(route.Response) {
			return "Created successfully"
		}
	case "PUT", "PATCH":
		return "Updated successfully"
	case "DELETE":
		return "Deleted successfully"
	}
	return "OK"
}

func routeDeclaresCreatedResource(response any) bool {
	schema := swagger.ResponseSchema(response)
	if schema == nil {
		return false
	}
	data, exists := schema.Properties["data"]
	if !exists {
		data = *schema
	}
	_, hasID := data.Properties["id"]
	return hasID
}

func routeDataSchema(response any) *swagger.Schema {
	schema := swagger.ResponseSchema(response)
	if schema == nil {
		return nil
	}
	if data, exists := schema.Properties["data"]; exists {
		copy := data
		return &copy
	}
	return schema
}

func decodeOrderedJSON(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch delimiter, ok := token.(json.Delim); {
	case ok && delimiter == '{':
		object := make(orderedObject, 0)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("object key is not text")
			}
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			object = append(object, orderedField{name: key, value: value})
		}
		_, err = decoder.Token()
		return object, err
	case ok && delimiter == '[':
		array := make([]any, 0)
		for decoder.More() {
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err = decoder.Token()
		return array, err
	default:
		return token, nil
	}
}

func serializeRouteData(data any, message string, schema *swagger.Schema) []byte {
	if data == nil {
		return []byte("OK: " + message + "\n")
	}
	if object, ok := data.(orderedObject); ok {
		var lines []string
		flattenObject(&lines, "", object)
		if len(lines) == 0 {
			return []byte("OK: " + message + "\n")
		}
		return []byte("OK: " + message + "\n" + strings.Join(lines, "\n") + "\n")
	}
	if values, ok := data.([]any); ok {
		if len(values) == 0 {
			return []byte("OK: " + message + "\n")
		}
		if _, hasObject := values[0].(orderedObject); hasObject {
			var output strings.Builder
			fmt.Fprintf(&output, "OK: %d items found\n", len(values))
			for index, value := range values {
				if index > 0 {
					output.WriteByte('\n')
				}
				if object, ok := value.(orderedObject); ok {
					var lines []string
					flattenObject(&lines, "", object)
					output.WriteString(strings.Join(lines, "\n"))
				}
			}
			output.WriteByte('\n')
			return []byte(output.String())
		}
		var output strings.Builder
		fmt.Fprintf(&output, "OK: %d items found\n", len(values))
		for _, value := range values {
			output.WriteString(textScalar(value))
			output.WriteByte('\n')
		}
		return []byte(output.String())
	}
	if schema != nil && schema.Type == "array" {
		return []byte("OK: " + message + "\n")
	}
	return []byte("OK: " + message + "\nvalue: " + textScalar(data) + "\n")
}

func flattenObject(lines *[]string, prefix string, object orderedObject) {
	for _, field := range object {
		name := field.name
		if prefix != "" {
			name = prefix + "." + name
		}
		switch value := field.value.(type) {
		case orderedObject:
			flattenObject(lines, name, value)
		case []any:
			parts := make([]string, len(value))
			for index, item := range value {
				parts[index] = textScalar(item)
			}
			*lines = append(*lines, name+": "+strings.Join(parts, ", "))
		default:
			*lines = append(*lines, name+": "+textScalar(value))
		}
	}
}

func orderedValue(object orderedObject, name string) (any, bool) {
	for _, field := range object {
		if field.name == name {
			return field.value, true
		}
	}
	return nil, false
}

func textScalar(value any) string {
	switch item := value.(type) {
	case nil:
		return "null"
	case string:
		return item
	case json.Number:
		return item.String()
	case bool:
		return fmt.Sprint(item)
	default:
		encoded, err := json.Marshal(item)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}
