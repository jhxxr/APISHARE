package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// Build the history directly so the first parallel call has a signature
// without a database fixture. The unsigned ID is reserved for this test.
func determinismHistory() *canonReq {
	const signed = "test_protocol_determinism_signed"
	const unsigned = "test_protocol_determinism_unsigned"
	budget := 4096
	return &canonReq{
		System:       "x-anthropic-billing-header: cc_version=2.x.x; cc_entrypoint=cli; cch=abc12;\nBe precise.",
		ThinkingMode: "enabled", ThinkingBudget: &budget, MaxTokens: 8192,
		Tools: []canonTool{
			{Name: "summarize", Schema: map[string]any{
				"type": "object", "properties": map[string]any{
					"options": map[string]any{"type": "object", "properties": map[string]any{
						"mode": map[string]any{"type": "string", "enum": []string{"min", "max"}},
						"values": map[string]any{"type": "array", "items": map[string]any{"type": "number"},
							"default": []json.Number{"1", "1.0", "1e3", "9007199254740993", "2.5"}},
					}},
				},
			}},
			{Name: "audit", Schema: map[string]any{"type": "object", "properties": map[string]any{}}},
		},
		Messages: []canonMsg{
			{Role: "user", Text: "Find the maximum and audit it."},
			{Role: "assistant", Reasoning: "Run both checks.", Calls: []canonCall{
				{ID: signed, Name: "summarize", ThoughtSignature: "c2ln", Arguments: `{"options":{"mode":"max","values":[1,1.0,1e3,9007199254740993,2.5]}}`},
				{ID: unsigned, Name: "audit", Arguments: `{}`},
			}},
			{Role: "tool", ToolID: signed, ToolName: "summarize", Text: `{"max":9007199254740993}`},
			{Role: "tool", ToolID: unsigned, ToolName: "audit", Text: "ok"},
			{Role: "assistant", Text: "Checks complete."},
			{Role: "system", Text: "Keep integers exact."},
			{Role: "user", Text: "Report the result."},
		},
	}
}

func renderDeterministic(t *testing.T, format clientFormat, model string, cr *canonReq, count int) []byte {
	t.Helper()
	var first []byte
	for i := 1; i <= count; i++ {
		wire, err := renderProtocolRequest(format, cr, model)
		if err != nil {
			t.Fatalf("%v render %d: %v", format, i, err)
		}
		if i == 1 {
			first = bytes.Clone(wire)
		} else if !bytes.Equal(first, wire) {
			t.Fatalf("%v render %d differs:\nfirst: %s\n  got: %s", format, i, first, wire)
		}
	}
	return first
}

func TestProtocolRenderDeterminism(t *testing.T) {
	cr, original := determinismHistory(), determinismHistory()
	gemini := renderDeterministic(t, FormatGemini, "gemini-4-carbon", cr, 50)
	if !reflect.DeepEqual(cr, original) {
		t.Fatal("Gemini rendering mutated the canonical request")
	}
	if bytes.Contains(gemini, []byte("x-anthropic-billing-header:")) {
		t.Fatal("Gemini retained Claude Code attribution")
	}
	for _, want := range []string{
		`"systemInstruction":{"parts":[{"text":"Be precise."}]}`,
		`"thinkingConfig":{"thinkingLevel":"medium"}`,
		`"thoughtSignature":"c2ln"`, `"id":"test_protocol_determinism_unsigned"`,
		// Match the exact numeric tokens independently in the schema and args,
		// without a float64 round trip that could hide precision loss.
		`"default":[1,1.0,1e3,9007199254740993,2.5]`,
		`"values":[1,1.0,1e3,9007199254740993,2.5]`,
	} {
		if !bytes.Contains(gemini, []byte(want)) {
			t.Errorf("missing %s in %s", want, gemini)
		}
	}
	reminder, err := json.Marshal("<system-reminder>\nKeep integers exact.\n</system-reminder>")
	if err != nil || !bytes.Contains(gemini, reminder) {
		t.Errorf("missing mid-turn reminder: %s", gemini)
	}
	renderDeterministic(t, FormatOpenAIChat, "gpt-5", cr, 20)
	anthropic := renderDeterministic(t, FormatAnthropic, "claude-sonnet-4-5", cr, 20)
	var body struct{ System string }
	if err := json.Unmarshal(anthropic, &body); err != nil || body.System != original.System {
		t.Errorf("Anthropic did not preserve original system: %s / %v", anthropic, err)
	}
	if !reflect.DeepEqual(cr, original) {
		t.Fatal("cross-format rendering mutated the canonical request")
	}
}

func TestGeminiToolOrderDeterminism(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		cr := determinismHistory()
		if reverse {
			slices.Reverse(cr.Tools)
		}
		var want, got []string
		for _, tool := range cr.Tools {
			want = append(want, tool.Name)
		}
		wire := renderDeterministic(t, FormatGemini, "gemini-4-carbon", cr, 2)
		var body struct {
			Tools []struct{ FunctionDeclarations []struct{ Name string } }
		}
		if err := json.Unmarshal(wire, &body); err != nil {
			t.Fatal(err)
		}
		for _, group := range body.Tools {
			for _, decl := range group.FunctionDeclarations {
				got = append(got, decl.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("functionDeclarations order %v, want %v", got, want)
		}
	}
}

func TestGeminiSchemaKeyOrderDeterminism(t *testing.T) {
	render := func(schema string) []byte {
		t.Helper()
		body := `{"model":"claude-sonnet-4-5","max_tokens":128,"messages":[{"role":"user","content":"lookup"}],"tools":[{"name":"lookup","input_schema":` + schema + `}]}`
		cr, err := parseClientRequest(FormatAnthropic, []byte(body), "")
		if err != nil {
			t.Fatal(err)
		}
		return renderDeterministic(t, FormatGemini, "gemini-4-carbon", cr, 2)
	}
	a := render(`{"type":"object","properties":{"id":{"type":"integer","maximum":9007199254740993},"tag":{"type":"string"}}}`)
	b := render(`{"properties":{"tag":{"type":"string"},"id":{"maximum":9007199254740993,"type":"integer"}},"type":"object"}`)
	if !bytes.Equal(a, b) || !bytes.Contains(a, []byte(`"maximum":9007199254740993`)) {
		t.Fatalf("schema key order changed output or lost integer precision:\n%s\n%s", a, b)
	}
}
