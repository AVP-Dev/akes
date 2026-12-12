package llm

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateToolSchema validates an OpenAI-compatible function tool schema before it is sent to a provider.
func ValidateToolSchema(def ToolDefinition) error {
	if strings.TrimSpace(def.Function.Name) == "" {
		return errors.New("tool schema is missing function name")
	}
	if def.Type != "" && def.Type != "function" {
		return fmt.Errorf("tool %q: type must be \"function\", got %q", def.Function.Name, def.Type)
	}
	params := def.Function.Parameters
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return validateSchemaValue(def.Function.Name, "parameters", params)
}

// ValidateToolDefinitions validates all tool schemas and returns the first error.
func ValidateToolDefinitions(defs []ToolDefinition) error {
	for _, def := range defs {
		if err := ValidateToolSchema(def); err != nil {
			return err
		}
	}
	return nil
}

func validateSchemaValue(toolName, path string, value any) error {
	obj, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("tool %q: %s must be a JSON object schema, got %T", toolName, path, value)
	}

	if rawType, ok := obj["type"]; ok {
		typeName, ok := rawType.(string)
		if !ok {
			return fmt.Errorf("tool %q: %s.type must be a string, got %T", toolName, path, rawType)
		}
		switch typeName {
		case "object", "array", "string", "boolean", "integer", "number", "null":
		default:
			return fmt.Errorf("tool %q: %s.type %q is not supported", toolName, path, typeName)
		}
	} else {
		return fmt.Errorf("tool %q: %s.type is required", toolName, path)
	}

	if rawProps, ok := obj["properties"]; ok {
		if rawProps == nil {
			return fmt.Errorf("tool %q: %s.properties must not be null", toolName, path)
		}
		props, ok := rawProps.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.properties must be an object, got %T", toolName, path, rawProps)
		}
		for key, prop := range props {
			if err := validateSchemaValue(toolName, path+".properties."+key, prop); err != nil {
				return err
			}
		}
	}

	if rawRequired, ok := obj["required"]; ok {
		if rawRequired == nil {
			return fmt.Errorf("tool %q: %s.required must not be null", toolName, path)
		}
		items, ok := toStringSliceAny(rawRequired)
		if !ok {
			return fmt.Errorf("tool %q: %s.required must be an array of strings, got %T", toolName, path, rawRequired)
		}
		for i, item := range items {
			name, ok := item.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return fmt.Errorf("tool %q: %s.required[%d] must be a non-empty string", toolName, path, i)
			}
		}
	}

	if rawEnum, ok := obj["enum"]; ok {
		if rawEnum == nil {
			return fmt.Errorf("tool %q: %s.enum must be an array, got null", toolName, path)
		}
		if _, ok := rawEnum.([]any); !ok {
			if _, ok := rawEnum.([]string); !ok {
				return fmt.Errorf("tool %q: %s.enum must be an array, got %T", toolName, path, rawEnum)
			}
		}
	}

	if rawItems, ok := obj["items"]; ok {
		if rawItems == nil {
			return fmt.Errorf("tool %q: %s.items must be a schema or array of schemas, got null", toolName, path)
		}
		switch items := rawItems.(type) {
		case map[string]any:
			if err := validateSchemaValue(toolName, path+".items", items); err != nil {
				return err
			}
		case []any:
			for i, item := range items {
				child, ok := item.(map[string]any)
				if !ok {
					return fmt.Errorf("tool %q: %s.items[%d] must be an object schema, got %T", toolName, path, i, item)
				}
				if err := validateSchemaValue(toolName, fmt.Sprintf("%s.items[%d]", path, i), child); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("tool %q: %s.items must be a schema or array of schemas, got %T", toolName, path, rawItems)
		}
	}

	if rawAdditional, ok := obj["additionalProperties"]; ok {
		if rawAdditional == nil {
			return fmt.Errorf("tool %q: %s.additionalProperties must be a boolean or schema, got null", toolName, path)
		}
		switch additional := rawAdditional.(type) {
		case bool:
		case map[string]any:
			if err := validateSchemaValue(toolName, path+".additionalProperties", additional); err != nil {
				return err
			}
		default:
			return fmt.Errorf("tool %q: %s.additionalProperties must be a boolean or schema, got %T", toolName, path, rawAdditional)
		}
	}

	return nil
}

func toStringSliceAny(value any) ([]any, bool) {
	switch v := value.(type) {
	case []string:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out, true
	case []any:
		return v, true
	default:
		return nil, false
	}
}
