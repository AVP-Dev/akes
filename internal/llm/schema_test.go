package llm

import "testing"

func TestValidateToolSchema_RejectsNullArrayKeywordsAtEveryDepth(t *testing.T) {
	tests := []struct {
		name string
		schema map[string]any
	}{
		{"required at root", map[string]any{"type":"object","required":nil}},
		{"required under anyOf", map[string]any{"type":"object","anyOf":[]any{map[string]any{"required":nil}}}},
		{"required under oneOf", map[string]any{"type":"object","oneOf":[]any{map[string]any{"properties":map[string]any{"x":map[string]any{"required":nil}}}}}},
		{"allOf null", map[string]any{"type":"object","allOf":nil}},
		{"anyOf null", map[string]any{"type":"object","anyOf":nil}},
		{"oneOf null", map[string]any{"type":"object","oneOf":nil}},
		{"prefixItems null", map[string]any{"type":"object","properties":map[string]any{"x":map[string]any{"type":"array","prefixItems":nil}}}},
		{"dependentRequired null", map[string]any{"type":"object","dependentRequired":map[string]any{"x":nil}}},
		{"nested definitions", map[string]any{"type":"object","$defs":map[string]any{"x":map[string]any{"required":nil}}}},
		{"items null", map[string]any{"type":"object","properties":map[string]any{"x":map[string]any{"type":"array","items":nil}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateToolSchema(ToolDefinition{Type:"function", Function:FunctionSchema{Name:"mcp.test.tool", Parameters:tt.schema}})
			if err == nil { t.Fatal("expected invalid schema to be rejected") }
		})
	}
}

func TestValidateToolSchema_AllowsValidJSONSchemaComposition(t *testing.T) {
	schema := map[string]any{
		"type":"object",
		"properties":map[string]any{
			"value":map[string]any{
				"anyOf":[]any{
					map[string]any{"type":"string"},
					map[string]any{"type":"null"},
				},
			},
			"choice":map[string]any{"type":"string","enum":[]any{"a",nil,"b"}},
			"tuple":map[string]any{"type":"array","prefixItems":[]any{map[string]any{"type":"string"},map[string]any{"type":"integer"}}},
		},
	}
	err := ValidateToolSchema(ToolDefinition{Type:"function",Function:FunctionSchema{Name:"valid",Parameters:schema}})
	if err != nil { t.Fatalf("valid schema rejected: %v",err) }
}

func TestValidateToolSchema_RejectsNonObjectParametersRoot(t *testing.T) {
	for _, params := range []map[string]any{
		{"type":"array"},
		{"type":nil},
		{"type":[]any{"object"}},
	} {
		err := ValidateToolSchema(ToolDefinition{Type:"function",Function:FunctionSchema{Name:"bad",Parameters:params}})
		if err == nil { t.Fatalf("expected invalid parameters root: %#v",params) }
	}
}
