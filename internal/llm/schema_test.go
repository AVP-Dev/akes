package llm

import (
	"encoding/json"
	"testing"
)

func TestValidateToolSchema_RequiredNull(t *testing.T) {
	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name: "t",
			Parameters: map[string]any{
				"type":     "object",
				"required": nil,
			},
		},
	}
	sanitized, issues := SanitizeToolSchema(def)
	if len(issues) == 0 {
		t.Fatal("expected null required to be reported")
	}
	if err := ValidateToolSchema(def); err != nil {
		t.Fatalf("repairable null required must be accepted: %v", err)
	}
	if _, exists := sanitized.Function.Parameters["required"]; exists {
		t.Fatal("null required must be dropped during sanitization")
	}
	if err := validateSchemaValue("t", "parameters", sanitized.Function.Parameters); err != nil {
		t.Fatalf("sanitized schema must validate: %v", err)
	}
}

func TestValidateToolSchema_InvalidFieldType(t *testing.T) {
	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name: "t",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x": map[string]any{"type": 123},
				},
			},
		},
	}
	if err := ValidateToolSchema(def); err == nil {
		t.Fatal("expected error for invalid field type")
	}
}

func TestValidateToolSchema_NilParameters(t *testing.T) {
	def := ToolDefinition{
		Type:     "function",
		Function: FunctionSchema{Name: "t"},
	}
	if err := ValidateToolSchema(def); err != nil {
		t.Fatalf("nil parameters should be accepted as empty object: %v", err)
	}
}

func TestValidateToolSchema_ValidEmptyObject(t *testing.T) {
	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name:       "t",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
	if err := ValidateToolSchema(def); err != nil {
		t.Fatalf("valid empty object schema rejected: %v", err)
	}
}

func TestValidateToolSchema_SanitizesNullSchemaFields(t *testing.T) {
	tests := []struct {
		name   string
		schema map[string]any
	}{
		{name: "enum", schema: map[string]any{"type": "string", "enum": nil}},
		{name: "properties", schema: map[string]any{"type": "object", "properties": nil}},
		{name: "items", schema: map[string]any{"type": "array", "items": nil}},
		{name: "additionalProperties", schema: map[string]any{"type": "object", "additionalProperties": nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := ToolDefinition{
				Type: "function",
				Function: FunctionSchema{
					Name: "mcp.example." + tt.name,
					Parameters: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"value": tt.schema,
						},
					},
				},
			}
			sanitized, issues := SanitizeToolSchema(def)
			if len(issues) == 0 {
				t.Fatal("expected null schema field to be reported")
			}
			if err := ValidateToolSchema(def); err != nil {
				t.Fatalf("repairable null schema field must be accepted: %v", err)
			}
			if err := validateSchemaValue(sanitized.Function.Name, "parameters", sanitized.Function.Parameters); err != nil {
				t.Fatalf("sanitized schema must validate: %v", err)
			}
		})
	}
}

func TestValidateToolSchema_SanitizesNestedCompositionAndDefinitions(t *testing.T) {
	tests := []struct {
		name   string
		schema map[string]any
	}{
		{
			name: "anyOf enum null",
			schema: map[string]any{"type": "object", "anyOf": []any{
				map[string]any{"type": "string", "enum": nil},
			}},
		},
		{
			name: "oneOf required null",
			schema: map[string]any{"type": "object", "oneOf": []any{
				map[string]any{"type": "object", "required": nil},
			}},
		},
		{
			name: "allOf properties null",
			schema: map[string]any{"type": "object", "allOf": []any{
				map[string]any{"type": "object", "properties": nil},
			}},
		},
		{
			name: "definitions nested array items null",
			schema: map[string]any{"type": "object", "definitions": map[string]any{
				"entry": map[string]any{"type": "array", "items": nil},
			}},
		},
		{
			name: "dependentSchemas nested schema null",
			schema: map[string]any{"type": "object", "dependentSchemas": map[string]any{
				"flag": map[string]any{"type": "string", "enum": nil},
			}},
		},
		{
			name: "prefixItems null",
			schema: map[string]any{"type": "object", "properties": map[string]any{
				"tuple": map[string]any{"type": "array", "prefixItems": nil},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := ToolDefinition{
				Type: "function",
				Function: FunctionSchema{
					Name:       "mcp.server.tool",
					Parameters: tt.schema,
				},
			}
			if err := ValidateToolSchema(def); err != nil {
				t.Fatalf("repairable nested null must be accepted: %v", err)
			}
			sanitized, issues := SanitizeToolSchema(def)
			if len(issues) == 0 {
				t.Fatal("expected nested null to be reported")
			}
			if err := validateSchemaValue(def.Function.Name, "parameters", sanitized.Function.Parameters); err != nil {
				t.Fatalf("sanitized nested schema must validate: %v", err)
			}
		})
	}
}

func TestValidateToolSchema_AcceptsNestedSchemasWithoutType(t *testing.T) {
	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name: "mcp.server.optional-type",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"filter": map[string]any{
						"properties": map[string]any{
							"value": map[string]any{"minimum": 1},
						},
					},
					"constraints": map[string]any{
						"allOf": []any{
							map[string]any{"minimum": 1},
							map[string]any{"maximum": 10},
						},
					},
				},
			},
		},
	}
	sanitized, issues := SanitizeToolSchema(def)
	if len(issues) != 0 {
		t.Fatalf("valid nested JSON Schema without type must not report issues: %+v", issues)
	}
	if err := ValidateToolSchema(def); err != nil {
		t.Fatalf("valid nested JSON Schema without type was rejected: %v", err)
	}
	if err := validateSchemaValue(def.Function.Name, "parameters", sanitized.Function.Parameters); err != nil {
		t.Fatalf("sanitized typeless schema must validate: %v", err)
	}
}

func TestValidateToolSchema_RequiresObjectRootParameters(t *testing.T) {
	for _, schema := range []map[string]any{
		{"properties": map[string]any{}},
		{"type": "string"},
		{"type": nil},
	} {
		def := ToolDefinition{
			Type:     "function",
			Function: FunctionSchema{Name: "mcp.server.invalid-root", Parameters: schema},
		}
		if err := ValidateToolSchema(def); err == nil {
			t.Fatalf("expected invalid root parameters to be rejected: %#v", schema)
		}
		if _, issues := SanitizeToolSchema(def); len(issues) == 0 {
			t.Fatalf("expected root issue to be reported: %#v", schema)
		}
	}
}

func TestValidateToolSchema_AcceptsValidNestedSchemas(t *testing.T) {
	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name: "mcp.server.valid",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode": map[string]any{"type": "string", "enum": []any{"fast", "safe"}},
				},
				"anyOf": []any{
					map[string]any{"type": "object", "properties": map[string]any{
						"count": map[string]any{"type": "integer"},
					}},
					map[string]any{"type": "null"},
				},
				"$defs": map[string]any{
					"label": map[string]any{"type": "string"},
				},
			},
		},
	}
	if err := ValidateToolSchema(def); err != nil {
		t.Fatalf("valid nested schema rejected: %v", err)
	}
}


func TestSanitizeToolSchema_NormalizesTypedNilArrayKeywords(t *testing.T) {
	var nilAny []any
	var nilStrings []string

	def := ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name: "typed-nil-arrays",
			Parameters: map[string]any{
				"type":     "object",
				"required": nilAny,
				"properties": map[string]any{
					"status": map[string]any{"type": "string", "enum": nilStrings},
					"nested": map[string]any{"type": "object", "anyOf": nilAny},
				},
			},
		},
	}

	sanitized, issues := SanitizeToolSchema(def)
	if len(issues) != 0 {
		t.Fatalf("typed nil arrays must normalize without issues: %+v", issues)
	}
	if err := validateSchemaValue(def.Function.Name, "parameters", sanitized.Function.Parameters); err != nil {
		t.Fatalf("sanitized schema must validate: %v", err)
	}

	encoded, err := json.Marshal(sanitized.Function.Parameters)
	if err != nil {
		t.Fatalf("marshal sanitized parameters: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("unmarshal sanitized parameters: %v", err)
	}
	if got["required"] == nil {
		t.Fatalf("required must serialize as [], got %s", encoded)
	}

	props := got["properties"].(map[string]any)
	if props["status"].(map[string]any)["enum"] == nil {
		t.Fatalf("enum must serialize as [], got %s", encoded)
	}
	if props["nested"].(map[string]any)["anyOf"] == nil {
		t.Fatalf("anyOf must serialize as [], got %s", encoded)
	}
}
