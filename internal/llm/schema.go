package llm

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateToolSchema validates a function's JSON Schema before it is sent to a provider.
// Function parameters must be an object schema. Nested JSON Schema boolean schemas are valid.
func ValidateToolSchema(def ToolDefinition) error {
	name := strings.TrimSpace(def.Function.Name)
	if name == "" {
		return errors.New("tool schema is missing function name")
	}
	if def.Type != "" && def.Type != "function" {
		return fmt.Errorf("tool %q: type must be \"function\", got %q", name, def.Type)
	}
	params := def.Function.Parameters
	if params == nil {
		return nil // buildPayload supplies the canonical empty object schema.
	}
	root, ok := params["type"].(string)
	if !ok || root != "object" {
		return fmt.Errorf("tool %q: parameters.type must be \"object\"", name)
	}
	return validateSchemaObject(name, "parameters", params)
}

func ValidateToolDefinitions(defs []ToolDefinition) error {
	for _, def := range defs {
		if err := ValidateToolSchema(def); err != nil {
			return err
		}
	}
	return nil
}

func validateSubschema(tool, path string, value any) error {
	switch v := value.(type) {
	case bool:
		return nil // JSON Schema boolean schema.
	case map[string]any:
		return validateSchemaObject(tool, path, v)
	default:
		return fmt.Errorf("tool %q: %s must be an object or boolean schema, got %T", tool, path, value)
	}
}

func validateSchemaObject(tool, path string, obj map[string]any) error {
	if raw, exists := obj["type"]; exists {
		switch v := raw.(type) {
		case string:
			if !validSchemaType(v) {
				return fmt.Errorf("tool %q: %s.type %q is not a supported JSON Schema type", tool, path, v)
			}
		case []any:
			if len(v) == 0 {
				return fmt.Errorf("tool %q: %s.type must not be empty", tool, path)
			}
			seen := map[string]bool{}
			for i, item := range v {
				s, ok := item.(string)
				if !ok || !validSchemaType(s) || seen[s] {
					return fmt.Errorf("tool %q: %s.type[%d] must be a unique supported type string", tool, path, i)
				}
				seen[s] = true
			}
		case []string:
			if len(v) == 0 {
				return fmt.Errorf("tool %q: %s.type must not be empty", tool, path)
			}
			seen := map[string]bool{}
			for i, s := range v {
				if !validSchemaType(s) || seen[s] {
					return fmt.Errorf("tool %q: %s.type[%d] must be a unique supported type string", tool, path, i)
				}
				seen[s] = true
			}
		default:
			return fmt.Errorf("tool %q: %s.type must be a string or array of strings, got %T", tool, path, raw)
		}
	}

	for _, key := range []string{"required", "enum", "examples", "allOf", "anyOf", "oneOf", "prefixItems"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		items, ok := asAnySlice(raw)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an array, got %T", tool, path, key, raw)
		}
		if key == "required" {
			seen := map[string]bool{}
			for i, item := range items {
				s, ok := item.(string)
				if !ok || strings.TrimSpace(s) == "" || seen[s] {
					return fmt.Errorf("tool %q: %s.required[%d] must be a unique non-empty string", tool, path, i)
				}
				seen[s] = true
			}
		}
		if key == "allOf" || key == "anyOf" || key == "oneOf" || key == "prefixItems" {
			for i, item := range items {
				if err := validateSubschema(tool, fmt.Sprintf("%s.%s[%d]", path, key, i), item); err != nil {
					return err
				}
			}
		}
	}

	for _, key := range []string{"items", "contains", "not", "if", "then", "else", "propertyNames", "contentSchema"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if key == "items" {
			if tuple, ok := asAnySlice(raw); ok { // Draft 7 tuple form.
				for i, item := range tuple {
					if err := validateSubschema(tool, fmt.Sprintf("%s.items[%d]", path, i), item); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := validateSubschema(tool, path+"."+key, raw); err != nil {
			return err
		}
	}

	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an object, got %T", tool, path, key, raw)
		}
		for name, child := range m {
			if err := validateSubschema(tool, path+"."+key+"."+name, child); err != nil {
				return err
			}
		}
	}

	for _, key := range []string{"additionalProperties", "unevaluatedProperties", "unevaluatedItems"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if err := validateSubschema(tool, path+"."+key, raw); err != nil {
			return err
		}
	}

	for _, key := range []string{"dependentRequired", "dependencies"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an object, got %T", tool, path, key, raw)
		}
		for name, child := range m {
			if key == "dependencies" {
				if _, isSchema := child.(map[string]any); isSchema {
					if err := validateSubschema(tool, path+"."+key+"."+name, child); err != nil {
						return err
					}
					continue
				}
				if _, isBooleanSchema := child.(bool); isBooleanSchema {
					continue
				}
			}
			items, ok := asAnySlice(child)
			if !ok {
				return fmt.Errorf("tool %q: %s.%s.%s must be an array of strings", tool, path, key, name)
			}
			seen := map[string]bool{}
			for i, item := range items {
				s, ok := item.(string)
				if !ok || strings.TrimSpace(s) == "" || seen[s] {
					return fmt.Errorf("tool %q: %s.%s.%s[%d] must be a unique non-empty string", tool, path, key, name, i)
				}
				seen[s] = true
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
