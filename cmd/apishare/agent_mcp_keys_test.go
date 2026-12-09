package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

func mcpKeyContext() *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/mcp", nil)
	return c
}
func mcpKeyRun(t *testing.T, action string, args map[string]any) agentMCPResult {
	t.Helper()
	c := mcpKeyContext()
	rev, summary, failure := agentMCPKeyPlan(c, "admin_keys_"+action, args)
	if failure != nil {
		t.Fatalf("%s plan: %+v", action, *failure)
	}
	if rev == "" || summary == nil {
		t.Fatal("empty plan")
	}
	result := agentMCPKeyExecute(c, "admin_keys_"+action, args, rev)
	if result.IsError {
		t.Fatalf("%s execute: %+v", action, result)
	}
	return result
}
func mcpKeyLoad(t *testing.T, id int64) *ApiKey {
	t.Helper()
	ak, err := dbGetKeyByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return ak
}
func mcpKeyAssertUsage(t *testing.T, id int64, total, shared, model float64) {
	t.Helper()
	ak := mcpKeyLoad(t, id)
	if ak.UsedUSD != total || ak.SharedUsedUSD != shared {
		t.Fatalf("usage changed: %+v", ak)
	}
	var used float64
	if err := db.QueryRow(`SELECT used_usd FROM api_key_model_quotas WHERE key_id=? AND model='model-a'`, id).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used != model {
		t.Fatalf("model history changed: %v != %v", used, model)
	}
}

func TestMCPKeyLifecycleAndConsumptionHistory(t *testing.T) {
	modelsTestDB(t)
	created := mcpKeyRun(t, "create", map[string]any{"name": "new member", "quota_usd": 10.5})
	id := created.StructuredContent["key_id"].(int64)
	secret := created.StructuredContent["new_key"].(string)
	ak := mcpKeyLoad(t, id)
	if ak.Key != secret || ak.allowsModel("model-a") || ak.QPS != 3 || ak.Concurrency != 5 {
		t.Fatalf("bad defaults: %+v", ak)
	}
	mcpKeyRun(t, "update", map[string]any{"key_id": id, "models": []string{"model-a", "model-b"}, "qps": 2.5, "rpm": int64(12), "tpm": int64(100), "concurrency": int64(3)})
	mcpKeyRun(t, "model_quota_set", map[string]any{"key_id": id, "model": "model-a", "quota_usd": 4.75})
	if err := dbChargeKey(id, "model-a", 1.25, true); err != nil {
		t.Fatal(err)
	}
	if err := dbChargeKey(id, "model-b", 2.5, false); err != nil {
		t.Fatal(err)
	}
	mcpKeyRun(t, "model_quota_set", map[string]any{"key_id": id, "model": "model-a", "quota_usd": 0.0})
	mcpKeyAssertUsage(t, id, 3.75, 2.5, 1.25)
	mcpKeyRun(t, "model_quota_remove", map[string]any{"key_id": id, "model": "model-a"})
	if _, ok := mcpKeyLoad(t, id).ModelQuotas["model-a"]; ok {
		t.Fatal("remove left independent quota")
	}
	mcpKeyAssertUsage(t, id, 3.75, 2.5, 1.25)
	mcpKeyRun(t, "model_quota_set", map[string]any{"key_id": id, "model": "model-a", "quota_usd": 8.0})
	if mcpKeyLoad(t, id).ModelQuotas["model-a"].UsedUSD != 1.25 {
		t.Fatal("restoring quota cleared history")
	}
	mcpKeyRun(t, "update", map[string]any{"key_id": id, "models": []string{"model-b"}})
	if len(mcpKeyLoad(t, id).ModelQuotas) != 0 {
		t.Fatal("unbinding did not detach budget")
	}
	mcpKeyAssertUsage(t, id, 3.75, 2.5, 1.25)
	mcpKeyRun(t, "update", map[string]any{"key_id": id, "models": []string{"model-a", "model-b"}, "model_quotas": []map[string]any{{"model": "model-a", "quota_usd": 6.0}, {"model": "model-b", "quota_usd": 2.0}}})
	mcpKeyAssertUsage(t, id, 3.75, 2.5, 1.25)
	rotated := mcpKeyRun(t, "rotate", map[string]any{"key_id": id})
	next := rotated.StructuredContent["new_key"].(string)
	if next == secret {
		t.Fatal("rotation reused key")
	}
	if _, err := dbGetKeyByKey(secret); err != sql.ErrNoRows {
		t.Fatalf("old key still accepted: %v", err)
	}
	if _, err := dbGetKeyByKey(next); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"admin_keys_list", "admin_keys_get"} {
		args := map[string]any{}
		if name == "admin_keys_get" {
			args["key_id"] = id
		}
		out := agentMCPKeyRead(mcpKeyContext(), name, args)
		if out.IsError {
			t.Fatal(out)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), secret) || strings.Contains(string(raw), next) || strings.Contains(string(raw), `\"key\":\"sk-`) {
			t.Fatal("read leaked secret")
		}
	}
	mcpKeyRun(t, "delete", map[string]any{"key_id": id})
	if _, err := dbGetKeyByID(id); err != sql.ErrNoRows {
		t.Fatalf("key not deleted: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM api_key_model_quotas WHERE key_id=?`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphan quotas: %d %v", count, err)
	}
}

func TestMCPKeyRejectsUntrustedInputs(t *testing.T) {
	modelsTestDB(t)
	cases := []string{
		`{"name":"bad","quota_usd":-1}`, `{"name":"bad","quota_usd":null}`, `{"name":"bad","quota_usd":1e999}`,
		`{"name":"bad","used_usd":1}`, `{"name":"bad","shared_used_usd":1}`, `{"name":"bad","key":"chosen"}`,
		`{"name":"bad","models":[null]}`, `{"name":"bad","concurrency":0}`, `{"name":"bad","rpm":-1}`,
		`{"name":"bad","models":["model-a"],"model_quotas":[{"model":"model-a","quota_usd":3,"used_usd":0}]}`,
		`{"name":"bad","models":["model-a"],"model_quotas":[{"model":"model-a","quota_usd":3,"extra":true}]}`,
	}
	var tool agentMCPTool
	for _, candidate := range agentMCPKeyTools() {
		if candidate.Name == "admin_keys_create_prepare" {
			tool = candidate
		}
	}
	for _, raw := range cases {
		if _, ok := agentMCPValidate(tool, []byte(raw)); ok {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, args := range []map[string]any{
		{"name": "bad", "quota_usd": math.NaN()}, {"name": "bad", "quota_usd": math.Inf(1)},
		{"name": "bad", "models": []string{"model-a", "model-a"}},
		{"name": "bad", "model_quotas": []map[string]any{{"model": "model-a", "quota_usd": 1.0}}},
		{"name": "bad", "models": []string{"model-a"}, "model_quotas": []map[string]any{{"model": "model-a", "quota_usd": 1.0}, {"model": "model-a", "quota_usd": 2.0}}},
	} {
		if _, _, failure := agentMCPKeyPlan(mcpKeyContext(), "admin_keys_create", args); failure == nil {
			t.Fatalf("accepted %+v", args)
		}
	}
	created := mcpKeyRun(t, "create", map[string]any{"name": "literal star", "models": []string{"*"}})
	id := created.StructuredContent["key_id"].(int64)
	if mcpKeyLoad(t, id).allowsModel("model-a") {
		t.Fatal("star unexpectedly authorized a different model")
	}
	if _, _, failure := agentMCPKeyPlan(mcpKeyContext(), "admin_keys_model_quota_set", map[string]any{"key_id": id, "model": "model-a", "quota_usd": 2.0}); failure == nil {
		t.Fatal("quota implicitly granted access")
	}
}

func TestMCPKeyRevisionIgnoresUsageButBindsAllConfiguration(t *testing.T) {
	modelsTestDB(t)
	created := mcpKeyRun(t, "create", map[string]any{"name": "revision", "models": []string{"model-a"}, "model_quotas": []map[string]any{{"model": "model-a", "quota_usd": 10.0}}})
	id := created.StructuredContent["key_id"].(int64)
	args := map[string]any{"key_id": id, "name": "edited"}
	rev, _, failure := agentMCPKeyPlan(mcpKeyContext(), "admin_keys_update", args)
	if failure != nil {
		t.Fatal(failure)
	}
	if err := dbChargeKey(id, "model-a", 0.5, true); err != nil {
		t.Fatal(err)
	}
	if err := dbChargeKey(id, "model-b", 0.25, false); err != nil {
		t.Fatal(err)
	}
	if result := agentMCPKeyExecute(mcpKeyContext(), "admin_keys_update", args, rev); result.IsError {
		t.Fatalf("usage invalidated revision: %+v", result)
	}
	mcpKeyAssertUsage(t, id, 0.75, 0.25, 0.5)
	for _, query := range []string{
		`UPDATE api_keys SET note=note||'x' WHERE id=?`, `UPDATE api_keys SET key=key||'x' WHERE id=?`,
		`UPDATE api_keys SET show_on_home=1-show_on_home WHERE id=?`, `UPDATE api_keys SET models=models||',model-c' WHERE id=?`,
		`UPDATE api_key_model_quotas SET quota_usd=quota_usd+1 WHERE key_id=?`,
	} {
		rev, _, failure = agentMCPKeyPlan(mcpKeyContext(), "admin_keys_update", args)
		if failure != nil {
			t.Fatal(failure)
		}
		if _, err := db.Exec(query, id); err != nil {
			t.Fatal(err)
		}
		agentMCPTestCode(t, agentMCPKeyExecute(mcpKeyContext(), "admin_keys_update", args, rev), "configuration_changed")
	}
}

func TestMCPKeyConcurrentPlansCannotLoseUpdates(t *testing.T) {
	modelsTestDB(t)
	// Use more than one DB connection to test SQLite's writer reservation, not
	// merely the production pool's max-one-connection serialization.
	db.SetMaxOpenConns(4)
	created := mcpKeyRun(t, "create", map[string]any{"name": "concurrent"})
	id := created.StructuredContent["key_id"].(int64)
	args := []map[string]any{{"key_id": id, "name": "first"}, {"key_id": id, "note": "second"}}
	revisions := []string{"", ""}
	for i := range args {
		var failure *agentMCPResult
		revisions[i], _, failure = agentMCPKeyPlan(mcpKeyContext(), "admin_keys_update", args[i])
		if failure != nil {
			t.Fatal(failure)
		}
	}
	start := make(chan struct{})
	out := make(chan agentMCPResult, 2)
	var wg sync.WaitGroup
	for i := range args {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			out <- agentMCPKeyExecute(mcpKeyContext(), "admin_keys_update", args[i], revisions[i])
		}(i)
	}
	close(start)
	wg.Wait()
	close(out)
	success, stale := 0, 0
	for result := range out {
		if !result.IsError {
			success++
		} else if result.StructuredContent["code"] == "configuration_changed" {
			stale++
		} else {
			t.Fatalf("unexpected concurrent result: %+v", result)
		}
	}
	if success != 1 || stale != 1 {
		t.Fatalf("lost update protection failed: success=%d stale=%d", success, stale)
	}
}

func TestMCPKeyPlanShowsProposedChangesDeterministically(t *testing.T) {
	modelsTestDB(t)
	args := map[string]any{"name": "planned", "note": "untrusted note", "models": []string{"model-z", "model-a"}, "qps": 2.5, "concurrency": int64(4), "rpm": int64(12), "tpm": int64(1000), "model_quotas": []map[string]any{{"model": "model-z", "quota_usd": 0.0}, {"model": "model-a", "quota_usd": 0.0}}}
	var hash string
	for i := 0; i < 25; i++ {
		_, summary, failure := agentMCPKeyPlan(mcpKeyContext(), "admin_keys_create", args)
		if failure != nil {
			t.Fatal(failure)
		}
		for _, field := range []string{"name", "note", "qps", "concurrency", "rpm", "tpm", "changed_fields"} {
			if _, ok := summary[field]; !ok {
				t.Fatalf("summary omits %s: %+v", field, summary)
			}
		}
		if summary["name"] != "planned" || summary["qps"] != 2.5 {
			t.Fatalf("summary omits proposed values: %+v", summary)
		}
		if got := fmt.Sprint(summary["unlimited_models"]); got != "[model-a model-z]" {
			t.Fatalf("unordered unlimited models: %s", got)
		}
		current := agentMCPHash(summary)
		if hash != "" && current != hash {
			t.Fatal("public summary hash is unstable")
		}
		hash = current
	}
}

func TestMCPKeyPaginationAndSessionRevocation(t *testing.T) {
	modelsTestDB(t)
	ids := []int64{}
	for i := 0; i < 3; i++ {
		result := mcpKeyRun(t, "create", map[string]any{"name": fmt.Sprintf("page-%d", i)})
		ids = append(ids, result.StructuredContent["key_id"].(int64))
	}
	result := agentMCPKeyRead(mcpKeyContext(), "admin_keys_list", map[string]any{"page": int64(2), "size": int64(1)})
	if result.IsError || result.StructuredContent["total"] != int64(3) {
		t.Fatalf("bad pagination: %+v", result)
	}
	items := result.StructuredContent["items"].([]map[string]any)
	if len(items) != 1 || items[0]["key_id"] != ids[1] {
		t.Fatalf("bad page items: %+v", items)
	}
	result = agentMCPKeyRead(mcpKeyContext(), "admin_keys_list", map[string]any{"page": int64(5), "size": int64(1)})
	if result.IsError || len(result.StructuredContent["items"].([]map[string]any)) != 0 {
		t.Fatal("empty page not empty")
	}
	for _, action := range []string{"rotate", "update", "delete"} {
		id := ids[0]
		for _, query := range []string{
			`INSERT INTO key_view_sessions(token_hash,key_id,expires_at) VALUES('viewer',?,9999999999)`,
			`INSERT INTO xauth_user_sessions(token_hash,sub,key_id,expires_at) VALUES('xauth','subject',?,9999999999)`,
		} {
			if _, err := db.Exec(query, id); err != nil {
				t.Fatal(err)
			}
		}
		args := map[string]any{"key_id": id}
		if action == "update" {
			args["enabled"] = false
		}
		mcpKeyRun(t, action, args)
		for _, table := range []string{"key_view_sessions", "xauth_user_sessions"} {
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE key_id=?`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("%s failed revoking %s: %v count=%d", action, table, err, count)
			}
		}
	}
}

func TestMCPKeyAuthorizedReplayAndScopeIsolation(t *testing.T) {
	r, legacy, _ := agentMCPTestRouter(t)
	_, token, err := dbCreateAgentKey("key manager", []string{"keys:read", "keys:write"})
	if err != nil {
		t.Fatal(err)
	}
	_, reader, err := dbCreateAgentKey("key reader", []string{"keys:read"})
	if err != nil {
		t.Fatal(err)
	}
	agentMCPAdminPrepareQuota.Lock()
	oldStart, oldCount, oldKeys := agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys
	agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = 0, map[int64]int{}
	agentMCPAdminPrepareQuota.Unlock()
	t.Cleanup(func() {
		agentMCPAdminPrepareQuota.Lock()
		agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = oldStart, oldCount, oldKeys
		agentMCPAdminPrepareQuota.Unlock()
	})
	call := func(token, tool, args string) agentMCPResult { return agentMCPTestCall(t, r, token, tool, args) }
	agentMCPTestCode(t, call(legacy, "admin_keys_list", `{}`), "insufficient_scope")
	agentMCPTestCode(t, call(reader, "admin_keys_create_prepare", `{"name":"forbidden"}`), "insufficient_scope")
	prepare := call(token, "admin_keys_create_prepare", `{"name":"replay"}`)
	if prepare.IsError {
		t.Fatalf("prepare: %+v", prepare)
	}
	raw, _ := json.Marshal(prepare)
	if strings.Contains(string(raw), "new_key") {
		t.Fatal("prepare exposed credential")
	}
	prep := prepare.StructuredContent["preparation_id"].(string)
	executeArgs := fmt.Sprintf(`{"preparation_id":%q,"idempotency_key":"create-replay-00001"}`, prep)
	first := call(token, "admin_keys_create_execute", executeArgs)
	if first.IsError {
		t.Fatalf("execute: %+v", first)
	}
	second := call(token, "admin_keys_create_execute", executeArgs)
	if second.IsError || first.StructuredContent["new_key"] != second.StructuredContent["new_key"] {
		t.Fatal("create replay differs")
	}
	var count int
	if err = db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate create: count=%d %v", count, err)
	}
	id := int64(first.StructuredContent["key_id"].(float64))
	old := first.StructuredContent["new_key"].(string)
	prepare = call(token, "admin_keys_rotate_prepare", fmt.Sprintf(`{"key_id":%d}`, id))
	if prepare.IsError {
		t.Fatal(prepare)
	}
	rotateArgs := fmt.Sprintf(`{"preparation_id":%q,"idempotency_key":"rotate-replay-00001"}`, prepare.StructuredContent["preparation_id"])
	first = call(token, "admin_keys_rotate_execute", rotateArgs)
	if first.IsError {
		t.Fatal(first)
	}
	second = call(token, "admin_keys_rotate_execute", rotateArgs)
	if second.IsError || first.StructuredContent["new_key"] != second.StructuredContent["new_key"] || first.StructuredContent["new_key"] == old {
		t.Fatal("rotation replay changed key")
	}
	get := call(reader, "admin_keys_get", fmt.Sprintf(`{"key_id":%d}`, id))
	raw, _ = json.Marshal(get)
	if get.IsError || strings.Contains(string(raw), first.StructuredContent["new_key"].(string)) || strings.Contains(string(raw), old) {
		t.Fatal("read exposes key")
	}
	// Revoking write access must deny even cached secret-bearing success replay.
	if _, err = db.Exec(`UPDATE agent_management_keys SET scopes='["ops:read","keys:read"]' WHERE token_hash=?`, agentKeyDigest(token)); err != nil {
		t.Fatal(err)
	}
	agentMCPTestCode(t, call(token, "admin_keys_rotate_execute", rotateArgs), "insufficient_scope")
}
