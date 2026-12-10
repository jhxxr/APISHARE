package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"apishare/internal/cliproxy"
)

func TestCodexCredentialDuplicateIdentity(t *testing.T) {
	token := func(claims string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".fixture"
	}
	for _, tt := range []struct {
		name          string
		old, incoming map[string]any
		duplicate     bool
	}{
		{"different team members", map[string]any{"account_id": "team-a", "email": "one@example.invalid"}, map[string]any{"account_id": "team-a", "email": "two@example.invalid"}, false},
		{"same member", map[string]any{"account_id": "team-a", "email": "one@example.invalid"}, map[string]any{"account_id": "team-a", "email": " ONE@example.invalid "}, true},
		{"different workspaces", map[string]any{"account_id": "team-a", "email": "one@example.invalid"}, map[string]any{"account_id": "team-b", "email": "one@example.invalid"}, false},
		{"shared id alone is not a user", map[string]any{"account_id": "team-a"}, map[string]any{"account_id": "team-a"}, false},
		{"different user ids", map[string]any{"account_id": "team-a", "user_id": "user-a"}, map[string]any{"account_id": "team-a", "user_id": "user-b"}, false},
		{"same user id", map[string]any{"account_id": "team-a", "user_id": "user-a"}, map[string]any{"account_id": "team-a", "user_id": "user-a"}, true},
		{"JWT members", map[string]any{"account_id": "team-a", "id_token": token(`{"sub":"user-a"}`)}, map[string]any{"account_id": "team-a", "id_token": token(`{"sub":"user-b"}`)}, false},
		{"JWT email matches metadata", map[string]any{"account_id": "team-a", "email": "one@example.invalid"}, map[string]any{"account_id": "team-a", "id_token": token(`{"sub":"user-a","email":"one@example.invalid"}`)}, true},
		{"nested auth claims", map[string]any{"account_id": "team-a", "user_id": "user-a"}, map[string]any{"access_token": token(`{"sub":"auth-subject","https://api.openai.com/auth":{"chatgpt_account_id":"team-a","chatgpt_user_id":"user-a"}}`)}, true},
		{"nested profile email", map[string]any{"account_id": "team-a", "email": "one@example.invalid"}, map[string]any{"account_id": "team-a", "access_token": token(`{"https://api.openai.com/profile":{"email":"one@example.invalid"}}`)}, true},
		{"malformed token", map[string]any{"account_id": "team-a", "id_token": "not-a-jwt"}, map[string]any{"account_id": "team-a", "id_token": "e30.invalid.fixture"}, false},
		{"email without workspace", map[string]any{"email": "one@example.invalid"}, map[string]any{"email": "one@example.invalid"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager, err := cliproxy.NewManager(t.TempDir(), 18317)
			if err != nil {
				t.Fatal(err)
			}
			tt.old["type"], tt.incoming["type"] = "codex", "codex"
			tt.old["disabled"] = true
			raw, _ := json.Marshal(tt.old)
			if err := manager.SeedCredentials(map[string]json.RawMessage{"old.json": raw}); err != nil {
				t.Fatal(err)
			}
			name, replacing, err := prepareCredentialReplacement(manager, "new.json", tt.incoming, false)
			var duplicate *duplicatePoolCredential
			if tt.duplicate {
				if !errors.As(err, &duplicate) || duplicate.Name != "old.json" {
					t.Fatalf("expected duplicate confirmation, got %q %v %v", name, replacing, err)
				}
				name, replacing, err = prepareCredentialReplacement(manager, "new.json", tt.incoming, true)
				if err != nil || !replacing || name != "old.json" || tt.incoming["disabled"] != true {
					t.Fatalf("replacement lost settings: %q %v %v", name, replacing, err)
				}
			} else {
				if err != nil || replacing || name != "new.json" {
					t.Fatalf("distinct credentials merged: %q %v %v", name, replacing, err)
				}
				if _, _, err = prepareCredentialReplacement(manager, "old.json", tt.incoming, true); err == nil && tt.old["email"] != tt.incoming["email"] {
					t.Fatal("different member overwrote same filename")
				}
			}
		})
	}
}

func TestPoolBackgroundImportCodexTeamMembers(t *testing.T) {
	router := testProxyAdminRouter(t)
	withTestCLIProxyPools(t)
	id, manager := jobTestPool(t, router, "team imports")
	defer stopPoolJobs()
	body := `{"action":"import","items":[{"name":"one.json","credential":{"type":"codex","account_id":"shared-team","email":"one@example.invalid","access_token":"one-token"}},{"name":"two.json","credential":{"type":"codex","account_id":"shared-team","email":"two@example.invalid","access_token":"two-token"}},{"name":"two-again.json","credential":{"type":"codex","account_id":"shared-team","email":"two@example.invalid","access_token":"updated-token"}}]}`
	result := proxyAdminRequest(router, "POST", fmt.Sprintf("upstreams/%d/cliproxy/jobs", id), body, true)
	var job poolJob
	if result.Code != 202 || json.Unmarshal(result.Body.Bytes(), &job) != nil {
		t.Fatalf("create import job: %d %s", result.Code, result.Body.String())
	}
	job = waitPoolJob(t, job.ID, func(job poolJob) bool { return job.Status == "needs_confirmation" })
	if len(job.Items) != 3 || job.Items[0].Status != "ok" || job.Items[1].Status != "ok" || job.Items[2].Status != "confirmation" || job.Items[2].ExistingName != "two.json" {
		t.Fatalf("incorrect team import results: %+v", job)
	}
	files, err := manager.ReadCredentials()
	if err != nil || len(files) != 2 || !strings.Contains(string(files["two.json"]), "two-token") {
		t.Fatalf("unconfirmed background import changed credentials: count=%d err=%v", len(files), err)
	}
}

func TestPoolImportCodexTeamMembers(t *testing.T) {
	router := testProxyAdminRouter(t)
	withTestCLIProxyPools(t)
	w := proxyAdminRequest(router, "POST", "upstreams", `{"name":"team pool","type":"cliproxy"}`, true)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var saved struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("upstreams/%d/cliproxy/credentials/import", saved.ID)
	for _, member := range []string{"one", "two"} {
		body := fmt.Sprintf(`{"name":"%s.json","credential":{"type":"codex","account_id":"shared-team","email":"%s@example.invalid","access_token":"%s-token"}}`, member, member, member)
		if w = proxyAdminRequest(router, "POST", path, body, true); w.Code != 200 {
			t.Fatalf("import %s: %d %s", member, w.Code, w.Body.String())
		}
	}
	manager, _ := cliProxyPool(saved.ID)
	files, err := manager.ReadCredentials()
	if err != nil || len(files) != 2 || !strings.Contains(string(files["one.json"]), "one-token") || !strings.Contains(string(files["two.json"]), "two-token") {
		t.Fatalf("team members not retained separately: names=%d err=%v", len(files), err)
	}
	body := `{"name":"renamed.json","credential":{"type":"codex","account_id":"shared-team","email":"two@example.invalid","access_token":"new-token"}}`
	if w = proxyAdminRequest(router, "POST", path, body, true); w.Code != 409 || !strings.Contains(w.Body.String(), `"existing_name":"two.json"`) {
		t.Fatalf("wrong duplicate target: %d %s", w.Code, w.Body.String())
	}
	body = `{"name":"one.json","replace":true,"credential":{"type":"codex","account_id":"shared-team","email":"two@example.invalid","access_token":"new-token"}}`
	if w = proxyAdminRequest(router, "POST", path, body, true); w.Code != 400 {
		t.Fatalf("same filename overwrote other member: %d %s", w.Code, w.Body.String())
	}
}
