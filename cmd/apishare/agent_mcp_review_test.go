package main

// Independent HTTP-boundary security regressions for the MCP migration. All
// persistence is a temporary fixture; outbound requests only reach mock servers.
import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func mcpReviewRouter(t *testing.T) (*gin.Engine, string, string) {
	t.Helper()
	r, full, read := agentOpsTestRouter(t)
	// Reset process-local test state while preserving the enclosing suite's
	// fixture. No test inspects the registry to assert execution outcomes.
	agentMCPPreparations.Lock()
	oldEntries, oldKeys := agentMCPPreparations.entries, agentMCPPreparations.keys
	agentMCPPreparations.entries = map[string]*agentMCPPreparation{}
	agentMCPPreparations.keys = map[string]string{}
	agentMCPPreparations.Unlock()
	t.Cleanup(func() {
		agentMCPPreparations.Lock()
		agentMCPPreparations.entries, agentMCPPreparations.keys = oldEntries, oldKeys
		agentMCPPreparations.Unlock()
	})
	registerAgentMCPRoutes(r)
	return r, full, read
}

func mcpReviewRequest(r http.Handler, method, path, token, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func mcpReviewRPC(t *testing.T, r http.Handler, token, method, params string) map[string]json.RawMessage {
	t.Helper()
	// These tests target validation rather than the independent auth throttle.
	agentKeyRates = newAgentKeyRateRegistry()
	body := `{"jsonrpc":"2.0","id":"review-1","method":` + fmt.Sprintf("%q", method)
	if params != "" {
		body += `,"params":` + params
	}
	body += `}`
	w := mcpReviewRequest(r, "POST", "/mcp", token, body, nil)
	return mcpReviewEnvelope(t, w)
}

func mcpReviewEnvelope(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("RPC HTTP status=%d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("MCP response is cacheable")
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON-RPC: %v: %s", err, w.Body.String())
	}
	if string(out["jsonrpc"]) != `"2.0"` {
		t.Fatalf("missing JSON-RPC version: %s", w.Body.String())
	}
	return out
}

func mcpReviewError(t *testing.T, out map[string]json.RawMessage, code int) {
	t.Helper()
	var e struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(out["error"], &e); err != nil || e.Code != code || len(out["result"]) != 0 {
		t.Fatalf("want RPC error %d, got %+v (%v)", code, out, err)
	}
}

func mcpReviewCall(t *testing.T, r http.Handler, token, name, args string) map[string]json.RawMessage {
	t.Helper()
	out := mcpReviewRPC(t, r, token, "tools/call", `{"name":`+fmt.Sprintf("%q", name)+`,"arguments":`+args+`}`)
	if len(out["error"]) != 0 {
		t.Fatalf("tool %s RPC error: %s", name, out["error"])
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(out["result"], &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func mcpReviewToolError(t *testing.T, result map[string]json.RawMessage) {
	t.Helper()
	if string(result["isError"]) != "true" {
		t.Fatalf("tool failure missing isError=true: %+v", result)
	}
}

func TestAgentMCPReviewAuthenticationAndIsolation(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	if err := dbInsertKey(&ApiKey{Name: "ordinary inference", Key: "sk-mcp-review", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, token := range []string{"", "sk-mcp-review", makeAdminToken(), "apim-invalid", full + "x"} {
		w := mcpReviewRequest(r, "POST", "/mcp", token, ping, nil)
		if w.Code != 401 {
			t.Errorf("non-management token accepted: %d %s", w.Code, w.Body.String())
		}
	}
	for _, headers := range []map[string]string{
		{"Cookie": sessionCookie + "=" + makeAdminToken()},
		{"Cookie": "token=" + full},
		{"x-api-key": full}, {"x-goog-api-key": full},
		{"Authorization": full}, {"Authorization": "Basic " + full}, {"Authorization": "Bearer  " + full},
	} {
		w := mcpReviewRequest(r, "POST", "/mcp", "", ping, headers)
		if w.Code != 401 {
			t.Errorf("alternate credential accepted: %d %s", w.Code, w.Body.String())
		}
	}
	w := mcpReviewRequest(r, "POST", "/mcp?key="+full, "", ping, nil)
	if w.Code != 400 && w.Code != 401 {
		t.Fatalf("query token accepted: %d %s", w.Code, w.Body.String())
	}
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(ping))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Add("Authorization", "Bearer "+full)
	req.Header.Add("Authorization", "Bearer "+full)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("duplicate authorization headers accepted")
	}
	if out := mcpReviewRPC(t, r, full, "ping", `{}`); len(out["error"]) != 0 {
		t.Fatalf("valid key denied: %+v", out)
	}
	if _, err := db.Exec(`UPDATE agent_management_keys SET enabled=0 WHERE token_hash=?`, agentKeyDigest(full)); err != nil {
		t.Fatal(err)
	}
	w = mcpReviewRequest(r, "POST", "/mcp", full, ping, nil)
	if w.Code != 401 {
		t.Fatalf("disabled token still accepted: %d", w.Code)
	}
}

func TestAgentMCPReviewTransportGuards(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, method := range []string{"GET", "DELETE", "PUT", "PATCH", "HEAD", "OPTIONS"} {
		w := mcpReviewRequest(r, method, "/mcp", full, "", nil)
		if w.Code != 405 || w.Header().Get("Allow") != "POST" {
			t.Errorf("SSE/session/unsupported verb %s: %d %s", method, w.Code, w.Body.String())
		}
	}
	for _, tc := range []struct {
		name, path string
		headers    map[string]string
		status     int
	}{
		{"external origin", "/mcp", map[string]string{"Origin": "https://evil.invalid"}, 403},
		{"null origin", "/mcp", map[string]string{"Origin": "null"}, 403},
		{"origin path", "/mcp", map[string]string{"Origin": "http://example.com/evil"}, 403},
		{"origin userinfo", "/mcp", map[string]string{"Origin": "http://attacker@example.com"}, 403},
		{"forwarded origin", "/mcp", map[string]string{"Origin": "https://evil.invalid", "X-Forwarded-Host": "evil.invalid", "X-Forwarded-Proto": "https"}, 403},
		{"content type", "/mcp", map[string]string{"Content-Type": "text/plain"}, 415},
		{"accept missing", "/mcp", map[string]string{"Accept": ""}, 406},
		{"accept SSE only", "/mcp", map[string]string{"Accept": "text/event-stream"}, 406},
		{"accept JSON only", "/mcp", map[string]string{"Accept": "application/json"}, 406},
		{"unsupported version", "/mcp", map[string]string{"MCP-Protocol-Version": "1900-01-01"}, 400},
		{"unknown query", "/mcp?url=http://127.0.0.1", nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := mcpReviewRequest(r, "POST", tc.path, full, ping, tc.headers)
			if w.Code != tc.status {
				t.Fatalf("got %d want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if strings.Contains(w.Body.String(), full) {
				t.Fatal("credential reflected")
			}
		})
	}
	w := mcpReviewRequest(r, "POST", "/mcp", full, ping, map[string]string{"Origin": "http://example.com"})
	if w.Code != 200 {
		t.Fatalf("same-origin rejected: %d %s", w.Code, w.Body.String())
	}
	agentKeyRates = newAgentKeyRateRegistry()
	w = mcpReviewRequest(r, "POST", "/mcp", full, `{"jsonrpc":"2.0","id":1,"method":"ping","padding":"`+strings.Repeat("x", agentMCPMaxBody+1)+`"}`, nil)
	if w.Code != 413 {
		t.Fatalf("oversized body not rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestAgentMCPReviewProtocolAndNotifications(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	init := mcpReviewRPC(t, r, full, "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"independent-review","version":"1"}}`)
	var initialized struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
	}
	if err := json.Unmarshal(init["result"], &initialized); err != nil || initialized.ProtocolVersion != "2025-06-18" || len(initialized.Capabilities["tools"]) == 0 {
		t.Fatalf("initialize: %+v %v", init, err)
	}
	mcpReviewError(t, mcpReviewRPC(t, r, full, "arbitrary/unknown", `{}`), -32601)
	for _, body := range []string{
		`null`, `[]`, `[ {"jsonrpc":"2.0","id":1,"method":"ping"} ]`,
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":{},"method":"ping"}`,
		`{"jsonrpc":"2.0","id":true,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":[],"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","unknown":1}`,
		`{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`,
	} {
		agentKeyRates = newAgentKeyRateRegistry()
		mcpReviewError(t, mcpReviewEnvelope(t, mcpReviewRequest(r, "POST", "/mcp", full, body, nil)), -32600)
	}
	for _, body := range []string{`{`, `{} {}`, `{"jsonrpc":"2.0",}`} {
		agentKeyRates = newAgentKeyRateRegistry()
		mcpReviewError(t, mcpReviewEnvelope(t, mcpReviewRequest(r, "POST", "/mcp", full, body, nil)), -32700)
	}
	for _, id := range []string{`0`, `-1`, `9007199254740993`, `"unicode-测试"`} {
		agentKeyRates = newAgentKeyRateRegistry()
		out := mcpReviewEnvelope(t, mcpReviewRequest(r, "POST", "/mcp", full, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`, nil))
		if string(out["id"]) != id {
			t.Errorf("request ID corrupted: got %s want %s", out["id"], id)
		}
	}
	for _, params := range []string{`null`, `[]`, `{"extra":true}`, `{"extra":1,"extra":2}`} {
		mcpReviewError(t, mcpReviewRPC(t, r, full, "ping", params), -32602)
	}
	for _, method := range []string{"notifications/initialized", "notifications/unknown", "ping", "tools/call"} {
		agentKeyRates = newAgentKeyRateRegistry()
		w := mcpReviewRequest(r, "POST", "/mcp", full, `{"jsonrpc":"2.0","method":`+fmt.Sprintf("%q", method)+`}`, nil)
		if w.Code != 202 || w.Body.Len() != 0 {
			t.Errorf("notification produced RPC response: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestAgentMCPReviewScopesAndArgumentValidation(t *testing.T) {
	r, full, read := mcpReviewRouter(t)
	out := mcpReviewRPC(t, r, read, "tools/list", `{}`)
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out["result"], &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, name := range []string{"ops_health", "ops_overview", "ops_upstreams_list"} {
		if !names[name] {
			t.Errorf("read tool missing: %s", name)
		}
	}
	for _, name := range []string{"ops_logs_list", "ops_trace_get", "ops_probe_prepare", "ops_probe_execute", "ops_model_test_prepare", "ops_model_test_execute", "ops_cooldown_reset_prepare", "ops_cooldown_reset_execute"} {
		if names[name] {
			t.Errorf("ungranted tool advertised: %s", name)
		}
		mcpReviewToolError(t, mcpReviewCall(t, r, read, name, `{}`))
	}
	mcpReviewError(t, mcpReviewRPC(t, r, full, "tools/list", `{"cursor":"made-up"}`), -32602)
	mcpReviewError(t, mcpReviewRPC(t, r, full, "tools/call", `{"name":"missing","arguments":{}}`), -32602)
	for _, tc := range []struct{ name, args string }{
		{"ops_health", `{"url":"http://127.0.0.1"}`},
		{"ops_health", `null`}, {"ops_health", `[]`},
		{"ops_logs_list", `{"size":101}`}, {"ops_logs_list", `{"page":0}`},
		{"ops_logs_list", `{"size":"1"}`}, {"ops_logs_list", `{"size":1.5}`},
		{"ops_logs_list", `{"size":1,"size":2}`},
		{"ops_probe_prepare", `{"upstream_id":-1,"model":"model-a"}`},
		{"ops_probe_prepare", `{"upstream_id":"1","model":"model-a"}`},
		{"ops_probe_prepare", `{"upstream_id":1,"model":"model-a","base_url":"http://evil.invalid"}`},
		{"ops_probe_execute", `{}`}, {"ops_model_test_execute", `{}`}, {"ops_cooldown_reset_execute", `{}`},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) { mcpReviewToolError(t, mcpReviewCall(t, r, full, tc.name, tc.args)) })
	}
}

func TestAgentMCPReviewMetadataDoesNotLeak(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	up := &Upstream{Name: "fixture", Type: "openai", Enabled: true, Models: "model-a", BaseURL: "https://user:review-url-secret@example.invalid/private-route", APIKey: "sk-review-upstream-secret", HeaderOverrides: `{"X-Secret":"review-header-secret"}`}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	if err := dbInsertLog(&CallLog{UpstreamID: up.ID, KeyName: "review-key-name-secret", Model: "model-a", Endpoint: "/v1/chat/completions", Status: 500, Error: "review-raw-error", TraceID: "review-trace", ClientIP: "203.0.113.42", Client: requestClientIdentity{UserAgent: "review-user-agent-secret"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args string }{
		{"ops_health", `{}`}, {"ops_overview", `{}`}, {"ops_upstreams_list", `{}`}, {"ops_logs_list", `{}`}, {"ops_trace_get", `{"trace_id":"review-trace"}`},
	} {
		result := mcpReviewCall(t, r, full, tc.name, tc.args)
		if string(result["isError"]) == "true" {
			t.Fatalf("read tool failed: %s %+v", tc.name, result)
		}
		data, _ := json.Marshal(result)
		for _, secret := range []string{"review-url-secret", "private-route", "sk-review-upstream-secret", "review-header-secret", "review-key-name-secret", "review-raw-error", "203.0.113.42", "review-user-agent-secret", full} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s leaks %s: %s", tc.name, secret, data)
			}
		}
	}
}

func mcpReviewData(t *testing.T, result map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var data map[string]json.RawMessage
	if err := json.Unmarshal(result["structuredContent"], &data); err != nil {
		t.Fatalf("missing structuredContent: %+v %v", result, err)
	}
	var content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(result["content"], &content); err != nil || len(content) != 1 || content[0].Type != "text" {
		t.Fatalf("missing compatible text result: %+v %v", result, err)
	}
	var textData any
	var structured any
	if json.Unmarshal([]byte(content[0].Text), &textData) != nil || json.Unmarshal(result["structuredContent"], &structured) != nil {
		t.Fatal("tool data is not valid JSON")
	}
	a, _ := json.Marshal(textData)
	b, _ := json.Marshal(structured)
	if string(a) != string(b) {
		t.Fatalf("text and structuredContent disagree: %s / %s", a, b)
	}
	return data
}

func mcpReviewPrepare(t *testing.T, r http.Handler, token, action, args string) string {
	t.Helper()
	result := mcpReviewCall(t, r, token, action+"_prepare", args)
	data := mcpReviewData(t, result)
	var id string
	if string(result["isError"]) == "true" || string(data["ok"]) != "true" || json.Unmarshal(data["preparation_id"], &id) != nil || len(id) < 32 {
		t.Fatalf("prepare failed: %+v", result)
	}
	var expires string
	if json.Unmarshal(data["expires_at"], &expires) != nil {
		t.Fatal("missing preparation expiry")
	}
	expiry, err := time.Parse(time.RFC3339, expires)
	if err != nil || time.Until(expiry) <= 0 || time.Until(expiry) > 5*time.Minute {
		t.Fatalf("bad expiry: %s %v", expires, err)
	}
	return id
}

func mcpReviewExecuteArgs(id, key string) string {
	raw, _ := json.Marshal(map[string]string{"preparation_id": id, "idempotency_key": key})
	return string(raw)
}

func mcpReviewResultCode(t *testing.T, result map[string]json.RawMessage, code string) {
	t.Helper()
	mcpReviewToolError(t, result)
	data := mcpReviewData(t, result)
	if string(data["ok"]) != "false" || string(data["code"]) != fmt.Sprintf("%q", code) {
		t.Fatalf("want business failure %s: %+v", code, result)
	}
}

func TestAgentMCPReviewPreparationActorConfigurationAndReplay(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	_, other, err := dbCreateAgentKey("other actor", []string{"probe:run", "upstream:recover"})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("Authorization") != "Bearer sk-review-mock" {
			t.Error("execute did not use stored credentials")
		}
		var body struct {
			MaxTokens int  `json:"max_tokens"`
			Stream    bool `json:"stream"`
		}
		if json.NewDecoder(req.Body).Decode(&body) != nil || body.MaxTokens != 64 || body.Stream {
			t.Errorf("unsafe provider arguments: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"reply-secret"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer mock.Close()
	up := &Upstream{Name: "fixture", Type: "openai", Enabled: true, Models: "model-a", BaseURL: mock.URL, APIKey: "sk-review-mock", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	params := fmt.Sprintf(`{"upstream_id":%d,"model":"model-a"}`, up.ID)
	id := mcpReviewPrepare(t, r, full, "ops_probe", params)
	if calls.Load() != 0 {
		t.Fatal("prepare issued a provider request")
	}
	args := mcpReviewExecuteArgs(id, "review-idempotency-0001")
	mcpReviewResultCode(t, mcpReviewCall(t, r, other, "ops_probe_execute", args), "preparation_invalid")
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_model_test_execute", args), "preparation_invalid")
	if calls.Load() != 0 {
		t.Fatal("cross actor/action execute performed work")
	}
	first := mcpReviewCall(t, r, full, "ops_probe_execute", args)
	data := mcpReviewData(t, first)
	if string(first["isError"]) == "true" || string(data["ok"]) != "true" || calls.Load() != 1 {
		t.Fatalf("execute failed: %+v calls=%d", first, calls.Load())
	}
	replay := mcpReviewCall(t, r, full, "ops_probe_execute", args)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(replay)
	if string(a) != string(b) || calls.Load() != 1 {
		t.Fatalf("replay duplicated or changed work: %s / %s calls=%d", a, b, calls.Load())
	}
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_probe_execute", mcpReviewExecuteArgs(id, "review-idempotency-0002")), "idempotency_conflict")
	id2 := mcpReviewPrepare(t, r, full, "ops_probe", params)
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_probe_execute", mcpReviewExecuteArgs(id2, "review-idempotency-0001")), "idempotency_conflict")
	// Even changing only a stored credential invalidates the configuration claim.
	if _, err := db.Exec(`UPDATE upstreams SET api_key=? WHERE id=?`, "sk-changed-mock", up.ID); err != nil {
		t.Fatal(err)
	}
	args2 := mcpReviewExecuteArgs(id2, "review-idempotency-0003")
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_probe_execute", args2), "configuration_changed")
	if _, err := db.Exec(`UPDATE upstreams SET api_key=? WHERE id=?`, up.APIKey, up.ID); err != nil {
		t.Fatal(err)
	}
	// A consumed failure cannot become executable after restoring configuration.
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_probe_execute", args2), "configuration_changed")
	if calls.Load() != 1 {
		t.Fatal("rejected/replayed claim issued provider requests")
	}
}

func TestAgentMCPReviewConcurrentExecutionAtMostOnce(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	}))
	defer mock.Close()
	defer close(release)
	up := &Upstream{Name: "concurrent fixture", Type: "openai", Enabled: true, Models: "model-a", BaseURL: mock.URL, APIKey: "sk-concurrent-fixture", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	id := mcpReviewPrepare(t, r, full, "ops_probe", fmt.Sprintf(`{"upstream_id":%d,"model":"model-a"}`, up.ID))
	args := mcpReviewExecuteArgs(id, "review-concurrent-0001")
	payload := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ops_probe_execute","arguments":` + args + `}}`
	agentKeyRates = newAgentKeyRateRegistry()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- mcpReviewRequest(r, "POST", "/mcp", full, payload, nil) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("execute did not reach local mock")
	}
	// Do not replace the auth registry while the first request uses it.
	second := mcpReviewEnvelope(t, mcpReviewRequest(r, "POST", "/mcp", full, payload, nil))
	var result map[string]json.RawMessage
	if err := json.Unmarshal(second["result"], &result); err != nil {
		t.Fatal(err)
	}
	mcpReviewResultCode(t, result, "execution_in_progress")
	if calls.Load() != 1 {
		t.Fatalf("parallel execute duplicated provider requests: %d", calls.Load())
	}
	// Release without closing twice, including early-failure cleanup paths.
	release <- struct{}{}
	select {
	case first := <-done:
		envelope := mcpReviewEnvelope(t, first)
		if err := json.Unmarshal(envelope["result"], &result); err != nil {
			t.Fatal(err)
		}
		if string(result["isError"]) == "true" {
			t.Fatalf("first execute failed: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("execute did not finish")
	}
	replay := mcpReviewCall(t, r, full, "ops_probe_execute", args)
	if string(replay["isError"]) == "true" || calls.Load() != 1 {
		t.Fatalf("completed replay duplicated provider requests: %+v calls=%d", replay, calls.Load())
	}
}

func TestAgentMCPReviewBusinessFailureConsumedAndRedacted(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":"raw-provider-secret sk-review-failure https://password@example.invalid"}`)
	}))
	defer mock.Close()
	up := &Upstream{Name: "failure fixture", Type: "openai", Enabled: true, Models: "model-a", BaseURL: mock.URL, APIKey: "sk-review-failure", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	params := fmt.Sprintf(`{"upstream_id":%d,"model":"model-a","message":"private-custom-prompt"}`, up.ID)
	prepared := mcpReviewCall(t, r, full, "ops_model_test_prepare", params)
	data := mcpReviewData(t, prepared)
	var id string
	if string(prepared["isError"]) == "true" || json.Unmarshal(data["preparation_id"], &id) != nil {
		t.Fatalf("prepare failed: %+v", prepared)
	}
	if calls.Load() != 0 {
		t.Fatal("model-test prepare issued a request")
	}
	bytes, _ := json.Marshal(prepared)
	if strings.Contains(string(bytes), "private-custom-prompt") {
		t.Fatal("prepare echoed private prompt")
	}
	args := mcpReviewExecuteArgs(id, "review-failure-0001")
	for i := 0; i < 2; i++ {
		failed := mcpReviewCall(t, r, full, "ops_model_test_execute", args)
		mcpReviewResultCode(t, failed, "probe_failed")
		raw, _ := json.Marshal(failed)
		for _, secret := range []string{"raw-provider-secret", "sk-review-failure", "password@example.invalid", "private-custom-prompt"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("provider failure leaked %s: %s", secret, raw)
			}
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("failed replay repeated billing action: %d", calls.Load())
	}
}

func TestAgentMCPReviewCooldownPrepareAndReplayNoSideEffect(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	up := &Upstream{Name: "cooldown fixture", Type: "openai", Enabled: true, Models: "model-a", APIKey: "sk-cooldown-fixture"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	setCooldown := func() { upHealth.Lock(); upHealth.until[up.ID] = time.Now().Add(time.Hour); upHealth.Unlock() }
	setCooldown()
	id := mcpReviewPrepare(t, r, full, "ops_cooldown_reset", fmt.Sprintf(`{"upstream_id":%d}`, up.ID))
	if healthAvailable(up.ID) {
		t.Fatal("preparation cleared cooldown")
	}
	args := mcpReviewExecuteArgs(id, "review-cooldown-0001")
	result := mcpReviewCall(t, r, full, "ops_cooldown_reset_execute", args)
	if string(result["isError"]) == "true" || !healthAvailable(up.ID) {
		t.Fatalf("cooldown execute failed: %+v", result)
	}
	setCooldown()
	result = mcpReviewCall(t, r, full, "ops_cooldown_reset_execute", args)
	if string(result["isError"]) == "true" || healthAvailable(up.ID) {
		t.Fatalf("replay cleared a new cooldown: %+v", result)
	}
}

func TestAgentMCPReviewExpiredPreparation(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	up := &Upstream{Name: "expired fixture", Type: "openai", Enabled: true, Models: "model-a", APIKey: "sk-expired-fixture"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	upHealth.Lock()
	upHealth.until[up.ID] = time.Now().Add(time.Hour)
	upHealth.Unlock()
	id := mcpReviewPrepare(t, r, full, "ops_cooldown_reset", fmt.Sprintf(`{"upstream_id":%d}`, up.ID))
	// The sole white-box setup is advancing the process-local record's clock;
	// waiting five real minutes adds no coverage. Rejection is tested over HTTP.
	agentMCPPreparations.Lock()
	agentMCPPreparations.entries[id].Expires = time.Now().Add(-time.Second)
	agentMCPPreparations.Unlock()
	args := mcpReviewExecuteArgs(id, "review-expired-0001")
	mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_cooldown_reset_execute", args), "preparation_expired")
	if healthAvailable(up.ID) {
		t.Fatal("expired preparation cleared cooldown")
	}
}

func TestAgentMCPReviewWiredRoutesAndInferenceIsolation(t *testing.T) {
	_, admin := agentKeyTestRouter(t)
	r := newRouter()
	_, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"wired MCP review"}`)
	out := mcpReviewRPC(t, r, token, "ping", `{}`)
	if len(out["error"]) != 0 {
		t.Fatalf("newRouter did not wire /mcp: %+v", out)
	}
	if w := mcpReviewRequest(r, "GET", "/mcp", token, "", nil); w.Code != 405 {
		t.Fatalf("wired GET/SSE status %d", w.Code)
	}
	if w := deploymentRequest(r, "GET", "/v1/models", token, ""); w.Code != 401 {
		t.Fatal("management key accepted by inference")
	}
	if w := deploymentRequest(r, "GET", currentAdminPath()+"/api/agent-prompt", token, ""); w.Code != 401 {
		t.Fatal("management key accepted by admin UI API")
	}
	if w := deploymentRequest(r, "GET", currentAdminPath()+"/api/agent-prompt", admin, ""); w.Code != 200 {
		t.Fatalf("admin prompt regression: %d %s", w.Code, w.Body.String())
	}
	if err := dbInsertKey(&ApiKey{Name: "wired inference", Key: "sk-review-wired", Enabled: true, QPS: 100, Concurrency: 10}); err != nil {
		t.Fatal(err)
	}
	if w := deploymentRequest(r, "GET", "/v1/models", "sk-review-wired", ""); w.Code != 200 {
		t.Fatalf("ordinary inference changed: %d %s", w.Code, w.Body.String())
	}
	if w := agentOpsRequest(t, r, "GET", agentOpsBasePath+"/health", token, ""); w.Code != 200 {
		t.Fatalf("legacy REST health regression: %d %s", w.Code, w.Body.String())
	}
}

func TestAgentMCPReviewUTF8ByteBounds(t *testing.T) {
	r, full, _ := mcpReviewRouter(t)
	for _, message := range []string{strings.Repeat("界", 683), strings.Repeat("x", 2049)} {
		args, _ := json.Marshal(map[string]any{"upstream_id": 1, "model": "model-a", "message": message})
		mcpReviewResultCode(t, mcpReviewCall(t, r, full, "ops_model_test_prepare", string(args)), "invalid_arguments")
	}
}
