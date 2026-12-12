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


func TestValidateToolSchema_RejectsNestedNullArrayKeywords(t *testing.T) {
	tests := []struct {
		name string
		schema map[string]any
	}{
		{"enum", map[string]any{"type":"string","enum":nil}},
		{"properties", map[string]any{"type":"object","properties":nil}},
		{"items", map[string]any{"type":"array","items":nil}},
		{"additionalProperties", map[string]any{"type":"object","additionalProperties":nil}},
		{"required under anyOf", map[string]any{"type":"object","anyOf":[]any{map[string]any{"required":nil}}}},
		{"allOf", map[string]any{"type":"object","allOf":nil}},
		{"anyOf", map[string]any{"type":"object","anyOf":nil}},
		{"oneOf", map[string]any{"type":"object","oneOf":nil}},
		{"prefixItems", map[string]any{"type":"object","properties":map[string]any{"x":map[string]any{"type":"array","prefixItems":nil}}}},
		{"dependentRequired", map[string]any{"type":"object","dependentRequired":map[string]any{"x":nil}}},
		{"definitions", map[string]any{"type":"object","$defs":map[string]any{"x":map[string]any{"required":nil}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := ToolDefinition{Type:"function", Function:FunctionSchema{Name:"mcp.test.tool", Parameters:map[string]any{"type":"object","properties":map[string]any{"value":tt.schema}}}}
			if err := ValidateToolSchema(def); err == nil { t.Fatal("expected invalid schema to be rejected") }
		})
	}
}

func TestValidateToolSchema_AllowsValidJSONSchemaConstructs(t *testing.T) {
	schema := map[string]any{
		"type":"object",
		"properties":map[string]any{
			"value":map[string]any{"anyOf":[]any{map[string]any{"type":"string"}, map[string]any{"type":"null"}}},
			"choice":map[string]any{"type":"string","enum":[]any{"a",nil,"b"}},
			"tuple":map[string]any{"type":"array","prefixItems":[]any{map[string]any{"type":"string"},map[string]any{"type":"integer"}}},
			"anything":true,
		},
	}
	if err := ValidateToolSchema(ToolDefinition{Type:"function",Function:FunctionSchema{Name:"valid",Parameters:schema}}); err != nil { t.Fatalf("valid schema rejected: %v",err) }
}

func TestValidateToolSchema_RejectsNonObjectParametersRoot(t *testing.T) {
	for _, params := range []map[string]any{{"type":"array"},{"type":nil},{"type":[]any{"object"}}} {
		if err := ValidateToolSchema(ToolDefinition{Type:"function",Function:FunctionSchema{Name:"bad",Parameters:params}}); err == nil {
			t.Fatalf("expected invalid parameters root: %#v",params)
		}
	}
}
