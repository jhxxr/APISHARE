package main

import (
	"encoding/json"
	"testing"
)

func decodeRenderedRequest(t *testing.T, format clientFormat, body string) (map[string]any, *canonReq) {
	t.Helper()
	cr := &canonReq{}
	if err := enrichCanonRequest(cr, format, []byte(body)); err != nil {
		t.Fatalf("enrich request: %v", err)
	}
	rendered, err := renderProtocolRequest(format, cr, "mapped")
	if err != nil {
		t.Fatalf("render request: %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal(rendered, &result); err != nil {
		t.Fatalf("decode rendered request: %v", err)
	}
	return result, cr
}

func TestMidturnSystemPreservedInAnthropicMessages(t *testing.T) {
	body := `{"model":"alias","messages":[{"role":"system","content":"header"},{"role":"user","content":"first"},{"role":"assistant","content":"answer"},{"role":"system","content":"injected reminder"},{"role":"user","content":"next"}]}`
	cr := &canonReq{}
	if err := enrichCanonRequest(cr, FormatOpenAIChat, []byte(body)); err != nil {
		t.Fatalf("enrich request: %v", err)
	}
	rendered, err := renderProtocolRequest(FormatAnthropic, cr, "mapped")
	if err != nil {
		t.Fatalf("render request: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(rendered, &got); err != nil {
		t.Fatalf("decode rendered request: %v", err)
	}
	if cr.System != "header" || contentText(got["system"]) != "header" {
		t.Fatalf("top-level system = %#v (canon %q), want header", got["system"], cr.System)
	}
	messages := array(got["messages"])
	found := false
	for _, item := range messages {
		message := object(item)
		for _, part := range array(message["content"]) {
			if text := str(object(part)["text"]); text == "<system-reminder>\ninjected reminder\n</system-reminder>" {
				found = true
				if message["role"] != "user" {
					t.Fatalf("reminder role = %v, want user", message["role"])
				}
			}
		}
	}
	if !found {
		t.Fatal("mid-turn reminder not found in rendered Anthropic messages")
	}
}

func TestMidturnSystemDoesNotChangeTopLevelSystemAcrossTurns(t *testing.T) {
	base := `{"model":"alias","messages":[{"role":"system","content":"stable header"},{"role":"user","content":"question"},{"role":"assistant","content":"answer"}`
	firstCR := &canonReq{}
	if err := enrichCanonRequest(firstCR, FormatOpenAIChat, []byte(base+`,{"role":"system","content":"reminder one"}]}`)); err != nil {
		t.Fatal(err)
	}
	secondCR := &canonReq{}
	if err := enrichCanonRequest(secondCR, FormatOpenAIChat, []byte(base+`,{"role":"system","content":"reminder two"},{"role":"user","content":"follow-up"}]}`)); err != nil {
		t.Fatal(err)
	}
	firstBody, err := renderProtocolRequest(FormatAnthropic, firstCR, "mapped")
	if err != nil {
		t.Fatal(err)
	}
	secondBody, err := renderProtocolRequest(FormatAnthropic, secondCR, "mapped")
	if err != nil {
		t.Fatal(err)
	}
	var first, second map[string]any
	if err := json.Unmarshal(firstBody, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(secondBody, &second); err != nil {
		t.Fatal(err)
	}
	if first["system"] != second["system"] || first["system"] != "stable header" {
		t.Fatalf("top-level system changed: first=%#v second=%#v", first["system"], second["system"])
	}
}

func TestMidturnSystemInboundFormats(t *testing.T) {
	tests := []struct {
		name   string
		format clientFormat
		body   string
		want   string
	}{
		{
			name:   "chat role retained",
			format: FormatOpenAIChat,
			body:   `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"},{"role":"developer","content":"keep developer"}]}`,
			want:   "developer",
		},
		{
			name:   "responses role retained",
			format: FormatOpenAIResponse,
			body:   `{"instructions":"header","input":[{"type":"message","role":"user","content":"q"},{"type":"message","role":"assistant","content":"a"},{"type":"message","role":"system","content":"keep system"}]}`,
			want:   "system",
		},
		{
			name:   "anthropic system message retained",
			format: FormatAnthropic,
			body:   `{"system":"header","messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"},{"role":"system","content":"keep anthropic reminder"}]}`,
			want:   "user",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, cr := decodeRenderedRequest(t, test.format, test.body)
			if cr.System != "header" && test.format != FormatOpenAIChat {
				t.Fatalf("unexpected top-level system %q", cr.System)
			}
			var messages []any
			switch test.format {
			case FormatOpenAIChat:
				messages = array(got["messages"])
			case FormatOpenAIResponse:
				messages = array(got["input"])
			case FormatAnthropic:
				messages = array(got["messages"])
			}
			found := false
			for _, item := range messages {
				message := object(item)
				if test.format == FormatOpenAIResponse && str(message["type"]) != "message" {
					continue
				}
				if message["role"] != test.want {
					continue
				}
				text := contentText(message["content"])
				if test.format == FormatAnthropic && test.want == "user" {
					if str(array(message["content"])[0].(map[string]any)["text"]) == "<system-reminder>\nkeep anthropic reminder\n</system-reminder>" {
						found = true
					}
				} else if text == "keep developer" || text == "keep system" {
					found = true
				}
			}
			if !found {
				t.Fatalf("mid-turn system role/content missing from rendered messages: %#v", messages)
			}
		})
	}
}

func TestHeaderOnlySystemBehaviorUnchanged(t *testing.T) {
	got, cr := decodeRenderedRequest(t, FormatOpenAIChat, `{"messages":[{"role":"system","content":"header"},{"role":"user","content":"hello"}]}`)
	if cr.System != "header" || len(array(got["messages"])) != 2 || object(array(got["messages"])[0])["role"] != "system" || object(array(got["messages"])[0])["content"] != "header" {
		t.Fatalf("header-only system behavior changed: system=%q messages=%#v", cr.System, got["messages"])
	}
}
