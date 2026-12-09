package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func mcpUpstreamFixture(t *testing.T) (*gin.Engine, string, string) {
	t.Helper()
	r, _, _ := agentMCPTestRouter(t)
	_, full, err := dbCreateAgentKey("upstream-writer", []string{"upstreams:read", "upstreams:write"})
	if err != nil {
		t.Fatal(err)
	}
	_, read, err := dbCreateAgentKey("upstream-reader", []string{"upstreams:read"})
	if err != nil {
		t.Fatal(err)
	}
	agentMCPAdminPrepareQuota.Lock()
	oldPrepareStart, oldPrepareCount, oldPrepareKeys := agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys
	agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = time.Time{}, 0, nil
	agentMCPAdminPrepareQuota.Unlock()
	agentOpsProbeQuota.Lock()
	oldProbeStart, oldProbeCount, oldProbeKeys := agentOpsProbeQuota.start, agentOpsProbeQuota.count, agentOpsProbeQuota.keys
	agentOpsProbeQuota.start, agentOpsProbeQuota.count, agentOpsProbeQuota.keys = time.Time{}, 0, nil
	agentOpsProbeQuota.Unlock()
	t.Cleanup(func() {
		agentMCPAdminPrepareQuota.Lock()
		agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = oldPrepareStart, oldPrepareCount, oldPrepareKeys
		agentMCPAdminPrepareQuota.Unlock()
		agentOpsProbeQuota.Lock()
		agentOpsProbeQuota.start, agentOpsProbeQuota.count, agentOpsProbeQuota.keys = oldProbeStart, oldProbeCount, oldProbeKeys
		agentOpsProbeQuota.Unlock()
	})
	return r, full, read
}
func mcpUpstreamJSON(value any) string { b, _ := json.Marshal(value); return string(b) }
func mcpUpstreamPrepare(t *testing.T, r http.Handler, token, action string, args any) string {
	t.Helper()
	result := agentMCPTestCall(t, r, token, "admin_upstreams_"+action+"_prepare", mcpUpstreamJSON(args))
	if result.IsError {
		t.Fatalf("%s preparation: %s", action, mcpUpstreamJSON(result))
	}
	prep, ok := result.StructuredContent["preparation_id"].(string)
	if !ok {
		t.Fatalf("no preparation: %+v", result)
	}
	return prep
}
func mcpUpstreamExecute(t *testing.T, r http.Handler, token, action, prep, key string) agentMCPResult {
	t.Helper()
	return agentMCPTestCall(t, r, token, "admin_upstreams_"+action+"_execute", mcpUpstreamJSON(map[string]any{"preparation_id": prep, "idempotency_key": key}))
}
func mcpUpstreamMustOK(t *testing.T, result agentMCPResult) {
	t.Helper()
	if result.IsError {
		t.Fatalf("unexpected failure %s", mcpUpstreamJSON(result))
	}
}
func mcpUpstreamNoSecrets(t *testing.T, result any, secrets ...string) {
	t.Helper()
	raw := mcpUpstreamJSON(result)
	for _, secret := range secrets {
		if strings.Contains(raw, secret) {
			t.Fatalf("secret %q reflected: %s", secret, raw)
		}
	}
}

func TestAgentMCPUpstreamsLifecycleModelsAndReplay(t *testing.T) {
	for _, typ := range []string{"openai", "anthropic", "gemini"} {
		t.Run(typ, func(t *testing.T) {
			r, full, read := mcpUpstreamFixture(t)
			secret, header := "credential-private-123456", "header-private-654321"
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				if req.Method != "GET" {
					t.Errorf("unexpected generation method: %s", req.Method)
				}
				switch typ {
				case "anthropic":
					if req.Header.Get("x-api-key") != secret {
						t.Error("missing Anthropic key")
					}
				case "gemini":
					if req.Header.Get("x-goog-api-key") != secret {
						t.Error("missing Gemini key")
					}
				default:
					if req.Header.Get("Authorization") != "Bearer "+secret {
						t.Error("missing OpenAI key")
					}
				}
				if req.Header.Get("X-Private") != header {
					t.Error("missing saved header")
				}
				w.Header().Set("Content-Type", "application/json")
				if typ == "gemini" {
					fmt.Fprintf(w, `{"models":[{"name":"models/model-a"},{"name":%q},{"name":"models/model-b"}]}`, "models/"+secret)
				} else {
					fmt.Fprintf(w, `{"data":[{"id":"model-a"},{"id":%q},{"id":"model-b"},{"id":"instruction with spaces"}]}`, secret)
				}
			}))
			defer server.Close()
			create := map[string]any{"name": "saved " + secret, "type": typ, "base_url": server.URL, "api_key": secret, "models": "model-a", "priority": 7, "max_concurrency": 3, "header_overrides": []any{map[string]any{"name": "X-Private", "value": header}}, "model_map": []any{map[string]any{"model": "alias", "upstream_model": "model-a"}}}
			prep := mcpUpstreamPrepare(t, r, full, "create", create)
			var count int
			_ = db.QueryRow(`SELECT count(*) FROM upstreams`).Scan(&count)
			if count != 0 || requests.Load() != 0 {
				t.Fatal("prepare caused a side effect")
			}
			denied := agentMCPTestCall(t, r, read, "admin_upstreams_create_prepare", mcpUpstreamJSON(create))
			agentMCPTestCode(t, denied, "insufficient_scope")
			result := mcpUpstreamExecute(t, r, full, "create", prep, "create-once-key-12345")
			mcpUpstreamMustOK(t, result)
			mcpUpstreamNoSecrets(t, result, secret, header)
			id := int64(result.StructuredContent["upstream_id"].(float64))
			replay := mcpUpstreamExecute(t, r, full, "create", prep, "create-once-key-12345")
			if mcpUpstreamJSON(replay) != mcpUpstreamJSON(result) {
				t.Fatal("create replay differs")
			}
			_ = db.QueryRow(`SELECT count(*) FROM upstreams`).Scan(&count)
			if count != 1 {
				t.Fatal("duplicate create executed")
			}
			for _, name := range []string{"admin_upstreams_list", "admin_upstreams_get"} {
				args := `{}`
				if strings.HasSuffix(name, "_get") {
					args = fmt.Sprintf(`{"upstream_id":%d}`, id)
				}
				got := agentMCPTestCall(t, r, read, name, args)
				mcpUpstreamMustOK(t, got)
				mcpUpstreamNoSecrets(t, got, secret, header)
			}
			prep = mcpUpstreamPrepare(t, r, full, "models", map[string]any{"upstream_id": id})
			if requests.Load() != 0 {
				t.Fatal("model preparation made provider request")
			}
			result = mcpUpstreamExecute(t, r, full, "models", prep, "models-once-key-12345")
			mcpUpstreamMustOK(t, result)
			mcpUpstreamNoSecrets(t, result, secret, header)
			if requests.Load() != 1 || !strings.Contains(mcpUpstreamJSON(result), "model-a") || strings.Contains(mcpUpstreamJSON(result), "instruction with spaces") {
				t.Fatalf("not real sanitized model discovery: %s", mcpUpstreamJSON(result))
			}
			mcpUpstreamExecute(t, r, full, "models", prep, "models-once-key-12345")
			if requests.Load() != 1 {
				t.Fatal("model retry repeated network call")
			}
			prep = mcpUpstreamPrepare(t, r, full, "update", map[string]any{"upstream_id": id, "name": "renamed", "enabled": false, "priority": 2, "api_keys": []any{map[string]any{"id": "first", "api_key": secret, "max_concurrency": 2, "proxy_id": nil}}, "key_proxy_mode": "individual"})
			before, _ := dbGetUpstream(id)
			if before.Name == "renamed" {
				t.Fatal("update prepare wrote data")
			}
			result = mcpUpstreamExecute(t, r, full, "update", prep, "update-once-key-12345")
			mcpUpstreamMustOK(t, result)
			saved, _ := dbGetUpstream(id)
			if saved.Name != "renamed" || saved.Enabled || saved.Priority != 2 || len(saved.APIKeys) != 1 || saved.APIKeys[0].APIKey != secret {
				t.Fatalf("patch not persisted: %+v", agentMCPUpstreamView(saved))
			}
			prep = mcpUpstreamPrepare(t, r, full, "duplicate", map[string]any{"upstream_id": id, "name": "copy"})
			result = mcpUpstreamExecute(t, r, full, "duplicate", prep, "duplicate-once-key123")
			mcpUpstreamMustOK(t, result)
			mcpUpstreamNoSecrets(t, result, secret, header)
			dupID := int64(result.StructuredContent["upstream_id"].(float64))
			dup, _ := dbGetUpstream(dupID)
			if dup.APIKey != secret || dup.HeaderOverrides != saved.HeaderOverrides || dup.Models != saved.Models || dup.ID == id {
				t.Fatal("duplicate lost configuration")
			}
			prep = mcpUpstreamPrepare(t, r, full, "delete", map[string]any{"upstream_id": id})
			result = mcpUpstreamExecute(t, r, full, "delete", prep, "delete-once-key-12345")
			mcpUpstreamMustOK(t, result)
			mcpUpstreamMustOK(t, mcpUpstreamExecute(t, r, full, "delete", prep, "delete-once-key-12345"))
			if _, err := dbGetUpstream(id); err == nil {
				t.Fatal("delete did not remove upstream")
			}
		})
	}
}

func TestAgentMCPUpstreamsStaleAndProviderFailure(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		w.WriteHeader(502)
		fmt.Fprint(w, "provider-secret-error")
	}))
	defer server.Close()
	up := &Upstream{Name: "existing", Type: "openai", BaseURL: server.URL, APIKey: "saved-private-key", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := mcpUpstreamPrepare(t, r, full, "update", map[string]any{"upstream_id": up.ID, "weight": 2})
	_, _ = db.Exec(`UPDATE upstreams SET api_key=? WHERE id=?`, "changed-private-key", up.ID)
	result := mcpUpstreamExecute(t, r, full, "update", prep, "stale-upstream-key123")
	agentMCPTestCode(t, result, "configuration_changed")
	after, _ := dbGetUpstream(up.ID)
	if after.Weight != 1 {
		t.Fatal("stale execute wrote")
	}
	prep = mcpUpstreamPrepare(t, r, full, "models", map[string]any{"upstream_id": up.ID})
	result = mcpUpstreamExecute(t, r, full, "models", prep, "failed-models-key1234")
	agentMCPTestCode(t, result, "models_discovery_failed")
	mcpUpstreamNoSecrets(t, result, "provider-secret-error", "changed-private-key")
	mcpUpstreamExecute(t, r, full, "models", prep, "failed-models-key1234")
	if requests.Load() != 1 {
		t.Fatal("failed model discovery replayed network side effect")
	}
}

func TestAgentMCPUpstreamsRedirectAndValidation(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1); fmt.Fprint(w, `{"data":[]}`) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/models", http.StatusFound)
	}))
	defer origin.Close()
	up := &Upstream{Name: "redirect", Type: "openai", BaseURL: origin.URL, APIKey: "no-cross-origin-key", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := mcpUpstreamPrepare(t, r, full, "models", map[string]any{"upstream_id": up.ID})
	result := mcpUpstreamExecute(t, r, full, "models", prep, "redirect-models-key12")
	agentMCPTestCode(t, result, "models_discovery_failed")
	if redirected.Load() != 0 {
		t.Fatal("credentials followed redirect")
	}
	for _, base := range []string{"file:///tmp/test", "https://u:p@example.invalid", "https://example.invalid#part", "https://example.invalid?api_key=secret", "javascript:alert(1)"} {
		_, _, fail := agentMCPUpstreamPlanLocked("admin_upstreams_create", map[string]any{"name": "invalid", "type": "openai", "api_key": "secret", "base_url": base})
		if fail == nil || fail.StructuredContent["code"] != "invalid_base_url" {
			t.Fatalf("unsafe URL accepted %q: %+v", base, fail)
		}
	}
	_, _, fail := agentMCPUpstreamPlanLocked("admin_upstreams_update", map[string]any{"upstream_id": up.ID, "type": "cliproxy"})
	if fail == nil || fail.StructuredContent["code"] != "cliproxy_requires_new_pool" {
		t.Fatal("type conversion bypassed lifecycle")
	}
	for _, field := range []string{"header_overrides", "model_map"} {
		tool, _ := agentMCPFindTool("admin_upstreams_update_prepare")
		if _, ok := agentMCPValidate(tool, []byte(fmt.Sprintf(`{"upstream_id":1,%q:{"arbitrary":"json"}}`, field))); ok {
			t.Fatalf("wide %s JSON accepted", field)
		}
	}
}

func TestAgentMCPUpstreamsModelSnapshotDoesNotBlockConfiguration(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		close(entered)
		<-release
		fmt.Fprint(w, `{"data":[{"id":"snapshot-model"}]}`)
	}))
	defer server.Close()
	defer close(release)
	up := &Upstream{Name: "blocking", Type: "openai", BaseURL: server.URL, APIKey: "snapshot-private-key", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	prep := mcpUpstreamPrepare(t, r, full, "models", map[string]any{"upstream_id": up.ID})
	done := make(chan agentMCPResult, 1)
	go func() { done <- mcpUpstreamExecute(t, r, full, "models", prep, "blocking-model-key12") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("model request not started")
	}
	// No HTTP fixture/rate-registry mutation while the other request is running.
	// Domain operations still take precisely the same admin configuration lock.
	changed := make(chan agentMCPResult, 1)
	go func() {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/mcp", nil)
		args := map[string]any{"upstream_id": up.ID, "name": "edited-during-discovery", "api_key": "new-private-key"}
		rev, _, failure := agentMCPUpstreamPlan(c, "admin_upstreams_update", args)
		if failure != nil {
			changed <- *failure
			return
		}
		changed <- agentMCPUpstreamExecute(c, "admin_upstreams_update", args, rev)
	}()
	select {
	case result := <-changed:
		mcpUpstreamMustOK(t, result)
	case <-time.After(2 * time.Second):
		t.Fatal("model request holds global configuration lock")
	}
	// release is deferred after all assertions; don't wait for the model result
	// here because it is intentionally blocked. A cleanup drains completion.
	t.Cleanup(func() {
		select {
		case result := <-done:
			mcpUpstreamMustOK(t, result)
		case <-time.After(3 * time.Second):
			t.Error("snapshot discovery did not finish")
		}
	})
}

func TestAgentMCPUpstreamsPartialDeleteExplicitOutcome(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	up := &Upstream{Name: "partial", Type: "openai", BaseURL: "http://localhost:12345", APIKey: "saved-key", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cliproxy_pools(upstream_id,data_dir) VALUES(?,'test-only-metadata')`, up.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER mcp_test_pool_cleanup_failure BEFORE DELETE ON cliproxy_pools BEGIN SELECT RAISE(ABORT,'private sqlite error'); END`); err != nil {
		t.Fatal(err)
	}
	prep := mcpUpstreamPrepare(t, r, full, "delete", map[string]any{"upstream_id": up.ID})
	result := mcpUpstreamExecute(t, r, full, "delete", prep, "partial-delete-key12")
	agentMCPTestCode(t, result, "pool_cleanup_failed")
	if result.StructuredContent["deleted"] != true || result.StructuredContent["outcome"] != "configuration_deleted_pool_metadata_cleanup_incomplete" {
		t.Fatalf("ambiguous partial outcome: %+v", result)
	}
	mcpUpstreamNoSecrets(t, result, "private sqlite error", "saved-key")
	if _, err := dbGetUpstream(up.ID); err == nil {
		t.Fatal("expected configuration already deleted")
	}
	replay := mcpUpstreamExecute(t, r, full, "delete", prep, "partial-delete-key12")
	if mcpUpstreamJSON(replay) != mcpUpstreamJSON(result) {
		t.Fatal("partial deletion was rerun instead of replayed")
	}
}

func TestAgentMCPUpstreamsManagedPoolLifecycle(t *testing.T) {
	r, full, _ := mcpUpstreamFixture(t)
	withTestCLIProxyPools(t)
	prep := mcpUpstreamPrepare(t, r, full, "create", map[string]any{"name": "managed", "type": "cliproxy"})
	cliProxyPools.Lock()
	count := len(cliProxyPools.items)
	cliProxyPools.Unlock()
	if count != 0 {
		t.Fatal("prepare started pool")
	}
	result := mcpUpstreamExecute(t, r, full, "create", prep, "managed-create-key123")
	mcpUpstreamMustOK(t, result)
	id := int64(result.StructuredContent["upstream_id"].(float64))
	manager, err := cliProxyPool(id)
	if err != nil || !manager.Running() {
		t.Fatalf("managed pool missing: %v", err)
	}
	up, _ := dbGetUpstream(id)
	mcpUpstreamNoSecrets(t, result, up.APIKey)
	_, _, fail := agentMCPUpstreamPlanLocked("admin_upstreams_update", map[string]any{"upstream_id": id, "base_url": "http://other.invalid"})
	if fail == nil || fail.StructuredContent["code"] != "cliproxy_field_requires_pool_admin" {
		t.Fatal("managed connection replacement allowed")
	}
	prep = mcpUpstreamPrepare(t, r, full, "duplicate", map[string]any{"upstream_id": id, "name": "second-pool"})
	result = mcpUpstreamExecute(t, r, full, "duplicate", prep, "managed-duplicate-12")
	mcpUpstreamMustOK(t, result)
	dupID := int64(result.StructuredContent["upstream_id"].(float64))
	dup, err := cliProxyPool(dupID)
	if err != nil || !dup.Running() || dup == manager {
		t.Fatalf("duplicate not independent: %v", err)
	}
	original, _ := dbGetUpstream(id)
	copyUp, _ := dbGetUpstream(dupID)
	if original.APIKey == copyUp.APIKey || original.BaseURL == copyUp.BaseURL {
		t.Fatal("pool connection copied instead of independently generated")
	}
	if _, err := db.Exec(`INSERT INTO cliproxy_jobs(id,pool_id,action,status,created_at,updated_at) VALUES('pending-mcp',?,'test','queued','','')`, id); err != nil {
		t.Fatal(err)
	}
	_, _, fail = agentMCPUpstreamPlanLocked("admin_upstreams_delete", map[string]any{"upstream_id": id})
	if fail == nil || fail.StructuredContent["code"] != "upstream_has_active_pool_operations" {
		t.Fatal("active pool job not protected")
	}
	_, _ = db.Exec(`DELETE FROM cliproxy_jobs WHERE id='pending-mcp'`)
	prep = mcpUpstreamPrepare(t, r, full, "delete", map[string]any{"upstream_id": id})
	result = mcpUpstreamExecute(t, r, full, "delete", prep, "managed-delete-key12")
	mcpUpstreamMustOK(t, result)
	if manager.Running() {
		t.Fatal("deleted manager still running")
	}
	var poolRows int
	_ = db.QueryRow(`SELECT count(*) FROM cliproxy_pools WHERE upstream_id=?`, id).Scan(&poolRows)
	if poolRows != 0 {
		t.Fatal("pool lifecycle row not removed")
	}
}
