package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func resetAgentKeyRatesForTest(t *testing.T) {
	t.Helper()
	old := agentKeyRates
	agentKeyRates = newAgentKeyRateRegistry()
	t.Cleanup(func() { agentKeyRates = old })
}

func agentKeyTestRouter(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	r := testProxyAdminRouter(t)
	resetAgentKeyRatesForTest(t)
	ok := func(c *gin.Context) {
		value, exists := c.Get("agentKey")
		key, valid := value.(AgentManagementKey)
		if !exists || !valid {
			t.Error("agent context must contain an AgentManagementKey value")
		}
		c.JSON(200, key)
	}
	r.GET("/agent-test/read", agentKeyAuth(""), ok)
	r.GET("/agent-test/logs", agentKeyAuth("logs:read"), ok)
	r.GET("/agent-test/probe", agentKeyAuth(""), agentRequireScope("probe:run"), ok)
	r.GET("/agent-test/no-auth", agentRequireScope("ops:read"), ok)
	r.GET("/model-test", keyAuth(), func(c *gin.Context) { c.JSON(200, gin.H{"ok": true}) })
	return r, makeAdminToken()
}

func createAgentKeyViaAdmin(t *testing.T, r http.Handler, adminToken, body string) (AgentManagementKey, string) {
	t.Helper()
	w := deploymentRequest(r, "POST", currentAdminPath()+"/api/agent-keys", adminToken, body)
	if w.Code != 201 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create agent key: %d %s", w.Code, w.Body.String())
	}
	var result struct {
		Key   AgentManagementKey `json:"key"`
		Token string             `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Token == "" || result.Key.ID <= 0 {
		t.Fatalf("invalid creation result: %s", w.Body.String())
	}
	return result.Key, result.Token
}

func assertAgentKeyError(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	var result struct{ Error, Code string }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Error == "" || result.Code == "" {
		t.Fatalf("expected structured agent error: %s, %v", w.Body.String(), err)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("sensitive error is cacheable")
	}
}

func TestAgentKeyLifecycleAndDigestOnlyStorage(t *testing.T) {
	r, admin := agentKeyTestRouter(t)
	key, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"  readonly bot  "}`)
	if key.Name != "readonly bot" || !key.Enabled || len(key.Scopes) != 1 || key.Scopes[0] != "ops:read" || key.CreatedAt == "" || key.LastUsedAt != "" {
		t.Fatalf("unexpected initial metadata: %+v", key)
	}
	if len(token) != 48 || !strings.HasPrefix(token, "apim-") || key.Prefix != token[:13] {
		t.Fatalf("unexpected credential shape or prefix")
	}
	var storedHash, storedPrefix, storedName, storedScopes string
	if err := db.QueryRow(`SELECT token_hash,prefix,name,scopes FROM agent_management_keys WHERE id=?`, key.ID).Scan(&storedHash, &storedPrefix, &storedName, &storedScopes); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(token))
	if storedHash != hex.EncodeToString(digest[:]) || storedPrefix != key.Prefix || strings.Contains(storedHash+storedPrefix+storedName+storedScopes, token) {
		t.Fatal("database must contain only a SHA256 digest and short display prefix")
	}
	var plaintextColumns int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('agent_management_keys') WHERE name IN ('key','token','plaintext')`).Scan(&plaintextColumns); err != nil || plaintextColumns != 0 {
		t.Fatalf("unexpected plaintext column: %d %v", plaintextColumns, err)
	}
	listPath := currentAdminPath() + "/api/agent-keys"
	w := deploymentRequest(r, "GET", listPath, admin, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), storedHash) {
		t.Fatalf("list leaks credential material: %d %s", w.Code, w.Body.String())
	}
	var list struct {
		Items []AgentManagementKey `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0].LastUsedAt != "" {
		t.Fatalf("bad list: %s %v", w.Body.String(), err)
	}
	w = deploymentRequest(r, "GET", "/agent-test/read", token, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), storedHash) {
		t.Fatalf("auth/context: %d %s", w.Code, w.Body.String())
	}
	var authenticated AgentManagementKey
	if err := json.Unmarshal(w.Body.Bytes(), &authenticated); err != nil || authenticated.LastUsedAt == "" {
		t.Fatalf("last use not recorded: %s %v", w.Body.String(), err)
	}
	if _, err := time.Parse(time.RFC3339, authenticated.LastUsedAt); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/%d", listPath, key.ID)
	for _, enabled := range []bool{false, true} {
		w = deploymentRequest(r, "PATCH", path, admin, fmt.Sprintf(`{"enabled":%t}`, enabled))
		if w.Code != 200 || strings.Contains(w.Body.String(), token) {
			t.Fatalf("patch: %d %s", w.Code, w.Body.String())
		}
		var patched AgentManagementKey
		if err := json.Unmarshal(w.Body.Bytes(), &patched); err != nil || patched.Enabled != enabled {
			t.Fatalf("patch metadata: %s %v", w.Body.String(), err)
		}
		w = deploymentRequest(r, "GET", "/agent-test/read", token, "")
		if enabled && w.Code != 200 {
			t.Fatalf("re-enabled key not accepted: %d %s", w.Code, w.Body.String())
		}
		if !enabled {
			assertAgentKeyError(t, w, 401)
		}
	}
	w = deploymentRequest(r, "DELETE", path, admin, "")
	if w.Code != 200 || w.Body.String() != `{"ok":true}` {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/agent-test/read", token, ""), 401)
	assertAgentKeyError(t, deploymentRequest(r, "DELETE", path, admin, ""), 404)
	w = deploymentRequest(r, "GET", listPath, admin, "")
	if w.Code != 200 || w.Body.String() != `{"items":[]}` {
		t.Fatalf("empty list: %d %s", w.Code, w.Body.String())
	}
	if err := migrateAgentKeySchema(); err != nil {
		t.Fatalf("migration must be idempotent: %v", err)
	}
}

func TestAgentKeyAuthenticationAndPrivilegeIsolation(t *testing.T) {
	r, admin := agentKeyTestRouter(t)
	key, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"limited","scopes":["logs:read"]}`)
	if !key.HasScope("ops:read") || !key.HasScope("logs:read") || key.HasScope("probe:run") {
		t.Fatalf("incorrect scopes: %+v", key)
	}
	if w := deploymentRequest(r, "GET", "/agent-test/logs", token, ""); w.Code != 200 {
		t.Fatalf("granted scope denied: %d %s", w.Code, w.Body.String())
	}
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/agent-test/probe", token, ""), 403)
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/agent-test/no-auth", token, ""), 401)
	_, readToken := createAgentKeyViaAdmin(t, r, admin, `{"name":"readonly","scopes":[]}`)
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/agent-test/logs", readToken, ""), 403)
	_, fullToken := createAgentKeyViaAdmin(t, r, admin, `{"name":"operator","scopes":["upstream:recover","probe:run","logs:read","ops:read"]}`)
	if w := deploymentRequest(r, "GET", "/agent-test/probe", fullToken, ""); w.Code != 200 {
		t.Fatalf("explicit probe scope denied: %d %s", w.Code, w.Body.String())
	}
	if err := dbInsertKey(&ApiKey{Name: "ordinary", Key: "sk-agent-isolation", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, otherToken := range []string{"", "sk-agent-isolation", admin, token + "x", token[:len(token)-1], "apim-" + strings.Repeat("!", 43)} {
		assertAgentKeyError(t, deploymentRequest(r, "GET", "/agent-test/read", otherToken, ""), 401)
	}
	for _, test := range []struct {
		path, header, value string
		cookie              bool
	}{
		{"/agent-test/read?key=" + token, "", "", false},
		{"/agent-test/read", "x-api-key", token, false},
		{"/agent-test/read", "x-goog-api-key", token, false},
		{"/agent-test/read", "Authorization", token, false},
		{"/agent-test/read", "Authorization", "Basic " + token, false},
		{"/agent-test/read", "Authorization", "Bearer  " + token, false},
		{"/agent-test/read", "", "", true},
	} {
		req := httptest.NewRequest("GET", test.path, nil)
		if test.header != "" {
			req.Header.Set(test.header, test.value)
		}
		if test.cookie {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: admin})
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assertAgentKeyError(t, w, 401)
	}
	req := httptest.NewRequest("GET", "/agent-test/read", nil)
	req.Header.Add("Authorization", "Bearer "+token)
	req.Header.Add("Authorization", "Bearer "+fullToken)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assertAgentKeyError(t, w, 401)
	// All management verbs remain exclusively admin-authenticated, including
	// when a valid admin cookie accompanies the invalid admin bearer token.
	path := currentAdminPath() + "/api/agent-keys"
	for _, operation := range []struct{ method, suffix, body string }{
		{"GET", "", ""}, {"POST", "", `{"name":"intruder"}`},
		{"PATCH", fmt.Sprintf("/%d", key.ID), `{"enabled":false}`},
		{"DELETE", fmt.Sprintf("/%d", key.ID), ""},
	} {
		req := httptest.NewRequest(operation.method, path+operation.suffix, strings.NewReader(operation.body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: admin})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatalf("agent credential accessed admin CRUD: %d %s", w.Code, w.Body.String())
		}
	}
	if w := deploymentRequest(r, "GET", "/model-test", token, ""); w.Code != 401 {
		t.Fatal("agent credential accepted as inference key")
	}
	if w := deploymentRequest(r, "GET", "/model-test", "sk-agent-isolation", ""); w.Code != 200 {
		t.Fatal("ordinary keyAuth semantics changed")
	}
}

func TestAgentKeyInputValidationAndBounds(t *testing.T) {
	r, admin := agentKeyTestRouter(t)
	path := currentAdminPath() + "/api/agent-keys"
	for _, body := range []string{
		``, `{`, `null`, `[]`, `{}`, `{"name":""}`, `{"name":"  "}`,
		`{"name":"bad\nname"}`, `{"name":123}`, `{"name":"ok","scopes":"ops:read"}`,
		`{"name":"ok","scopes":["unknown"]}`, `{"name":"ok","scopes":[""]}`,
		`{"name":"ok","scopes":[` + strings.TrimSuffix(strings.Repeat(`"ops:read",`, len(agentKeyScopeOrder)+1), ",") + `]}`,
		`{"name":"ok","unexpected":true}`, `{"name":"ok","expires_at":"2099-01-01"}`,
		`{"name":"ok"} {}`, fmt.Sprintf(`{"name":%q}`, strings.Repeat("界", 101)),
		fmt.Sprintf(`{"name":%q}`, strings.Repeat("x", agentKeyMaxBodyBytes)),
	} {
		w := deploymentRequest(r, "POST", path, admin, body)
		assertAgentKeyError(t, w, 400)
	}
	key, _ := createAgentKeyViaAdmin(t, r, admin, fmt.Sprintf(`{"name":%q}`, strings.Repeat("界", 100)))
	itemPath := fmt.Sprintf("%s/%d", path, key.ID)
	for _, body := range []string{``, `{`, `null`, `{}`, `{"enabled":null}`, `{"enabled":"true"}`, `{"enabled":true,"scopes":["probe:run"]}`, `{"enabled":true} {}`} {
		assertAgentKeyError(t, deploymentRequest(r, "PATCH", itemPath, admin, body), 400)
	}
	for _, id := range []string{"nope", "0", "-1", "9999999999999999999999"} {
		for _, method := range []string{"PATCH", "DELETE"} {
			assertAgentKeyError(t, deploymentRequest(r, method, path+"/"+id, admin, `{"enabled":true}`), 400)
		}
	}
	assertAgentKeyError(t, deploymentRequest(r, "PATCH", path+"/999999", admin, `{"enabled":true}`), 404)
	for i := 1; i < agentKeyMaxCount; i++ {
		if _, _, err := dbCreateAgentKey(fmt.Sprintf("bot-%d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	assertAgentKeyError(t, deploymentRequest(r, "POST", path, admin, `{"name":"over-limit"}`), 409)
	w := deploymentRequest(r, "GET", path, admin, "")
	var list struct {
		Items []AgentManagementKey `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || len(list.Items) != agentKeyMaxCount {
		t.Fatalf("bounded list: %d %v %s", w.Code, err, w.Body.String())
	}
	if w := deploymentRequest(r, "DELETE", itemPath, admin, ""); w.Code != 200 {
		t.Fatal("delete at capacity failed")
	}
	createAgentKeyViaAdmin(t, r, admin, `{"name":"replacement"}`)
}

func TestAgentKeyRateLimits(t *testing.T) {
	r, admin := agentKeyTestRouter(t)
	_, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"rate test"}`)
	limited := false
	for i := 0; i < 30; i++ {
		w := deploymentRequest(r, "GET", "/agent-test/read", token, "")
		if w.Code == 429 {
			assertAgentKeyError(t, w, 429)
			if w.Header().Get("Retry-After") == "" {
				t.Fatal("missing Retry-After")
			}
			limited = true
			break
		}
		if w.Code != 200 {
			t.Fatalf("unexpected rate status: %d %s", w.Code, w.Body.String())
		}
	}
	if !limited {
		t.Fatal("agent key requests were not rate limited")
	}
	agentKeyRates = newAgentKeyRateRegistry()
	for i := 0; i < 41; i++ {
		w := deploymentRequest(r, "GET", "/agent-test/read", "invalid", "")
		if i < 40 {
			assertAgentKeyError(t, w, 401)
		} else {
			assertAgentKeyError(t, w, 429)
		}
	}
	registry := newAgentKeyRateRegistry()
	releases := []func(){}
	for i := 0; i < 4; i++ {
		release, ok := registry.allow("key:concurrent", 5, 20, true)
		if !ok {
			t.Fatal("initial concurrent request denied")
		}
		releases = append(releases, release)
	}
	if _, ok := registry.allow("key:concurrent", 5, 20, true); ok {
		t.Fatal("fifth in-flight request allowed")
	}
	for _, release := range releases {
		release()
	}
	if release, ok := registry.allow("key:concurrent", 5, 20, true); !ok {
		t.Fatal("released slot not reusable")
	} else {
		release()
	}
	for i := 0; i < 4096; i++ {
		registry.items[fmt.Sprintf("full:%d", i)] = &agentKeyRateEntry{lastUsed: time.Now()}
	}
	if _, ok := registry.allow("new-identity", 5, 20, false); ok {
		t.Fatal("rate registry grew beyond bound")
	}
}

func TestAgentKeyConcurrentCreationLimit(t *testing.T) {
	modelsTestDB(t)
	var created, limited atomic.Int64
	var workers sync.WaitGroup
	for i := 0; i < agentKeyMaxCount+20; i++ {
		workers.Go(func() {
			_, _, err := dbCreateAgentKey("concurrent bot", nil)
			if err == nil {
				created.Add(1)
			} else if err == errAgentKeyLimit {
				limited.Add(1)
			} else {
				t.Errorf("concurrent creation: %v", err)
			}
		})
	}
	workers.Wait()
	if created.Load() != agentKeyMaxCount || limited.Load() != 20 {
		t.Fatalf("capacity race: created=%d limited=%d", created.Load(), limited.Load())
	}
}

func TestAgentKeyNewRouterWiring(t *testing.T) {
	_, admin := agentKeyTestRouter(t)
	r := newRouter()
	_, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"wired read-only agent"}`)
	w := deploymentRequest(r, "GET", "/api/agent/v1/prompt", token, "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("ops routes not wired to dedicated auth: %d %s", w.Code, w.Body.String())
	}
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/api/agent/v1/logs", token, ""), 403)
	assertAgentKeyError(t, deploymentRequest(r, "GET", "/api/agent/v1/prompt", admin, ""), 401)
	if w := deploymentRequest(r, "GET", "/v1/models", token, ""); w.Code != 401 {
		t.Fatal("agent token accepted by wired inference route")
	}
	w = deploymentRequest(r, "GET", currentAdminPath()+"/api/agent-prompt", admin, "")
	if w.Code != 200 {
		t.Fatalf("admin prompt route not wired: %d %s", w.Code, w.Body.String())
	}
	w = deploymentRequest(r, "GET", currentAdminPath()+"/api/agent-prompt", token, "")
	if w.Code != 401 {
		t.Fatal("agent token accepted by admin prompt route")
	}
}

func TestAgentKeyRoutesFollowCustomAdminPath(t *testing.T) {
	r := deploymentTestRouter(t)
	resetAgentKeyRatesForTest(t)
	result := deploymentJSON(t, deploymentRequest(r, "PUT", "/setup/api/deployment", "", `{"new_password":"agent-test-password","confirm_password":"agent-test-password","admin_path":"agent-console"}`), 200)
	admin := result["token"].(string)
	key, token := createAgentKeyViaAdmin(t, r, admin, `{"name":"custom admin path"}`)
	for _, path := range []string{"/api/agent-keys", "/admin/api/agent-keys", "/v1/agent-keys"} {
		if w := deploymentRequest(r, "GET", path, admin, ""); w.Code != 404 {
			t.Fatalf("old/public admin route %s exists: %d", path, w.Code)
		}
	}
	for _, credential := range []string{"", token, "sk-deployment-test"} {
		if w := deploymentRequest(r, "GET", "/agent-console/api/agent-keys", credential, ""); w.Code != 401 {
			t.Fatalf("nonadmin credential accessed custom admin path: %d", w.Code)
		}
	}
	if w := deploymentRequest(r, "PATCH", fmt.Sprintf("/agent-console/api/agent-keys/%d", key.ID), admin, `{"enabled":false}`); w.Code != 200 {
		t.Fatalf("custom admin update failed: %d %s", w.Code, w.Body.String())
	}
}
