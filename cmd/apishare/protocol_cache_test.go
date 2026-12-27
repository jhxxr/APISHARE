package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClaudeCodeAttributionRendering(t *testing.T) {
	const header = "x-anthropic-billing-header: cc_version=2.x.x; cc_entrypoint=cli; cch=abc12;"
	const body = "Follow these instructions; keep this part."
	for _, sep := range []string{"\n", ""} {
		data, _ := json.Marshal(map[string]any{
			"system":   []any{map[string]string{"type": "text", "text": header + sep}, map[string]string{"type": "text", "text": body}},
			"messages": []any{map[string]string{"role": "user", "content": "hello"}},
		})
		cr, err := parseClientRequest(FormatAnthropic, data, "")
		if err != nil {
			t.Fatal(err)
		}
		original := header + sep + body
		for _, format := range []clientFormat{FormatGemini, FormatOpenAIChat, FormatOpenAIResponse, FormatAnthropic} {
			raw, err := renderProtocolRequest(format, cr, "mapped")
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			want := body
			var got string
			switch format {
			case FormatGemini:
				got = contentText(object(m["systemInstruction"])["parts"])
			case FormatOpenAIChat:
				msg := object(array(m["messages"])[0])
				if msg["role"] != "system" {
					t.Fatalf("missing system message: %s", raw)
				}
				got = str(msg["content"])
			case FormatOpenAIResponse:
				got = str(m["instructions"])
			case FormatAnthropic:
				got, want = str(m["system"]), original
			}
			if got != want || cr.System != original {
				t.Fatalf("format %v sep %q: system = %q, want %q; canonical = %q", format, sep, got, want, cr.System)
			}
		}
	}
	m, _ := decodeRenderedRequest(t, FormatGemini, `{"systemInstruction":{"parts":[{"text":"`+header+`"}]},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	if _, ok := m["systemInstruction"]; ok {
		t.Fatalf("unexpected systemInstruction: %v", m)
	}
}

func TestStripClaudeCodeAttribution(t *testing.T) {
	const prefix = "x-anthropic-billing-header: "
	for _, s := range []string{"  regular text", "intro " + prefix + "cch=a;", prefix + "other=value;\ncch=abc;", prefix + "cch=unfinished", prefix + "cch=" + strings.Repeat("a", 512) + ";", prefix + "other=cch=a;"} {
		if got := stripClaudeCodeAttribution(s); got != s {
			t.Errorf("changed %q to %q", s, got)
		}
	}
	for _, s := range []string{" \t" + prefix + "cch=a;\n  body", prefix + "cc_version=2\r\nbody", prefix + "cch=a; extra_key=x;body"} {
		if got := stripClaudeCodeAttribution(s); got != "body" {
			t.Errorf("strip %q = %q", s, got)
		}
	}
}

func TestPromptCacheKeySession(t *testing.T) {
	for _, tc := range []struct{ fields, want string }{
		{`"prompt_cache_key":"  shared  "`, "pck:shared"},
		{`"prompt_cache_key":"k","metadata":{"session_id":"sid"},"conversation_id":"cid"`, "sid"},
		{`"prompt_cache_key":"k","conversation_id":"cid"`, "cid"},
		{`"prompt_cache_key":"k","metadata":{"user_id":"{\"session_id\":\"cc\"}"}`, "cc"},
		{`"prompt_cache_key":""`, ""},
		{`"prompt_cache_key":" \t "`, ""},
		{`"prompt_cache_key":"` + strings.Repeat("x", 256) + `"`, "pck:" + strings.Repeat("x", 256)},
		{`"prompt_cache_key":"` + strings.Repeat("界", 86) + `"`, ""},
	} {
		for format, input := range map[clientFormat]string{FormatOpenAIChat: `"messages":[{"role":"user","content":"hello"}]`, FormatOpenAIResponse: `"input":"hello"`} {
			cr, err := parseClientRequest(format, []byte(`{"model":"test",`+input+`,`+tc.fields+`}`), "")
			if err != nil {
				t.Fatal(err)
			}
			if cr.ConversionError != nil {
				t.Fatal(cr.ConversionError)
			}
			if cr.SessionID != tc.want {
				t.Errorf("format %v %s: got %q, want %q", format, tc.fields, cr.SessionID, tc.want)
			}
		}
	}
}
