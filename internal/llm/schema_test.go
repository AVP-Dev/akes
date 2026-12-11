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
