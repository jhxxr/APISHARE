package main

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

func agentMCPTestRouter(t *testing.T) (*gin.Engine, string, string) {
	t.Helper()
	r, full, read := agentOpsTestRouter(t)
	registerAgentMCPRoutes(r)
	agentMCPPreparations.Lock()
	agentMCPPreparations.entries = map[string]*agentMCPPreparation{}
	agentMCPPreparations.keys = map[string]string{}
	agentMCPPreparations.Unlock()
	return r, full, read
}
func agentMCPTestCall(t *testing.T, r http.Handler, token, name, args string) agentMCPResult {
	t.Helper()
	agentKeyRates = newAgentKeyRateRegistry()
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":`+fmt.Sprintf("%q", name)+`,"arguments":`+args+`}}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out struct {
		Result agentMCPResult `json:"result"`
		Error  any            `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Error != nil {
		t.Fatalf("%s: HTTP%d %s (%v)", name, w.Code, w.Body.String(), err)
	}
	return out.Result
}
func agentMCPTestPrep(t *testing.T, r http.Handler, token, action string, id int64) string {
	t.Helper()
	args := fmt.Sprintf(`{"upstream_id":%d`, id)
	if action != "cooldown_reset" {
		args += `,"model":"model-a"`
	}
	args += "}"
	result := agentMCPTestCall(t, r, token, "ops_"+action+"_prepare", args)
	if result.IsError {
		t.Fatalf("prepare failed: %+v", result)
	}
	prep, ok := result.StructuredContent["preparation_id"].(string)
	if !ok {
		t.Fatalf("missing preparation: %+v", result)
	}
	return prep
}
func agentMCPTestExecute(t *testing.T, r http.Handler, token, action, prep, key string) agentMCPResult {
	t.Helper()
	return agentMCPTestCall(t, r, token, "ops_"+action+"_execute", fmt.Sprintf(`{"preparation_id":%q,"idempotency_key":%q}`, prep, key))
}
func agentMCPTestCode(t *testing.T, result agentMCPResult, code string) {
	t.Helper()
	if !result.IsError || result.StructuredContent["code"] != code || result.StructuredContent["remediation_hint"] == "" || len(result.Content) != 1 {
		t.Fatalf("want %s, got %+v", code, result)
	}
}

func TestAgentMCPPreparationBindingAndReset(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	_, other, err := dbCreateAgentKey("other", []string{"ops:read", "probe:run", "upstream:recover"})
	if err != nil {
		t.Fatal(err)
	}
	up := &Upstream{Name: "not echoed", Type: "openai", Enabled: true, Models: "model-a", APIKey: "private-credential"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	upHealth.Lock()
	upHealth.until[up.ID] = time.Now().Add(time.Hour)
	upHealth.Unlock()
	prep := agentMCPTestPrep(t, r, full, "cooldown_reset", up.ID)
	if healthAvailable(up.ID) {
		t.Fatal("prepare reset the cooldown")
	}
	key := "reset-key-00000001"
	agentMCPTestCode(t, agentMCPTestExecute(t, r, other, "cooldown_reset", prep, key), "preparation_invalid")
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", prep, key), "preparation_invalid")
	result := agentMCPTestExecute(t, r, full, "cooldown_reset", prep, key)
	if result.IsError || !healthAvailable(up.ID) {
		t.Fatalf("execute did not reset: %+v", result)
	}
	// A replay must not reset newly introduced cooldown state.
	upHealth.Lock()
	upHealth.until[up.ID] = time.Now().Add(time.Hour)
	upHealth.Unlock()
	replay := agentMCPTestExecute(t, r, full, "cooldown_reset", prep, key)
	if replay.IsError || healthAvailable(up.ID) {
		t.Fatal("replay caused another reset")
	}
	if agentOpsResetQuota.count != 1 {
		t.Fatal("replay consumed quota")
	}
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "cooldown_reset", prep, "reset-key-00000002"), "idempotency_conflict")
	second := agentMCPTestPrep(t, r, full, "cooldown_reset", up.ID)
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "cooldown_reset", second, key), "idempotency_conflict")
	// Execute accepts no parameter overrides or forged hash/actor/authorization.
	bad := agentMCPTestCall(t, r, full, "ops_cooldown_reset_execute", fmt.Sprintf(`{"preparation_id":%q,"idempotency_key":"some-valid-key-123","upstream_id":%d}`, second, up.ID))
	agentMCPTestCode(t, bad, "invalid_arguments")
}

func TestAgentMCPConfigurationExpiryAndScopeRevalidation(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	up := &Upstream{Name: "fixture", Type: "openai", Enabled: true, Models: "model-a", APIKey: "secret"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := agentMCPTestPrep(t, r, full, "probe", up.ID)
	if _, err := db.Exec(`UPDATE upstreams SET api_key='changed-secret' WHERE id=?`, up.ID); err != nil {
		t.Fatal(err)
	}
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", prep, "config-key-000001"), "configuration_changed")
	// The failed attempt is consumed, even when config is restored.
	if _, err := db.Exec(`UPDATE upstreams SET api_key='secret' WHERE id=?`, up.ID); err != nil {
		t.Fatal(err)
	}
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", prep, "config-key-000001"), "configuration_changed")
	expiry := agentMCPTestPrep(t, r, full, "probe", up.ID)
	agentMCPPreparations.Lock()
	agentMCPPreparations.entries[expiry].Expires = time.Now().Add(-time.Second)
	agentMCPPreparations.Unlock()
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", expiry, "expired-key-0001"), "preparation_expired")
	scoped := agentMCPTestPrep(t, r, full, "probe", up.ID)
	if _, err := db.Exec(`UPDATE agent_management_keys SET scopes='["ops:read"]' WHERE token_hash=?`, agentKeyDigest(full)); err != nil {
		t.Fatal(err)
	}
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", scoped, "scoped-key-00001"), "insufficient_scope")
}

func TestAgentMCPProbeFailureConsumedAndSharedQuota(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"secret-provider-reply"}`)
	}))
	defer server.Close()
	up := &Upstream{Name: "mock", Type: "openai", Enabled: true, Models: "model-a", BaseURL: server.URL, APIKey: "secret-provider-key", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := agentMCPTestPrep(t, r, full, "probe", up.ID)
	if calls.Load() != 0 {
		t.Fatal("prepare made a provider request")
	}
	failed := agentMCPTestExecute(t, r, full, "probe", prep, "failure-key-00001")
	agentMCPTestCode(t, failed, "probe_failed")
	if failed.StructuredContent["status"] != float64(401) {
		t.Fatal("missing controlled status")
	}
	replay := agentMCPTestExecute(t, r, full, "probe", prep, "failure-key-00001")
	agentMCPTestCode(t, replay, "probe_failed")
	raw, _ := json.Marshal(replay)
	if calls.Load() != 1 || strings.Contains(string(raw), "secret-provider") {
		t.Fatalf("duplicate or leaking failed probe: calls=%d %+v", calls.Load(), replay)
	}
	actor := int64(0)
	if err := db.QueryRow(`SELECT id FROM agent_management_keys WHERE token_hash=?`, agentKeyDigest(full)).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	// MCP uses the very same quota registry as compatibility REST, not a second
	// quota which could be bypassed by switching transports.
	for i := 0; i < 5; i++ {
		if !agentOpsProbeQuota.allow(actor, time.Now(), 12, 6) {
			t.Fatal("unexpected quota")
		}
	}
	limited := agentMCPTestPrep(t, r, full, "probe", up.ID)
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "probe", limited, "limited-key-00001"), "probe_rate_limited")
	if calls.Load() != 1 {
		t.Fatal("rate-limited execution contacted provider")
	}
}

func TestAgentMCPConcurrentRetryAndSuccessRedaction(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"secret-reply"},"finish_reason":"secret-finish"}],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
	}))
	defer server.Close()
	up := &Upstream{Name: "mock", Type: "openai", Enabled: true, Models: "model-a", BaseURL: server.URL, APIKey: "secret-key", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := agentMCPTestPrep(t, r, full, "model_test", up.ID)
	// Initialize throttle before concurrent requests; never replace the global
	// registry while a handler uses it.
	agentKeyRates = newAgentKeyRateRegistry()
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ops_model_test_execute","arguments":{"preparation_id":%q,"idempotency_key":"concurrent-key-01"}}}`, prep)))
		req.Header.Set("Authorization", "Bearer "+full)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- send() }()
	<-started
	duplicate := send()
	if !strings.Contains(duplicate.Body.String(), "execution_in_progress") {
		t.Errorf("concurrent duplicate: %s", duplicate.Body.String())
	}
	close(release)
	first := <-done
	if first.Code != 200 || !strings.Contains(first.Body.String(), `"isError":false`) || calls.Load() != 1 {
		t.Fatalf("first execution: %d %s", first.Code, first.Body.String())
	}
	for _, secret := range []string{"secret-key", "secret-reply", "secret-finish", "reply", "finish_reason"} {
		if strings.Contains(first.Body.String(), secret) {
			t.Errorf("response leaked %s", secret)
		}
	}
	replay := agentMCPTestExecute(t, r, full, "model_test", prep, "concurrent-key-01")
	if replay.IsError || calls.Load() != 1 {
		t.Fatalf("successful replay called provider: %+v", replay)
	}
}

func TestAgentMCPStoreCapacityCleanupAndRestart(t *testing.T) {
	now := time.Now()
	s := agentMCPPreparationStore{entries: map[string]*agentMCPPreparation{}, keys: map[string]string{}}
	s.entries["expired"] = &agentMCPPreparation{State: "prepared", Expires: now.Add(-time.Second)}
	s.entries["done"] = &agentMCPPreparation{State: "done", RetainUntil: now.Add(-time.Second), ActorDigest: "actor", Key: "key"}
	s.keys["actor:key"] = "done"
	s.entries["running"] = &agentMCPPreparation{State: "running", RetainUntil: now.Add(-time.Hour)}
	s.cleanup(now)
	if len(s.entries) != 1 || s.entries["running"] == nil || len(s.keys) != 0 {
		t.Fatal("unsafe cleanup")
	}
	r, full, _ := agentMCPTestRouter(t)
	up := &Upstream{Name: "fixture", Type: "openai", Enabled: true, Models: "model-a"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	first := ""
	for i := 0; i < agentMCPActorPreparationCapacity; i++ {
		id := agentMCPTestPrep(t, r, full, "cooldown_reset", up.ID)
		if i == 0 {
			first = id
		}
	}
	result := agentMCPTestCall(t, r, full, "ops_cooldown_reset_prepare", fmt.Sprintf(`{"upstream_id":%d}`, up.ID))
	agentMCPTestCode(t, result, "preparation_capacity")
	agentMCPPreparations.Lock()
	agentMCPPreparations.entries = map[string]*agentMCPPreparation{}
	agentMCPPreparations.keys = map[string]string{}
	agentMCPPreparations.Unlock()
	agentMCPTestCode(t, agentMCPTestExecute(t, r, full, "cooldown_reset", first, "restart-key-00001"), "preparation_invalid")
}

func TestAgentMCPReadPreservesInt64Identifiers(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	const id int64 = 9007199254740993
	if _, err := db.Exec(`INSERT INTO upstreams(id,name,type,base_url,api_key,models,enabled) VALUES(?,'large-id','openai','https://example.invalid','secret','model-a',1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO call_logs(id,upstream_id,model,endpoint,status,trace_id,created_at) VALUES(?,?,'model-a','/v1/chat/completions',200,'large-trace',?)`, id, id, nowStr()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args string }{{"ops_upstreams_list", `{}`}, {"ops_logs_list", `{}`}, {"ops_trace_get", `{"trace_id":"large-trace"}`}} {
		result := agentMCPTestCall(t, r, full, tc.name, tc.args)
		if result.IsError || !strings.Contains(result.Content[0].Text, `"id":9007199254740993`) {
			t.Fatalf("precision lost in %s: %+v", tc.name, result)
		}
		if strings.Contains(result.Content[0].Text, `9007199254740992`) {
			t.Fatalf("rounded ID in %s", tc.name)
		}
	}
}

func TestAgentMCPStandardRequestMetadata(t *testing.T) {
	r, full, _ := agentMCPTestRouter(t)
	for _, tc := range []struct{ method, params string }{{"ping", `{"_meta":{"progressToken":"p","vendor/nested":{"a":1}}}`}, {"initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"},"_meta":{"progressToken":1}}`}} {
		agentKeyRates = newAgentKeyRateRegistry()
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, tc.method, tc.params)))
		req.Header.Set("Authorization", "Bearer "+full)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 200 || strings.Contains(w.Body.String(), `"error"`) {
			t.Fatalf("standard metadata denied: %s", w.Body.String())
		}
	}
	for _, tool := range agentMCPTools {
		if strings.HasSuffix(tool.Name, "_prepare") && (tool.Annotations["readOnlyHint"] != false || tool.Annotations["idempotentHint"] != false) {
			t.Fatalf("misleading preparation annotations: %+v", tool)
		}
	}
}

func TestAgentMCPSchemaValidationMatrix(t *testing.T) {
	tool, _ := agentMCPFindTool("ops_model_test_prepare")
	for _, raw := range []string{`null`, `[]`, `{"upstream_id":1,"model":"ok","stream":true}`, `{"upstream_id":1,"model":"ok","max_tokens":0}`, `{"upstream_id":1,"model":"ok","max_tokens":1e2}`, `{"upstream_id":1,"model":"ok","message":null}`, `{"upstream_id":true,"model":"ok"}`, `{"upstream_id":9223372036854775808,"model":"ok"}`, `{"upstream_id":1,"model":"bad model"}`, `{"upstream_id":1,"model":"ok","message":"` + strings.Repeat("x", 2049) + `"}`} {
		if _, ok := agentMCPValidate(tool, []byte(raw)); ok {
			t.Errorf("accepted invalid arguments: %s", raw)
		}
	}
	a, ok := agentMCPValidate(tool, []byte(`{"upstream_id":1,"model":"model-a"}`))
	if !ok || agentMCPNumber(a, "max_tokens") != 64 || a["message"] != "Reply with OK." {
		t.Fatal("normalization failed")
	}
	b, ok := agentMCPValidate(tool, []byte(`{"model":"model-a","upstream_id":1,"max_tokens":64,"message":"Reply with OK."}`))
	if !ok || agentMCPHash(a) != agentMCPHash(b) {
		t.Fatal("canonical hash depends on property order/default omission")
	}
	for _, tool := range agentMCPTools {
		if tool.InputSchema.AdditionalProperties || tool.InputSchema.Type != "object" {
			t.Fatalf("open schema: %+v", tool)
		}
	}
}
