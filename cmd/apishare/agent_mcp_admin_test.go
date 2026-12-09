package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestAgentMCPAdminRecursiveValidation(t *testing.T) {
	min, max := int64(0), int64(100)
	item := agentMCPProperty{Type: "object", Properties: map[string]agentMCPProperty{
		"enabled": {Type: "boolean"}, "amount": {Type: "number", Minimum: &min, Maximum: &max}, "id": agentMCPInt(1, 9223372036854775807, nil), "label": {Type: "string", Nullable: true, Enum: []string{"a"}},
	}, Required: []string{"enabled", "amount", "id"}}
	tool := agentMCPTool{InputSchema: agentMCPSchema{Type: "object", Properties: map[string]agentMCPProperty{"items": {Type: "array", Items: &item, MinItems: 1, MaxItems: 2}}, Required: []string{"items"}}}
	good := `{"items":[{"enabled":true,"amount":1.25,"id":9223372036854775807,"label":null}]}`
	args, ok := agentMCPValidate(tool, []byte(good))
	if !ok {
		t.Fatal("valid recursive arguments rejected")
	}
	entry := args["items"].([]any)[0].(map[string]any)
	if entry["id"] != int64(9223372036854775807) || entry["amount"] != 1.25 || entry["enabled"] != true || entry["label"] != nil {
		t.Fatalf("type/precision changed: %#v", entry)
	}
	bad := []string{
		`{"items":null}`, `{"items":[]}`, `{"items":[null]}`, `{"items":[{}, {}, {}]}`,
		strings.Replace(good, `"enabled":true`, `"enabled":"true"`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":null`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":100.000000000000000001`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":1e309`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":1e-999999999`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":1e+999999999`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":1e-309`, 1),
		strings.Replace(good, `"amount":1.25`, `"amount":"2"`, 1),
		strings.Replace(good, `"id":9223372036854775807`, `"id":9223372036854775808`, 1),
		strings.Replace(good, `"id":9223372036854775807`, `"id":1.0`, 1),
		strings.Replace(good, `"label":null`, `"label":"b"`, 1),
		strings.Replace(good, `"enabled":true`, `"enabled":true,"hidden":{"api_key":"x"}`, 1),
		strings.Replace(good, `"enabled":true`, `"enabled":true,"enabled":false`, 1),
	}
	for _, raw := range bad {
		if _, ok := agentMCPValidate(tool, []byte(raw)); ok {
			t.Errorf("accepted invalid arguments: %s", raw)
		}
	}
	schema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var public map[string]any
	if err = json.Unmarshal(schema, &public); err != nil {
		t.Fatal(err)
	}
	props := public["properties"].(map[string]any)
	list := props["items"].(map[string]any)
	nested := list["items"].(map[string]any)
	if nested["additionalProperties"] != false || list["maxItems"] != float64(2) {
		t.Fatalf("not bounded/closed: %s", schema)
	}
	label := nested["properties"].(map[string]any)["label"].(map[string]any)
	if !reflect.DeepEqual(label["type"], []any{"string", "null"}) || !reflect.DeepEqual(label["enum"], []any{"a", nil}) {
		t.Fatalf("nullable schema disagrees: %s", schema)
	}
	// Nullable schema encoding must not round int64 bounds via float64.
	nullableID := agentMCPInt(1, 9223372036854775807, nil)
	nullableID.Nullable = true
	encodedID, err := json.Marshal(nullableID)
	if err != nil || !bytes.Contains(encodedID, []byte(`"maximum":9223372036854775807`)) {
		t.Fatalf("nullable integer schema lost precision: %s %v", encodedID, err)
	}
	// JSON nesting is bounded before recursive schema validation too.
	if agentMCPUniqueJSON([]byte(strings.Repeat("[", 100) + "0" + strings.Repeat("]", 100))) {
		t.Fatal("accepted deeply nested JSON")
	}
}

func TestAgentMCPAdminOptInScopesAndDispatch(t *testing.T) {
	r, old, _ := agentMCPTestRouter(t)
	_, admin, err := dbCreateAgentKey("administrator", []string{"upstreams:read", "upstreams:write", "keys:read", "keys:write"})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]int{}
	legacy := 0
	for _, tool := range agentMCPTools {
		names[tool.Name]++
		if names[tool.Name] != 1 {
			t.Fatalf("duplicate tool %s", tool.Name)
		}
		if strings.HasPrefix(tool.Name, "ops_") {
			legacy++
			continue
		}
		if !strings.HasPrefix(tool.Name, "admin_upstreams_") && !strings.HasPrefix(tool.Name, "admin_keys_") {
			t.Fatalf("unexpected admin namespace %s", tool.Name)
		}
		agentMCPTestCode(t, agentMCPTestCall(t, r, old, tool.Name, `{}`), "insufficient_scope")
		if tool.Scope != "upstreams:read" && tool.Scope != "upstreams:write" && tool.Scope != "keys:read" && tool.Scope != "keys:write" {
			t.Fatalf("unexpected admin scope %s", tool.Scope)
		}
	}
	if legacy != 11 {
		t.Fatalf("legacy tools=%d", legacy)
	}
	list := agentMCPTestCall(t, r, admin, "admin_keys_list", `{}`)
	if list.IsError {
		t.Fatalf("admin read failed: %+v", list)
	}
	// Each new scope is separately selectable, not an implied read/write bundle.
	for _, scope := range []string{"upstreams:read", "upstreams:write", "keys:read", "keys:write"} {
		_, normalized, err := normalizeAgentKeyInput("least privilege", []string{scope})
		if err != nil || len(normalized) != 2 || !agentMCPHasScope(normalized, scope) || !agentMCPHasScope(normalized, "ops:read") {
			t.Fatalf("scope %q = %v %v", scope, normalized, err)
		}
	}
}

func TestAgentMCPAdminPrepareQuotaAndSecretBinding(t *testing.T) {
	r, _, _ := agentMCPTestRouter(t)
	agentMCPAdminPrepareQuota.Lock()
	oldStart, oldCount, oldKeys := agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys
	agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = time.Time{}, 0, nil
	agentMCPAdminPrepareQuota.Unlock()
	t.Cleanup(func() {
		agentMCPAdminPrepareQuota.Lock()
		agentMCPAdminPrepareQuota.start, agentMCPAdminPrepareQuota.count, agentMCPAdminPrepareQuota.keys = oldStart, oldCount, oldKeys
		agentMCPAdminPrepareQuota.Unlock()
	})
	_, token, err := dbCreateAgentKey("key creator", []string{"keys:write"})
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for i := 0; i < 6; i++ {
		result := agentMCPTestCall(t, r, token, "admin_keys_create_prepare", `{"name":"new inference key"}`)
		if result.IsError {
			t.Fatalf("prepare %d: %+v", i, result)
		}
		if i == 0 {
			first = result.StructuredContent["preparation_id"].(string)
		}
	}
	limited := agentMCPTestCall(t, r, token, "admin_keys_create_prepare", `{"name":"another key"}`)
	agentMCPTestCode(t, limited, "preparation_rate_limited")
	if limited.StructuredContent["retry_after_seconds"] != float64(60) {
		t.Fatalf("missing retry delay %+v", limited)
	}
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM api_keys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("prepare mutated inference keys count=%d %v", count, err)
	}
	agentMCPPreparations.Lock()
	p := agentMCPPreparations.entries[first]
	if p.AdminPlan == nil || p.AdminPlan.Revision == "" {
		t.Fatal("missing revision binding")
	}
	agentMCPPreparations.Unlock()
}

func TestAgentMCPAdminAtomicClaimAndTerminalCache(t *testing.T) {
	_, _, _ = agentMCPTestRouter(t)
	actor, token, err := dbCreateAgentKey("writer", []string{"keys:write"})
	if err != nil {
		t.Fatal(err)
	}
	makeContext := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/mcp", nil)
		c.Request.Header.Set("Authorization", "Bearer "+token)
		c.Set("agentKey", actor)
		return c
	}
	tool, ok := agentMCPFindTool("admin_keys_delete_execute")
	if !ok {
		t.Fatal("missing delete tool")
	}
	id, key := "framework-admin-claim", "framework-admin-key-00001"
	// Invalid action/arguments are deliberately terminal, letting this test isolate claim
	// semantics from domain mutations. Only one caller can become its executor.
	tool.Name = "admin_keys_unknown_execute"
	p := &agentMCPPreparation{ActorID: actor.ID, ActorDigest: agentKeyDigest(token), Action: "admin_keys_unknown", Params: map[string]any{}, ParamsHash: agentMCPHash(map[string]any{}), Expires: time.Now().Add(time.Minute), State: "prepared", AdminPlan: &agentMCPAdminPlan{Revision: "resource-revision"}}
	agentMCPPreparations.Lock()
	agentMCPPreparations.entries[id] = p
	agentMCPPreparations.Unlock()
	args := map[string]any{"preparation_id": id, "idempotency_key": key}
	var wg sync.WaitGroup
	results := make(chan agentMCPResult, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- agentMCPAdminExecute(makeContext(), tool, args) }()
	}
	wg.Wait()
	close(results)
	for result := range results {
		code := result.StructuredContent["code"]
		if code != "invalid_arguments" && code != "execution_in_progress" {
			t.Fatalf("bad concurrent result %+v", result)
		}
	}
	agentMCPTestCode(t, agentMCPAdminExecute(makeContext(), tool, args), "invalid_arguments")
	agentMCPTestCode(t, agentMCPAdminExecute(makeContext(), tool, map[string]any{"preparation_id": id, "idempotency_key": "different-admin-key-00001"}), "idempotency_conflict")
	agentMCPPreparations.Lock()
	defer agentMCPPreparations.Unlock()
	if p.State != "done" || p.Key != key || p.Params != nil || len(agentMCPPreparations.keys) != 1 {
		t.Fatal("claim not retained or sensitive params retained")
	}
}

func TestAgentMCPAdminAuditDoesNotLogSecrets(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	agentMCPAdminAudit(42, "admin_keys_create", agentMCPResultData(map[string]any{"ok": true, "new_key": "sk-private-generated-secret", "api_key": "upstream-secret"}, false))
	agentMCPAdminAudit(42, "malicious\nnew_key=secret", agentMCPFailure("invalid_arguments"))
	agentMCPAdminAudit(42, "admin_keys_create", agentMCPResultData(map[string]any{"code": "attacker\nsecret", "new_key": "sk-private-generated-secret"}, true))
	text := output.String()
	for _, bad := range []string{"sk-private", "upstream-secret", "malicious", "attacker", "new_key="} {
		if strings.Contains(text, bad) {
			t.Fatalf("audit leaked %q: %s", bad, text)
		}
	}
	if !strings.Contains(text, "actor_id=42") || !strings.Contains(text, "action=admin_keys_create") || !strings.Contains(text, "result=invalid_arguments") {
		t.Fatalf("missing controlled audit: %s", text)
	}
}
