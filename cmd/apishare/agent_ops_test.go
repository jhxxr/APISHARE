package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func agentOpsTestRouter(t *testing.T) (*gin.Engine, string, string) {
	t.Helper()
	modelsTestDB(t)
	if err := migrateAgentKeySchema(); err != nil {
		t.Fatal(err)
	}
	oldRates := agentKeyRates
	agentKeyRates = newAgentKeyRateRegistry()
	t.Cleanup(func() { agentKeyRates = oldRates })
	agentOpsProbeQuota = agentOpsQuota{}
	agentOpsResetQuota = agentOpsQuota{}
	_, full, err := dbCreateAgentKey("agent-ops-full", []string{"ops:read", "logs:read", "probe:run", "upstream:recover"})
	if err != nil {
		t.Fatal(err)
	}
	_, readOnly, err := dbCreateAgentKey("agent-ops-read", []string{"ops:read"})
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	registerAgentOpsRoutes(r)
	return r, full, readOnly
}

func agentOpsRequest(t *testing.T, r http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAgentOpsAuthenticationScopesAndPrompt(t *testing.T) {
	r, full, readOnly := agentOpsTestRouter(t)
	for _, token := range []string{"", "wrong-token"} {
		for _, path := range []string{"/prompt", "/health", "/overview", "/upstreams", "/logs", "/traces/trace-1"} {
			if w := agentOpsRequest(t, r, "GET", agentOpsBasePath+path, token, ""); w.Code != 401 {
				t.Fatalf("unauthenticated %s = %d %s", path, w.Code, w.Body.String())
			}
		}
	}
	for _, tc := range []struct{ method, path string }{{"GET", "/logs"}, {"GET", "/traces/trace-1"}, {"POST", "/upstreams/1/probe"}, {"POST", "/upstreams/1/model-test"}, {"POST", "/upstreams/1/cooldown:reset"}} {
		if w := agentOpsRequest(t, r, tc.method, agentOpsBasePath+tc.path, readOnly, `{}`); w.Code != 403 {
			t.Fatalf("scope %s = %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	w := agentOpsRequest(t, r, "GET", agentOpsBasePath+"/prompt", full, "")
	var data struct {
		Version string   `json:"version"`
		APIBase string   `json:"api_base_path"`
		Scopes  []string `json:"scopes"`
		Prompt  string   `json:"prompt"`
	}
	expectedScopes := []string{"ops:read", "logs:read", "probe:run", "upstream:recover"} // This token predates administrator scopes.
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || w.Code != 200 || data.Version != "v1" || data.APIBase != agentOpsBasePath || len(data.Scopes) != len(expectedScopes) {
		t.Fatalf("prompt = %d %s (%v)", w.Code, w.Body.String(), err)
	}
	for i, scope := range expectedScopes {
		if data.Scopes[i] != scope {
			t.Fatalf("prompt scope[%d] = %q, want %q", i, data.Scopes[i], scope)
		}
	}
	if data.Prompt != agentOpsPromptText() || strings.Contains(w.Body.String(), full) || !strings.Contains(data.Prompt, "APISHARE_MANAGEMENT_TOKEN") || !strings.Contains(data.Prompt, "不可信数据") {
		t.Fatal("unsafe/incomplete prompt")
	}
	if !strings.Contains(data.Prompt, "<admin_path>/api/agent-prompt") || !strings.Contains(data.Prompt, "默认 /admin/api/agent-prompt") || strings.Contains(data.Prompt, "（通常 /api/agent-prompt）") {
		t.Fatal("prompt should explain the dynamic admin path for the administrator endpoint")
	}
	for _, route := range r.Routes() {
		path := strings.TrimPrefix(route.Path, agentOpsBasePath)
		if !strings.Contains(data.Prompt, route.Method+" "+path) {
			t.Errorf("prompt missing registered endpoint %s %s", route.Method, path)
		}
	}
	w = agentOpsRequest(t, r, "GET", agentOpsBasePath+"/prompt?format=text", readOnly, "")
	if w.Code != 200 || w.Body.String() != data.Prompt || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("text prompt = %d", w.Code)
	}
	w = agentOpsRequest(t, r, "GET", agentOpsBasePath+"/prompt", readOnly, "")
	if !strings.Contains(w.Body.String(), `"scopes":["ops:read"]`) {
		t.Fatal("token prompt must report actual scopes")
	}
	admin := gin.New()
	group := admin.Group("/renamed/api", func(c *gin.Context) {
		if c.GetHeader("X-Test-Admin") != "yes" {
			c.AbortWithStatus(401)
		}
	})
	registerAgentPromptAdminRoutes(group)
	if got := agentOpsRequest(t, admin, "GET", "/renamed/api/agent-prompt", full, ""); got.Code != 401 {
		t.Fatal("agent token must not grant administrator access")
	}
	req := httptest.NewRequest("GET", "/renamed/api/agent-prompt", nil)
	req.Header.Set("X-Test-Admin", "yes")
	aw := httptest.NewRecorder()
	admin.ServeHTTP(aw, req)
	if aw.Code != 200 || !strings.Contains(aw.Body.String(), `"version":"v1"`) {
		t.Fatalf("admin prompt = %d %s", aw.Code, aw.Body.String())
	}
}

func TestAgentOpsSafeMetadataAndValidation(t *testing.T) {
	r, full, _ := agentOpsTestRouter(t)
	up := &Upstream{Name: "safe upstream", Type: "openai", Enabled: true, Models: "model-a,model-b", BaseURL: "https://user:proxy-secret@example.invalid/secret-url", APIKey: "sk-upstream-secret", HeaderOverrides: `{"X-Secret":"header-secret"}`, Weight: 3, Priority: 2}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	if err := dbInsertLog(&CallLog{UpstreamID: up.ID, KeyName: "secret-key-name", Model: "model-a", Endpoint: "/v1/chat/completions", Status: 500, Error: "raw-error-secret sk-upstream-secret", TraceID: "trace-1", ClientIP: "203.0.113.9", Client: requestClientIdentity{UserAgent: "raw-ua-secret"}}); err != nil {
		t.Fatal(err)
	}
	if err := dbInsertLog(&CallLog{UpstreamID: up.ID, Model: "bad model with user prompt", Endpoint: "/arbitrary?token=secret-path", Status: 200, TraceID: "trace-1"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/health", "/upstreams", "/overview", "/logs", "/traces/trace-1"} {
		w := agentOpsRequest(t, r, "GET", agentOpsBasePath+path, full, "")
		if w.Code != 200 {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
		for _, secret := range []string{"proxy-secret", "secret-url", "sk-upstream-secret", "header-secret", "secret-key-name", "raw-error-secret", "203.0.113.9", "raw-ua-secret", "bad model with user prompt", "secret-path", `"api_key"`, `"api_keys"`, `"header_overrides"`, `"client_ip"`, `"rankings"`} {
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s leaked %q: %s", path, secret, w.Body.String())
			}
		}
		if path == "/health" && !strings.Contains(w.Body.String(), `"upstreams":"not_checked"`) {
			t.Fatal("health overstates evidence")
		}
		if path == "/logs" && !strings.Contains(w.Body.String(), `"error_summary":"request_failed"`) {
			t.Fatal("missing controlled error")
		}
	}
	// Reset authentication's rate registry so validation tests aren't testing
	// the separate authentication throttle by accident.
	for _, path := range []string{"/logs?page=0", "/logs?size=101", "/logs?page=1001", "/logs?page=1&page=2", "/logs?sql=SELECT", "/logs?q=secret", "/logs?start=bad", "/logs?start=2020-01-01T00:00:00Z", "/logs?status=500", "/logs?upstream_id=-1", "/logs?model=bad%20name", "/logs?start=", "/logs?size=1;evil=2", "/prompt?format=json", "/health?check_url=http://localhost"} {
		agentKeyRates = newAgentKeyRateRegistry()
		w := agentOpsRequest(t, r, "GET", agentOpsBasePath+path, full, "")
		if w.Code != 400 {
			t.Errorf("validation %s = %d %s", path, w.Code, w.Body.String())
		}
	}
	agentKeyRates = newAgentKeyRateRegistry()
	w := agentOpsRequest(t, r, "GET", agentOpsBasePath+"/logs?page=2&size=100", full, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"items":[]`) || !strings.Contains(w.Body.String(), `"page":2`) {
		t.Fatalf("empty page = %d %s", w.Code, w.Body.String())
	}
}

func TestAgentOpsProbeStoredConfigurationRedactionAndLimits(t *testing.T) {
	r, full, _ := agentOpsTestRouter(t)
	var calls atomic.Int32
	var providerFails atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("Authorization") != "Bearer sk-provider-secret" {
			t.Error("wrong stored credential")
		}
		var input struct {
			MaxTokens int  `json:"max_tokens"`
			Stream    bool `json:"stream"`
		}
		body, _ := io.ReadAll(req.Body)
		if err := json.Unmarshal(body, &input); err != nil || input.MaxTokens != 64 || input.Stream {
			t.Errorf("unsafe request %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		if providerFails.Load() {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":"sk-provider-secret raw-provider-body https://user:password@proxy.invalid"}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"sk-provider-secret raw-provider-body"},"finish_reason":"sk-provider-secret"}],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
	}))
	defer server.Close()
	up := &Upstream{Name: "test", Type: "openai", Enabled: true, Models: "model-a", BaseURL: server.URL, APIKey: "sk-provider-secret", OpenAIProtocol: "chat"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("%s/upstreams/%d", agentOpsBasePath, up.ID)
	for _, suffix := range []string{"/probe", "/model-test"} {
		w := agentOpsRequest(t, r, "POST", base+suffix, full, `{"model":"model-a"}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
			t.Fatalf("probe = %d %s", w.Code, w.Body.String())
		}
		for _, secret := range []string{"sk-provider-secret", "raw-provider-body", "reply", "finish_reason", "thinking"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatalf("probe leaked %q: %s", secret, w.Body.String())
			}
		}
	}
	if calls.Load() != 2 {
		t.Fatal("probe didn't call only stored server")
	}
	for _, body := range []string{`{"model":"model-a","base_url":"http://evil"}`, `{"model":"model-a","max_tokens":1025}`, `{"model":"model-a","max_tokens":-1}`, `{"model":"other"}`, `{"model":"model-a","stream":true}`, `{"upstream_id":1,"model":"model-a"}`, `{} {}`, `null`, `{"model":"model-a","message":"` + strings.Repeat("x", 2049) + `"}`} {
		w := agentOpsRequest(t, r, "POST", base+"/model-test", full, body)
		if w.Code != 400 {
			t.Errorf("invalid test body = %d %s", w.Code, w.Body.String())
		}
	}
	if calls.Load() != 2 {
		t.Fatal("invalid requests made outbound calls")
	}
	providerFails.Store(true)
	agentKeyRates = newAgentKeyRateRegistry()
	failed := agentOpsRequest(t, r, "POST", base+"/probe", full, `{"model":"model-a"}`)
	if failed.Code != 200 || !strings.Contains(failed.Body.String(), `"ok":false`) || !strings.Contains(failed.Body.String(), `"status":401`) || !strings.Contains(failed.Body.String(), `"error_summary":"probe_failed"`) || strings.Contains(failed.Body.String(), "sk-provider-secret") || strings.Contains(failed.Body.String(), "password") || strings.Contains(failed.Body.String(), "raw-provider-body") {
		t.Fatalf("unsafe failure metadata: %d %s", failed.Code, failed.Body.String())
	}
	providerFails.Store(false)
	for i := 0; i < 3; i++ {
		agentKeyRates = newAgentKeyRateRegistry()
		w := agentOpsRequest(t, r, "POST", base+"/probe", full, `{"model":"model-a"}`)
		if w.Code != 200 {
			t.Fatalf("quota before limit %d %s", w.Code, w.Body.String())
		}
	}
	agentKeyRates = newAgentKeyRateRegistry()
	w := agentOpsRequest(t, r, "POST", base+"/probe", full, `{"model":"model-a"}`)
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" || calls.Load() != 6 {
		t.Fatalf("rate limit = %d %s calls=%d", w.Code, w.Body.String(), calls.Load())
	}
	// Global concurrency check rejects without queuing or issuing requests.
	agentOpsProbeQuota = agentOpsQuota{}
	agentOpsProbeSlots <- struct{}{}
	agentOpsProbeSlots <- struct{}{}
	w = agentOpsRequest(t, r, "POST", base+"/probe", full, `{"model":"model-a"}`)
	<-agentOpsProbeSlots
	<-agentOpsProbeSlots
	if w.Code != 429 || !strings.Contains(w.Body.String(), "probe_busy") {
		t.Fatalf("concurrency = %d %s", w.Code, w.Body.String())
	}
}

func TestAgentOpsCooldownResetLiteralAndAudit(t *testing.T) {
	r, full, _ := agentOpsTestRouter(t)
	up := &Upstream{Name: "secret name", Type: "openai", APIKey: "sk-secret", Enabled: true, Models: "model-a"}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	upHealth.Lock()
	upHealth.until[up.ID] = time.Now().Add(time.Hour)
	upHealth.Unlock()
	var audit bytes.Buffer
	old := log.Writer()
	log.SetOutput(&audit)
	t.Cleanup(func() { log.SetOutput(old) })
	base := fmt.Sprintf("%s/upstreams/%d", agentOpsBasePath, up.ID)
	w := agentOpsRequest(t, r, "POST", base+"/cooldown:evil", full, `{}`)
	if w.Code != 404 || healthAvailable(up.ID) {
		t.Fatalf("literal reset bypass %d", w.Code)
	}
	w = agentOpsRequest(t, r, "POST", base+"/cooldown:reset", full, `{"api_key":"evil"}`)
	if w.Code != 400 || healthAvailable(up.ID) {
		t.Fatalf("invalid body reset %d", w.Code)
	}
	w = agentOpsRequest(t, r, "POST", base+"/cooldown:reset", full, `null`)
	if w.Code != 400 || healthAvailable(up.ID) {
		t.Fatalf("null body reset %d", w.Code)
	}
	w = agentOpsRequest(t, r, "POST", base+"/cooldown:reset", full, "")
	if w.Code != 200 || !healthAvailable(up.ID) {
		t.Fatalf("reset = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(audit.String(), "actor_id=") || !strings.Contains(audit.String(), "result=success") || strings.Contains(audit.String(), "sk-secret") || strings.Contains(audit.String(), "secret name") {
		t.Fatalf("unsafe/missing audit %s", audit.String())
	}
}

func TestAgentOpsQuotaGlobalAndWindow(t *testing.T) {
	var q agentOpsQuota
	now := time.Now()
	if !q.allow(1, now, 2, 1) || q.allow(1, now, 2, 1) || !q.allow(2, now, 2, 1) || q.allow(3, now, 2, 1) || !q.allow(3, now.Add(time.Minute), 2, 1) {
		t.Fatal("quota boundary mismatch")
	}
}
