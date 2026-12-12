package llm

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateToolSchema validates the complete JSON Schema structure used by a function tool.
// The parameters root must be an object schema; nested schemas follow JSON Schema semantics.
func ValidateToolSchema(def ToolDefinition) error {
	if strings.TrimSpace(def.Function.Name) == "" {
		return errors.New("tool schema is missing function name")
	}
	if def.Type != "" && def.Type != "function" {
		return fmt.Errorf("tool %q: type must be \"function\", got %q", def.Function.Name, def.Type)
	}
	params := def.Function.Parameters
	if params == nil {
		return nil
	}
	if err := validateSchemaValue(def.Function.Name, "parameters", params, true); err != nil {
		return err
	}
	return nil
}

// ValidateToolDefinitions validates every tool schema before the request is serialized.
func ValidateToolDefinitions(defs []ToolDefinition) error {
	for _, def := range defs {
		if err := ValidateToolSchema(def); err != nil {
			return err
		}
	}
	return nil
}

func validateSchemaValue(toolName, path string, value any, root bool) error {
	obj, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("tool %q: %s must be a JSON object schema, got %T", toolName, path, value)
	}

	rawType, hasType := obj["type"]
	if root {
		if !hasType {
			return fmt.Errorf("tool %q: %s.type is required", toolName, path)
		}
		if typeName, ok := rawType.(string); !ok || typeName != "object" {
			return fmt.Errorf("tool %q: %s.type must be \"object\" for function parameters", toolName, path)
		}
	} else if hasType {
		switch t := rawType.(type) {
		case string:
			if !validSchemaType(t) {
				return fmt.Errorf("tool %q: %s.type %q is not supported", toolName, path, t)
			}
		case []string:
			if len(t) == 0 {
				return fmt.Errorf("tool %q: %s.type must not be an empty array", toolName, path)
			}
			for i, item := range t {
				if !validSchemaType(item) {
					return fmt.Errorf("tool %q: %s.type[%d] %q is not supported", toolName, path, i, item)
				}
			}
		case []any:
			if len(t) == 0 {
				return fmt.Errorf("tool %q: %s.type must not be an empty array", toolName, path)
			}
			for i, item := range t {
				name, ok := item.(string)
				if !ok || !validSchemaType(name) {
					return fmt.Errorf("tool %q: %s.type[%d] must be a supported type string", toolName, path, i)
				}
			}
		default:
			return fmt.Errorf("tool %q: %s.type must be a string or array of strings, got %T", toolName, path, rawType)
		}
	}

	// Array-valued keywords. Validate them at every nesting level, including
	// schemas under composition, definitions, and conditional keywords.
	for _, key := range []string{"required", "enum", "allOf", "anyOf", "oneOf", "prefixItems", "examples"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if raw == nil {
			return fmt.Errorf("tool %q: %s.%s must be an array, got null", toolName, path, key)
		}
		arr, ok := asAnySlice(raw)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an array, got %T", toolName, path, key, raw)
		}
		if key == "required" {
			for i, item := range arr {
				name, ok := item.(string)
				if !ok || strings.TrimSpace(name) == "" {
					return fmt.Errorf("tool %q: %s.required[%d] must be a non-empty string", toolName, path, i)
				}
			}
		}
		if key == "allOf" || key == "anyOf" || key == "oneOf" || key == "prefixItems" {
			for i, item := range arr {
				if err := validateSchemaValue(toolName, fmt.Sprintf("%s.%s[%d]", path, key, i), item, false); err != nil {
					return err
				}
			}
		}
	}

	// Single-schema keywords.
	for _, key := range []string{"items", "contains", "not", "if", "then", "else", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "contentSchema"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if raw == nil {
			return fmt.Errorf("tool %q: %s.%s must be a schema, got null", toolName, path, key)
		}
		if key == "items" {
			if arr, ok := asAnySlice(raw); ok {
				for i, item := range arr {
					if err := validateSchemaValue(toolName, fmt.Sprintf("%s.items[%d]", path, i), item, false); err != nil {
						return err
					}
				}
				continue
			}
		}
		if key == "unevaluatedProperties" || key == "unevaluatedItems" {
			if b, ok := raw.(bool); ok {
				_ = b
				continue
			}
		}
		if err := validateSchemaValue(toolName, path+"."+key, raw, false); err != nil {
			return err
		}
	}

	// Object-valued maps whose values are schemas.
	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if raw == nil {
			return fmt.Errorf("tool %q: %s.%s must be an object, got null", toolName, path, key)
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an object, got %T", toolName, path, key, raw)
		}
		for name, child := range m {
			if err := validateSchemaValue(toolName, path+"."+key+"."+name, child, false); err != nil {
				return err
			}
		}
	}

	// additionalProperties may be either a boolean or a schema.
	if raw, exists := obj["additionalProperties"]; exists {
		if raw == nil {
			return fmt.Errorf("tool %q: %s.additionalProperties must be a boolean or schema, got null", toolName, path)
		}
		if schema, ok := raw.(map[string]any); ok {
			if err := validateSchemaValue(toolName, path+".additionalProperties", schema, false); err != nil {
				return err
			}
		} else if _, ok := raw.(bool); !ok {
			return fmt.Errorf("tool %q: %s.additionalProperties must be a boolean or schema, got %T", toolName, path, raw)
		}
	}

	// dependentRequired and legacy dependencies contain arrays of property names.
	for _, key := range []string{"dependentRequired", "dependencies"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if raw == nil {
			return fmt.Errorf("tool %q: %s.%s must be an object, got null", toolName, path, key)
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an object, got %T", toolName, path, key, raw)
		}
		for name, child := range m {
			if child == nil {
				return fmt.Errorf("tool %q: %s.%s.%s must not be null", toolName, path, key, name)
			}
			if key == "dependencies" {
				if schema, ok := child.(map[string]any); ok {
					if err := validateSchemaValue(toolName, path+"."+key+"."+name, schema, false); err != nil {
						return err
					}
					continue
				}
			}
			arr, ok := asAnySlice(child)
			if !ok {
				return fmt.Errorf("tool %q: %s.%s.%s must be an array of strings", toolName, path, key, name)
			}
			for i, item := range arr {
				if s, ok := item.(string); !ok || strings.TrimSpace(s) == "" {
					return fmt.Errorf("tool %q: %s.%s.%s[%d] must be a non-empty string", toolName, path, key, name, i)
				}
			}
		}
	}

	return nil
}

func validSchemaType(value string) bool {
	switch value {
	case "object", "array", "string", "boolean", "integer", "number", "null":
		return true
	default:
		return false
	}
}

func asAnySlice(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return v, true
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}
