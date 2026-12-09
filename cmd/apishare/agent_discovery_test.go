package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAgentDiscoveryPublicStaticAndSafe(t *testing.T) {
	r := gin.New()
	registerAgentDiscoveryRoutes(r)
	for _, path := range []string{"/llms.txt", "/llms-full.txt", "/agents.json"} {
		var baseline string
		for _, host := range []string{"gateway.example", "evil.example:443"} {
			req := httptest.NewRequest("GET", path, nil)
			req.Host = host
			req.Header.Set("X-Forwarded-Host", "injected-secret.example")
			req.Header.Set("Authorization", "Bearer apim-test-secret-never-echo")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("%s = %d", path, w.Code)
			}
			body := w.Body.String()
			if baseline != "" && baseline != body {
				t.Fatalf("%s varies with Host", path)
			}
			baseline = body
			for _, secret := range []string{host, "injected-secret.example", "apim-test-secret-never-echo", `"scopes"`, `"upstreams"`, `"token"`, `"base_url"`} {
				if strings.Contains(body, secret) {
					t.Errorf("%s leaked %q", path, secret)
				}
			}
			if w.Header().Get("Cache-Control") != "public, max-age=3600" || w.Header().Get("Content-Signal") != "search=yes, ai-input=yes, ai-train=no" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("%s headers = %v", path, w.Header())
			}
			if !strings.Contains(body, "/mcp") || !strings.Contains(body, "anonymous tool access") {
				t.Errorf("%s must explain endpoint and public discovery boundary", path)
			}
			if path == "/agents.json" {
				var data map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
					t.Fatal(err)
				}
				if data["endpoint"] != "/mcp" || data["protocol"] != "mcp" || data["transport"] != "streamable-http" || !strings.Contains(data["description"].(string), "not an A2A Agent Card") {
					t.Fatalf("incorrect discovery metadata: %v", data)
				}
				for _, field := range []string{"skills", "capabilities", "securitySchemes", "url"} {
					if _, ok := data[field]; ok {
						t.Errorf("must not masquerade as A2A: %s", field)
					}
				}
			} else if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain; charset=utf-8") {
				t.Fatal("invalid text media type")
			}
		}
	}
}

func TestAgentPromptAdminScopesDoNotUpgradeTokenScopes(t *testing.T) {
	r := gin.New()
	registerAgentPromptAdminRoutes(r.Group("/admin/api"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/admin/api/agent-prompt", nil))
	var payload struct {
		Scopes []string `json:"scopes"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &payload) != nil {
		t.Fatalf("admin prompt = %d %s", w.Code, w.Body.String())
	}
	if strings.Join(payload.Scopes, ",") != strings.Join(agentKeyScopeOrder, ",") {
		t.Fatalf("admin grantable scopes = %v, want %v", payload.Scopes, agentKeyScopeOrder)
	}
	for _, scope := range []string{"upstreams:read", "upstreams:write", "keys:read", "keys:write"} {
		if !strings.Contains(strings.Join(payload.Scopes, ","), scope) {
			t.Errorf("missing new management scope %s", scope)
		}
	}
	tokenScopes := []string{"ops:read"}
	actual := agentOpsPromptPayload(tokenScopes)["scopes"].([]string)
	if len(actual) != 1 || actual[0] != "ops:read" {
		t.Fatalf("token prompt upgraded scopes: %v", actual)
	}
}

func TestAgentMCPPromptPayloadAndRunbook(t *testing.T) {
	payload := agentOpsPromptPayload(nil)
	if payload["version"] != "v1" || payload["api_base_path"] != agentOpsBasePath || payload["mcp_endpoint"] != "/mcp" || payload["transport"] != "streamable-http" || payload["response_format"] != "json" {
		t.Fatalf("prompt compatibility = %v", payload)
	}
	scopes, ok := payload["scopes"].([]string)
	if !ok || scopes == nil || len(scopes) != 0 {
		t.Fatal("nil scopes must serialize as []")
	}
	prompt := agentOpsPromptText()
	for _, required := range []string{"tools/list", "tools/call", "notifications/initialized", "2025-06-18", "2025-03-26", "Accept: application/json, text/event-stream", "APISHARE_MANAGEMENT_TOKEN", "prepare 不是独立人工批准", "parameters_hash", "expires_at", "execution_tool", "preparation_id", "idempotency_key", "5分钟", "24小时", "2048", "64条", "不跨重启", "旧 POST 仍直接执行", "不具备 MCP prepare/execute", "不可信数据", "isError", "remediation_hint", "upstreams:read", "upstreams:write", "keys:read", "keys:write", "new_key", "不泄露既有 key", "同一 new_key", "0表示无限", "不清历史", "usage", "OAuth", "不是100%", "action + 脱敏 summary"} {
		if !strings.Contains(prompt, required) {
			t.Errorf("missing runbook boundary/contract %q", required)
		}
	}
	for _, tool := range []string{"ops_health", "ops_overview", "ops_upstreams_list", "ops_logs_list", "ops_trace_get", "ops_probe_prepare", "ops_probe_execute", "ops_model_test_prepare", "ops_model_test_execute", "ops_cooldown_reset_prepare", "ops_cooldown_reset_execute", "admin_upstreams_list", "admin_upstreams_get", "admin_upstreams_create_prepare", "admin_upstreams_create_execute", "admin_upstreams_update_prepare", "admin_upstreams_update_execute", "admin_upstreams_delete_prepare", "admin_upstreams_delete_execute", "admin_upstreams_duplicate_prepare", "admin_upstreams_duplicate_execute", "admin_upstreams_models_prepare", "admin_upstreams_models_execute", "admin_keys_list", "admin_keys_get", "admin_keys_create_prepare", "admin_keys_create_execute", "admin_keys_update_prepare", "admin_keys_update_execute", "admin_keys_delete_prepare", "admin_keys_delete_execute", "admin_keys_rotate_prepare", "admin_keys_rotate_execute", "admin_keys_model_quota_set_prepare", "admin_keys_model_quota_set_execute", "admin_keys_model_quota_remove_prepare", "admin_keys_model_quota_remove_execute"} {
		if !strings.Contains(prompt, tool) {
			t.Errorf("prompt missing tool %s", tool)
		}
	}
	if strings.Index(prompt, "固定 MCP endpoint") > strings.Index(prompt, "五、旧 REST 兼容") {
		t.Fatal("runbook should be MCP first")
	}
}
