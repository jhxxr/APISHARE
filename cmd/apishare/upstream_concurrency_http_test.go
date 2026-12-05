package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"apishare/internal/cliproxy"
)

func TestUpstreamConcurrencyAudioAndRealtimeHTTP429(t *testing.T) {
	key, router := realtimeTestGateway(t)
	up := realtimeTestUpstream(t, "http://never-called.invalid")
	up.MaxConcurrency = 1
	if err := dbUpdateUpstream(up); err != nil {
		t.Fatal(err)
	}
	release, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, path := range []string{"/v1/audio/speech", "/v1/realtime?model=voice-alias"} {
		method := http.MethodPost
		if strings.Contains(path, "/realtime") {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"voice-alias","input":"hi"}`))
		req.Header.Set("Authorization", "Bearer "+key.Key)
		req.Header.Set("Content-Type", "application/json")
		if method == http.MethodGet {
			req.Header.Set("Upgrade", "websocket")
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != 429 || response.Header().Get("X-APISHARE-RateLimit-Source") != "upstream-concurrency" || response.Header().Get("Retry-After") != "1" {
			t.Fatalf("%s capacity response = %d %v %s", path, response.Code, response.Header(), response.Body)
		}
	}
	if healthFails(up.ID) != 0 || !up.cooldownUntil().IsZero() {
		t.Fatal("local audio/Realtime rejection cooled the upstream")
	}
}

func TestUpstreamConcurrencyCLIProxyAccountProbe(t *testing.T) {
	router := testProxyAdminRouter(t)
	withTestCLIProxyPools(t)
	root := t.TempDir()
	port, err := freeCLIProxyPort()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := cliproxy.NewManager(root, port)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SeedCredentials(map[string]json.RawMessage{
		"safe.json": json.RawMessage(`{"type":"codex","email":"safe@example.invalid","access_token":"not-sent","disabled":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	base, key := manager.Connection()
	up := &Upstream{Type: "cliproxy", BaseURL: base, APIKey: key, Enabled: true, Weight: 1, MaxConcurrency: 1}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cliproxy_pools(upstream_id,data_dir,proxy_id) VALUES(?,?,0)`, up.ID, root); err != nil {
		t.Fatal(err)
	}
	cliProxyPools.Lock()
	cliProxyPools.items[up.ID] = manager
	cliProxyPools.Unlock()
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	release, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	response := proxyAdminRequest(router, "POST", fmt.Sprintf("upstreams/%d/cliproxy/credentials/test", up.ID), `{"name":"safe.json","model":"test-model"}`, true)
	if response.Code != 429 || response.Header().Get("X-APISHARE-RateLimit-Source") != "upstream-concurrency" {
		t.Fatalf("account inference probe bypassed supplier cap: %d %s", response.Code, response.Body)
	}
	if healthFails(up.ID) != 0 || !up.cooldownUntil().IsZero() {
		t.Fatal("local account probe rejection changed health")
	}
}
