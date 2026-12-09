package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentMCPUpstreamsClineDiscoveryCredentialModes(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/models" {
			t.Errorf("unexpected Cline request %s", req.URL.Path)
		}
		fmt.Fprint(w, `{"data":[{"id":"cline-model"},{"id":"cline-private-key"}]}`)
	}))
	defer server.Close()
	up := &Upstream{Name: "cline", Type: "cline", BaseURL: server.URL, APIKey: "api-key:cline-private-key", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := mcpUpstreamPrepare(t, r, full, "models", map[string]any{"upstream_id": up.ID})
	result := mcpUpstreamExecute(t, r, full, "models", prep, "cline-models-key1234")
	mcpUpstreamMustOK(t, result)
	if !strings.Contains(mcpUpstreamJSON(result), "cline-model") {
		t.Fatal("Cline model not discovered")
	}
	mcpUpstreamNoSecrets(t, result, "cline-private-key")
	_, _ = db.Exec(`UPDATE upstreams SET api_key='refresh-token-private' WHERE id=?`, up.ID)
	result = agentMCPTestCall(t, r, full, "admin_upstreams_models_prepare", fmt.Sprintf(`{"upstream_id":%d}`, up.ID))
	agentMCPTestCode(t, result, "cline_refresh_discovery_requires_dedicated_admin")
}

func TestAgentMCPUpstreamsRotationDoesNotEchoOldCredential(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	old := "old-credential-private-123"
	up := &Upstream{Name: "label " + old, Type: "openai", BaseURL: "https://gateway.invalid", APIKey: old, Models: old, Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	// Rotation can change which values a new-row-only redactor knows about.
	// The preparation and result must still redact old saved credentials.
	args := map[string]any{"upstream_id": up.ID, "api_key": "new-credential-private-456", "name": "label " + old, "models": old}
	prep := mcpUpstreamPrepare(t, r, full, "update", args)
	result := mcpUpstreamExecute(t, r, full, "update", prep, "rotate-old-secret123")
	mcpUpstreamMustOK(t, result)
	mcpUpstreamNoSecrets(t, result, old, "new-credential-private-456")
}
