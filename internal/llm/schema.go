package llm

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateToolSchema validates an OpenAI-compatible function tool schema before it is sent to a provider.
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
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	rootType, ok := params["type"].(string)
	if !ok || rootType != "object" {
		return fmt.Errorf("tool %q: parameters.type must be \"object\"", name)
	}
	return validateSchemaValue(name, "parameters", params)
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
	if !ok || obj == nil {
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
	}

	// Keywords whose values are schemas or maps of schemas. Traverse all of them,
	// not only properties/items: MCP servers may nest constraints arbitrarily.
	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if raw == nil {
			return fmt.Errorf("tool %q: %s.%s must be an object, got null", toolName, path, key)
		}
		children, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an object, got %T", toolName, path, key, raw)
		}
		for childName, child := range children {
			if err := validateSchemaValue(toolName, path+"."+key+"."+childName, child); err != nil {
				return err
			}
		}
	}

	for _, key := range []string{"required", "enum", "examples", "allOf", "anyOf", "oneOf", "prefixItems"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		items, ok := schemaArray(raw)
		if !ok {
			return fmt.Errorf("tool %q: %s.%s must be an array, got %T", toolName, path, key, raw)
		}
		switch key {
		case "required":
			for i, item := range items {
				name, ok := item.(string)
				if !ok || strings.TrimSpace(name) == "" {
					return fmt.Errorf("tool %q: %s.required[%d] must be a non-empty string", toolName, path, i)
				}
			}
		case "allOf", "anyOf", "oneOf", "prefixItems":
			for i, item := range items {
				if err := validateSchemaValue(toolName, fmt.Sprintf("%s.%s[%d]", path, key, i), item); err != nil {
					return err
				}
			}
		}
	}

	if rawItems, exists := obj["items"]; exists {
		switch items := rawItems.(type) {
		case map[string]any:
			if err := validateSchemaValue(toolName, path+".items", items); err != nil {
				return err
			}
		case []any:
			for i, item := range items {
				if err := validateSchemaValue(toolName, fmt.Sprintf("%s.items[%d]", path, i), item); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("tool %q: %s.items must be a schema or array of schemas, got %T", toolName, path, rawItems)
		}
	}

	for _, key := range []string{"additionalProperties", "unevaluatedProperties", "unevaluatedItems"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		switch child := raw.(type) {
		case bool:
		case map[string]any:
			if err := validateSchemaValue(toolName, path+"."+key, child); err != nil {
				return err
			}
		default:
			return fmt.Errorf("tool %q: %s.%s must be a boolean or schema, got %T", toolName, path, key, raw)
		}
	}

	for _, key := range []string{"contains", "not", "if", "then", "else", "propertyNames"} {
		raw, exists := obj[key]
		if !exists {
			continue
		}
		if err := validateSchemaValue(toolName, path+"."+key, raw); err != nil {
			return err
		}
	}

	if raw, exists := obj["dependentRequired"]; exists {
		if raw == nil {
			return fmt.Errorf("tool %q: %s.dependentRequired must be an object, got null", toolName, path)
		}
		dependencies, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.dependentRequired must be an object, got %T", toolName, path, raw)
		}
		for key, value := range dependencies {
			items, ok := schemaArray(value)
			if !ok {
				return fmt.Errorf("tool %q: %s.dependentRequired.%s must be an array, got %T", toolName, path, key, value)
			}
			for i, item := range items {
				if name, ok := item.(string); !ok || strings.TrimSpace(name) == "" {
					return fmt.Errorf("tool %q: %s.dependentRequired.%s[%d] must be a non-empty string", toolName, path, key, i)
				}
			}
		}
	}

	if raw, exists := obj["dependencies"]; exists {
		if raw == nil {
			return fmt.Errorf("tool %q: %s.dependencies must be an object, got null", toolName, path)
		}
		dependencies, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("tool %q: %s.dependencies must be an object, got %T", toolName, path, raw)
		}
		for key, value := range dependencies {
			if items, isArray := schemaArray(value); isArray {
				for i, item := range items {
					if name, ok := item.(string); !ok || strings.TrimSpace(name) == "" {
						return fmt.Errorf("tool %q: %s.dependencies.%s[%d] must be a non-empty string", toolName, path, key, i)
					}
				}
				continue
			}
			if err := validateSchemaValue(toolName, path+".dependencies."+key, value); err != nil {
				return err
			}
		}
	}

	return nil
}

func schemaArray(value any) ([]any, bool) {
	switch items := value.(type) {
	case []any:
		return items, true
	case []string:
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}
