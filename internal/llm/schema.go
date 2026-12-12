package llm

import (
	"errors"
	"fmt"
	"strings"
)

// schemaMapKeys lists object-valued keywords holding maps of subschemas.
var schemaMapKeys = []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"}

// schemaArrayKeys lists array-valued keywords. Composition keywords hold
// subschemas; required/enum/examples hold plain values validated separately.
var schemaArrayKeys = []string{"required", "enum", "examples", "allOf", "anyOf", "oneOf", "prefixItems"}

// schemaBoolOrSchemaKeys lists keywords holding either a boolean or a schema.
var schemaBoolOrSchemaKeys = []string{"additionalProperties", "unevaluatedProperties", "unevaluatedItems"}

// schemaSingleKeys lists keywords holding exactly one subschema.
var schemaSingleKeys = []string{"contains", "not", "if", "then", "else", "propertyNames", "contentSchema"}

// ValidateToolSchema reports whether a tool definition is provider-safe after
// sanitization. Repairable null constraints are accepted because
// SanitizeToolSchema removes them before any provider call; only definitions
// that cannot be repaired are rejected.
func ValidateToolSchema(def ToolDefinition) error {
	if strings.TrimSpace(def.Function.Name) == "" {
		return errors.New("tool schema is missing function name")
	}
	if def.Type != "" && def.Type != "function" {
		return fmt.Errorf("tool %q: type must be \"function\", got %q", def.Function.Name, def.Type)
	}
	_, issues := SanitizeToolSchema(def)
	for _, issue := range issues {
		if !issue.Repaired {
			return fmt.Errorf("tool %q: %s (%s)", strings.TrimSpace(def.Function.Name), issue.Path, issue.Reason)
		}
	}
	return nil
}

// ValidateToolDefinitions reports the first definition that cannot be repaired
// into a provider-safe schema.
func ValidateToolDefinitions(defs []ToolDefinition) error {
	for _, def := range defs {
		if err := ValidateToolSchema(def); err != nil {
			return err
		}
	}
	return nil
}

// ToolSchemaIssue describes one provider-incompatible construct found in a
// tool schema. Repaired issues were dropped or replaced during sanitization
// and are reported for diagnostics; unrepaired issues block provider use.
type ToolSchemaIssue struct {
	Path     string
	Reason   string
	Repaired bool
}

// SanitizeToolSchema returns a provider-safe copy of a tool definition.
// JSON null constraints (for example "required": null, "enum": null,
// "items": null, or nested null fields coming from MCP servers) are dropped
// when a valid default exists, or replaced with a permissive empty schema
// otherwise. Nested subschemas without an explicit "type" are accepted as
// valid JSON Schema. The returned definition always passes
// validateSchemaValue, so providers never see "null is not of type array"
// rejections. Issues lists every dropped or replaced construct using dotted
// paths for diagnostics.
func SanitizeToolSchema(def ToolDefinition) (ToolDefinition, []ToolSchemaIssue) {
	name := strings.TrimSpace(def.Function.Name)
	sanitized := def
	params := def.Function.Parameters
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	var issues []ToolSchemaIssue
	if rootType, ok := params["type"].(string); !ok || rootType != "object" {
		issues = append(issues, ToolSchemaIssue{Path: "parameters.type", Reason: "function parameters must be an object schema", Repaired: false})
		return ToolDefinition{}, issues
	}
	root, ok := sanitizeValue("parameters", params, &issues)
	if !ok {
		root = map[string]any{"type": "object", "properties": map[string]any{}}
		issues = append(issues, ToolSchemaIssue{Path: "parameters", Reason: "unrepairable root replaced with empty object schema", Repaired: true})
	}
	obj, ok := root.(map[string]any)
	if !ok || obj == nil {
		obj = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	sanitized.Function.Name = name
	sanitized.Function.Parameters = obj
	if sanitized.Type == "" && def.Type == "" {
		sanitized.Type = "function"
	}
	return sanitized, issues
}

// SanitizeToolDefinitions returns provider-safe copies of every tool
// definition. Repairable null constraints are sanitized per definition and
// reported in the per-tool issues map. A non-nil error means a definition
// could not be repaired at all (missing name or type conflict).
func SanitizeToolDefinitions(defs []ToolDefinition) ([]ToolDefinition, map[string][]ToolSchemaIssue, error) {
	out := make([]ToolDefinition, 0, len(defs))
	issuesByTool := make(map[string][]ToolSchemaIssue, len(defs))
	for _, def := range defs {
		name := strings.TrimSpace(def.Function.Name)
		if name == "" {
			return nil, nil, errors.New("tool schema is missing function name")
		}
		if def.Type != "" && def.Type != "function" {
			return nil, nil, fmt.Errorf("tool %q: type must be \"function\", got %q", name, def.Type)
		}
		sanitized, issues := SanitizeToolSchema(def)
		if err := validateSchemaValue(sanitized.Function.Name, "parameters", sanitized.Function.Parameters); err != nil {
			return nil, nil, err
		}
		if len(issues) > 0 {
			issuesByTool[name] = issues
		}
		out = append(out, sanitized)
	}
	return out, issuesByTool, nil
}

// sanitizeValue returns a provider-safe copy of a schema value. Null keyword
// values that carry no constraint are dropped (ok=true). Values that must
// remain schemas are replaced with an empty permissive schema when null.
// ok=false means the value cannot be repaired and the caller must substitute
// a default or fail. Every repair is recorded in issues.
func sanitizeValue(path string, value any, issues *[]ToolSchemaIssue) (any, bool) {
	if value == nil {
		*issues = append(*issues, ToolSchemaIssue{Path: path, Reason: "null replaced with empty schema", Repaired: true})
		return map[string]any{}, true
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	out := make(map[string]any, len(obj))
	if rawType, exists := obj["type"]; exists {
		if typeName, ok := rawType.(string); !ok || !validSchemaType(typeName) {
			*issues = append(*issues, ToolSchemaIssue{Path: path + ".type", Reason: "unsupported schema type", Repaired: false})
			return nil, false
		}
	}
	for key, raw := range obj {
		if raw == nil {
			*issues = append(*issues, ToolSchemaIssue{Path: path + "." + key, Reason: "null constraint dropped", Repaired: true})
			continue
		}
		switch {
		case containsKey(schemaMapKeys, key):
			children, ok := raw.(map[string]any)
			if !ok {
				return nil, false
			}
			next := make(map[string]any, len(children))
			repairable := true
			for childName, child := range children {
				clean, ok := sanitizeValue(path+"."+key+"."+childName, child, issues)
				if !ok {
					repairable = false
					break
				}
				next[childName] = clean
			}
			if !repairable {
				return nil, false
			}
			out[key] = next
		case containsKey(schemaArrayKeys, key):
			items, ok := schemaArray(raw)
			if !ok {
				return nil, false
			}
			if key == "allOf" || key == "anyOf" || key == "oneOf" || key == "prefixItems" {
				next := make([]any, 0, len(items))
				repairable := true
				for i, item := range items {
					clean, ok := sanitizeValue(fmt.Sprintf("%s.%s[%d]", path, key, i), item, issues)
					if !ok {
						repairable = false
						break
					}
					next = append(next, clean)
				}
				if !repairable {
					return nil, false
				}
				out[key] = next
			} else {
				// Use the normalized slice returned by schemaArray. A typed nil
				// slice is not equal to nil as an interface value, but encoding/json
				// serializes it as null rather than [].
				out[key] = items
			}
		case key == "items":
			if tuple, ok := schemaArray(raw); ok {
				next := make([]any, 0, len(tuple))
				repairable := true
				for i, item := range tuple {
					clean, ok := sanitizeValue(fmt.Sprintf("%s.items[%d]", path, i), item, issues)
					if !ok {
						repairable = false
						break
					}
					next = append(next, clean)
				}
				if !repairable {
					return nil, false
				}
				out[key] = next
			} else {
				clean, ok := sanitizeValue(path+"."+key, raw, issues)
				if !ok {
					return nil, false
				}
				out[key] = clean
			}
		case containsKey(schemaBoolOrSchemaKeys, key):
			if _, isBool := raw.(bool); isBool {
				out[key] = raw
				continue
			}
			clean, ok := sanitizeValue(path+"."+key, raw, issues)
			if !ok {
				return nil, false
			}
			out[key] = clean
		case containsKey(schemaSingleKeys, key):
			clean, ok := sanitizeValue(path+"."+key, raw, issues)
			if !ok {
				return nil, false
			}
			out[key] = clean
		case key == "dependentRequired":
			deps, ok := raw.(map[string]any)
			if !ok {
				return nil, false
			}
			next := make(map[string]any, len(deps))
			repairable := true
			for name, item := range deps {
				list, ok := schemaArray(item)
				if !ok {
					repairable = false
					break
				}
				next[name] = list
			}
			if !repairable {
				return nil, false
			}
			out[key] = next
		case key == "dependencies":
			deps, ok := raw.(map[string]any)
			if !ok {
				return nil, false
			}
			next := make(map[string]any, len(deps))
			repairable := true
			for name, item := range deps {
				if items, isArray := schemaArray(item); isArray {
					next[name] = items
					continue
				}
				clean, ok := sanitizeValue(path+"."+key+"."+name, item, issues)
				if !ok {
					repairable = false
					break
				}
				next[name] = clean
			}
			if !repairable {
				return nil, false
			}
			out[key] = next
		default:
			out[key] = raw
		}
	}
	return out, true
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

func validSchemaType(value string) bool {
	switch value {
	case "object", "array", "string", "boolean", "integer", "number", "null":
		return true
	default:
		return false
	}
}

func validateSchemaValue(toolName, path string, value any) error {
	obj, ok := value.(map[string]any)
	if !ok || obj == nil {
		return fmt.Errorf("tool %q: %s must be a JSON object schema, got %T", toolName, path, value)
	}

	if rawType, ok := obj["type"]; ok {
		typeName, ok := rawType.(string)
		if !ok || !validSchemaType(typeName) {
			return fmt.Errorf("tool %q: %s.type %v is not a supported JSON Schema type", toolName, path, rawType)
		}
	}

	// Keywords whose values are schemas or maps of schemas. Traverse all of them,
	// not only properties/items: MCP servers may nest constraints arbitrarily.
	for _, key := range schemaMapKeys {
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

	for _, key := range schemaArrayKeys {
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

	for _, key := range schemaBoolOrSchemaKeys {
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

	for _, key := range schemaSingleKeys {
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
		if items == nil {
			return []any{}, true
		}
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
