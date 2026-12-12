package llm

import (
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
	if err := ValidateToolSchema(def); err == nil {
		t.Fatal("expected error for required: null")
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

func TestValidateToolSchema_RejectsNullSchemaFields(t *testing.T) {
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
			if err := ValidateToolSchema(def); err == nil {
				t.Fatal("expected null schema field to be rejected")
			}
		})
	}
}
