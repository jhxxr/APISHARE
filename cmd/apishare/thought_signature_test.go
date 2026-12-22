package main

import (
	"testing"
	"time"
)

func thoughtSignatureDB(t *testing.T) {
	t.Helper()
	old := db
	t.Cleanup(func() { db = old })
	modelsTestDB(t)
}

func renderedSignatureParts(t *testing.T, cr *canonReq) []any {
	t.Helper()
	body, err := renderProtocolRequest(FormatGemini, cr, "gemini-3-pro")
	if err != nil {
		t.Fatal(err)
	}
	m, err := decodeProtocolObject(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range array(m["contents"]) {
		if msg := object(v); msg["role"] == "model" {
			return array(msg["parts"])
		}
	}
	t.Fatalf("no model message: %s", body)
	return nil
}

func TestThoughtSignatureReplay(t *testing.T) {
	thoughtSignatureDB(t)
	for _, tc := range []struct{ name, trailer, second string }{
		{"parallel", "", ""},
		{"trailer", `,{"text":"done"},{"thoughtSignature":"second"}`, "second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := parseProtocolResponse(FormatGemini, []byte(`{"candidates":[{"content":{"parts":[
				{"functionCall":{"name":"read","args":{}},"thoughtSignature":"first"},
				{"functionCall":{"name":"list","args":{}}}`+tc.trailer+`]}}]}`))
			if err != nil {
				t.Fatal(err)
			}
			first, second := r.Blocks[0].Call, r.Blocks[1].Call
			if first.ID == "" || second.ID == "" || first.ThoughtSignature != "first" || second.ThoughtSignature != tc.second {
				t.Fatalf("unexpected calls: %+v %+v", first, second)
			}
			// Cross-format history retains IDs, not the signatures.
			first.ThoughtSignature, second.ThoughtSignature = "", ""
			parts := renderedSignatureParts(t, &canonReq{Messages: []canonMsg{
				{Role: "user", Text: "go"},
				{Role: "assistant", Calls: []canonCall{first, second}},
				{Role: "tool", ToolID: first.ID, ToolName: first.Name, Text: "ok"},
				{Role: "tool", ToolID: second.ID, ToolName: second.Name, Text: "ok"},
			}})
			sig, present := object(parts[1])["thoughtSignature"]
			if object(parts[0])["thoughtSignature"] != "first" || present != (tc.second != "") || str(sig) != tc.second {
				t.Fatalf("unexpected replay: %v", parts)
			}
		})
	}
}

func TestThoughtSignatureStream(t *testing.T) {
	thoughtSignatureDB(t)
	d := newProtocolDecoder(FormatGemini)
	decode := func(part string) []streamDelta {
		t.Helper()
		deltas, _, err := d.decode(`{"candidates":[{"content":{"parts":[` + part + `]}}]}`)
		if err != nil {
			t.Fatal(err)
		}
		return deltas
	}
	first := decode(`{"functionCall":{"name":"read","args":{}},"thoughtSignature":"one"}`)[0].Block.Call.ID
	if first == "" || lookupThoughtSignature(first) != "one" {
		t.Fatalf("missing signature for %q", first)
	}
	second := decode(`{"functionCall":{"name":"list","args":{}}}`)[0].Block.Call.ID
	if second == "" || lookupThoughtSignature(second) != "" {
		t.Fatalf("unexpected second call %q", second)
	}
	if len(decode(`{"thoughtSignature":"two"}`)) != 0 || lookupThoughtSignature(second) != "two" || lookupThoughtSignature(first) != "one" {
		t.Fatal("signature trailer did not bind exclusively to latest call")
	}
}

func TestThoughtSignatureInboundWithoutDB(t *testing.T) {
	old := db
	db = nil
	t.Cleanup(func() { db = old })
	rememberThoughtSignature("c", "ignored")
	if lookupThoughtSignature("c") != "" {
		t.Fatal("unexpected cache hit")
	}
	for _, tc := range []struct {
		format     clientFormat
		body, want string
	}{
		{FormatGemini, `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c","name":"read","args":{}},"thoughtSignature":"native"}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"read","response":{"ok":true}}}]}]}`, "native"},
		{FormatOpenAIChat, `{"messages":[{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"read","arguments":"{}"},"extra_content":{"google":{"thought_signature":"chat"}}}]},{"role":"tool","tool_call_id":"c","content":"ok"}]}`, "chat"},
		{FormatGemini, `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c","name":"read","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"read","response":{"ok":true}}}]}]}`, ""},
	} {
		cr := &canonReq{}
		if err := enrichCanonRequest(cr, tc.format, []byte(tc.body)); err != nil {
			t.Fatal(err)
		}
		part := object(renderedSignatureParts(t, cr)[0])
		sig, present := part["thoughtSignature"]
		if part["functionCall"] == nil || present != (tc.want != "") || str(sig) != tc.want {
			t.Fatalf("want %q, got %v", tc.want, part)
		}
	}
}

func TestThoughtSignatureExpiry(t *testing.T) {
	thoughtSignatureDB(t)
	rememberThoughtSignature("c", "old")
	rememberThoughtSignature("c", "new")
	now := time.Now().Unix()
	if _, err := db.Exec(`UPDATE thought_signatures SET expires_at=?`, now+60); err != nil {
		t.Fatal(err)
	}
	if lookupThoughtSignature("c") != "new" {
		t.Fatal("upsert failed")
	}
	var expiry int64
	if err := db.QueryRow(`SELECT expires_at FROM thought_signatures WHERE call_id='c'`).Scan(&expiry); err != nil || expiry < now+30*86400 {
		t.Fatalf("renewal: %d, %v", expiry, err)
	}
	if _, err := db.Exec(`UPDATE thought_signatures SET expires_at=0`); err != nil {
		t.Fatal(err)
	}
	if lookupThoughtSignature("c") != "" {
		t.Fatal("expired signature returned")
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM thought_signatures`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cleanup: %d, %v", count, err)
	}
}
