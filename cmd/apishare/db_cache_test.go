package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestReadPoolConcurrentAnalyticsAndWrites(t *testing.T) {
	resetUpstreamHealthForTest()
	dbPath := filepath.Join(t.TempDir(), "readpool.db")
	if err := openDB(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := enableReadDB(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeReadDB()
		_ = db.Close()
	})
	if roDB() == db {
		t.Fatal("expected distinct read-only pool handle")
	}

	up := &Upstream{Name: "up-ro", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Weight: 1, Enabled: true}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	ak := &ApiKey{Name: "key-ro", Key: "sk-ro-pool", Enabled: true, Models: "m1"}
	if err := dbInsertKey(ak); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if err := dbInsertLog(&CallLog{
			KeyID: ak.ID, KeyName: ak.Name, UpstreamID: up.ID, UpstreamName: up.Name,
			Model: "m1", Endpoint: string(FormatOpenAIChat),
			PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.001, Status: 200, LatencyMS: 50, FirstTokenMS: 20, DurationMS: 120,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	ctx := context.Background()

	// Concurrent writers
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				entry := &CallLog{
					KeyID: ak.ID, KeyName: ak.Name, UpstreamID: up.ID, UpstreamName: up.Name,
					Model: "m1", Endpoint: string(FormatOpenAIChat),
					PromptTokens: 120, CompletionTokens: 60, CostUSD: 0.002, Status: 200, LatencyMS: 40, FirstTokenMS: 15, DurationMS: 100,
				}
				if err := dbRecordBilledCall(entry, false); err != nil {
					errCh <- fmt.Errorf("write failed: %w", err)
					return
				}
			}
		}()
	}

	// Concurrent analytics readers
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				var err error
				switch idx % 3 {
				case 0:
					_, err = buildDashboard(ctx, beijingNow())
				case 1:
					_, err = buildUpstreamOverview(ctx, beijingNow())
				case 2:
					_, err = buildModelOverview()
				}
				if err != nil {
					errCh <- fmt.Errorf("reader %d failed: %w", idx, err)
					return
				}
			}
		}(r)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func TestDBCacheCoherentWithRawSQLExec(t *testing.T) {
	gatewayTestDB(t)

	// 1. api_keys
	ak := &ApiKey{Name: "cache-key", Key: "sk-cache-test-1", Enabled: true, QPS: 10, Concurrency: 5, Models: "m1"}
	if err := dbInsertKey(ak); err != nil {
		t.Fatal(err)
	}
	got, err := cachedKeyBySecret(ak.Key)
	if err != nil || !got.allowsModel("m1") || got.allowsModel("m2") {
		t.Fatalf("initial key cache mismatch: %+v %v", got, err)
	}
	// Rollback must NOT invalidate or serve rolled-back state.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE api_keys SET models='m2' WHERE id=?`, ak.ID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	genBeforeRollback := keysCacheGen.Load()
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if keysCacheGen.Load() != genBeforeRollback {
		t.Fatal("rolled-back transaction bumped api_keys cache generation")
	}
	if got, err = cachedKeyBySecret(ak.Key); err != nil || !got.allowsModel("m1") || got.allowsModel("m2") {
		t.Fatalf("rollback corrupted cached key: %+v %v", got, err)
	}
	// Committed raw SQL update must invalidate immediately.
	if _, err := db.Exec(`UPDATE api_keys SET models='m2', enabled=0 WHERE id=?`, ak.ID); err != nil {
		t.Fatal(err)
	}
	if got, err = cachedKeyBySecret(ak.Key); err != nil || got.Enabled || !got.allowsModel("m2") || got.allowsModel("m1") {
		t.Fatalf("raw SQL update to api_keys left stale cache: %+v %v", got, err)
	}

	// 2. outbound_proxies
	res, err := db.Exec(`INSERT INTO outbound_proxies(name,url,enabled,created_at) VALUES('p1','http://127.0.0.1:8081',1,?)`, nowStr())
	if err != nil {
		t.Fatal(err)
	}
	proxyID, _ := res.LastInsertId()
	rec, err := getCachedProxyRecord(proxyID)
	if err != nil || !rec.raw.Enabled {
		t.Fatalf("initial proxy cache mismatch: %+v %v", rec, err)
	}
	if _, err := db.Exec(`UPDATE outbound_proxies SET enabled=0, password='secret' WHERE id=?`, proxyID); err != nil {
		t.Fatal(err)
	}
	rec, err = getCachedProxyRecord(proxyID)
	if err != nil || rec.raw.Enabled || rec.raw.Password != "secret" {
		t.Fatalf("raw SQL update to outbound_proxies left stale cache: %+v %v", rec, err)
	}

	// 3. session_affinity & upstream_key_affinity
	affinitySet("skey-1", 10)
	if id, ok := affinityGet("skey-1"); !ok || id != 10 {
		t.Fatalf("initial session affinity mismatch: %d %v", id, ok)
	}
	if _, err := db.Exec(`UPDATE session_affinity SET upstream_id=20 WHERE skey='skey-1'`); err != nil {
		t.Fatal(err)
	}
	if id, ok := affinityGet("skey-1"); !ok || id != 20 {
		t.Fatalf("raw SQL update to session_affinity left stale cache: %d %v", id, ok)
	}
	keyAffinitySet("skey-1", &Upstream{ID: 20, selectedKeyID: "cred-a"})
	if cid := keyAffinityGet("skey-1", 20); cid != "cred-a" {
		t.Fatalf("initial key affinity mismatch: %q", cid)
	}
	if _, err := db.Exec(`UPDATE upstream_key_affinity SET expires_at=0 WHERE skey='skey-1' AND upstream_id=20`); err != nil {
		t.Fatal(err)
	}
	if cid := keyAffinityGet("skey-1", 20); cid != "" {
		t.Fatalf("raw SQL expiration of upstream_key_affinity left stale cache: %q", cid)
	}

	// 4. user_agent_purge_configs
	if cfg := loadUserAgentPurgeConfig("sub-1"); cfg.Enabled {
		t.Fatal("expected default disabled agent purge config")
	}
	if _, err := db.Exec(`INSERT INTO user_agent_purge_configs(sub,config_json) VALUES('sub-1','{"enabled":true,"mode":"strict","persona_id":"neutral"}')`); err != nil {
		t.Fatal(err)
	}
	if cfg := loadUserAgentPurgeConfig("sub-1"); !cfg.Enabled || cfg.Mode != "strict" {
		t.Fatalf("raw SQL insert to user_agent_purge_configs left stale cache: %+v", cfg)
	}

	// 5. user_request_redaction_configs
	if cfg, err := loadUserRequestRedactionConfig("sub-1"); err != nil || cfg.Enabled {
		t.Fatalf("expected default disabled redaction config: %+v %v", cfg, err)
	}
	if _, err := db.Exec(`INSERT INTO user_request_redaction_configs(sub,enabled,revision) VALUES('sub-1',1,3)`); err != nil {
		t.Fatal(err)
	}
	if cfg, err := loadUserRequestRedactionConfig("sub-1"); err != nil || !cfg.Enabled || cfg.Revision != 3 {
		t.Fatalf("raw SQL insert to user_request_redaction_configs left stale cache: %+v %v", cfg, err)
	}

	// 6. settings (global redaction policy & agent purge policy)
	if pol, err := loadRequestRedactionPolicy(); err != nil || pol.Mode != "off" {
		t.Fatalf("unexpected initial redaction policy: %+v %v", pol, err)
	}
	if _, err := db.Exec(`INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		agentPurgePolicySetting, `{"enabled":true,"revision":2,"pairs":[{"model":"m1","upstream_id":1}]}`); err != nil {
		t.Fatal(err)
	}
	if pol := loadAgentPurgePolicy(); !pol.Enabled || pol.Revision != 2 || len(pol.Pairs) != 1 {
		t.Fatalf("raw SQL update to settings left stale agent purge cache: %+v", pol)
	}
}

func BenchmarkHotPathAuthAffinityAndRouting(b *testing.B) {
	benchmarkPerformanceDB(b)
	res, err := db.Exec(`INSERT INTO outbound_proxies(name,url,enabled,created_at) VALUES('bench','http://127.0.0.1:8081',1,?)`, nowStr())
	if err != nil {
		b.Fatal(err)
	}
	proxyID, _ := res.LastInsertId()
	up := &Upstream{
		Name: "bench-up", Type: "openai", OpenAIProtocol: "chat",
		BaseURL: "https://example.invalid/v1", ProxyID: proxyID, Models: "m1,m2,m3", Weight: 10, Enabled: true,
	}
	if err := dbInsertUpstream(up); err != nil {
		b.Fatal(err)
	}
	ak := &ApiKey{Name: "bench-key", Key: "sk-bench-hot-path", Enabled: true, QPS: 1000, Concurrency: 100, Models: "m1,m2,m3"}
	if err := dbInsertKey(ak); err != nil {
		b.Fatal(err)
	}
	const skey = "key:1:sid:bench-session"
	affinitySet(skey, up.ID)
	// Warm caches.
	if _, err := cachedKeyBySecret(ak.Key); err != nil {
		b.Fatal(err)
	}
	if _, err := getCachedProxyRecord(proxyID); err != nil {
		b.Fatal(err)
	}
	if _, err := resolveRequestRedaction(*ak, "m1"); err != nil {
		b.Fatal(err)
	}
	if _, ok := affinityGet(skey); !ok {
		b.Fatal("expected affinity hit")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key, err := cachedKeyBySecret(ak.Key)
		if err != nil || !key.allowsModel("m1") {
			b.Fatal("auth failed")
		}
		if _, err := resolveRequestRedaction(key, "m1"); err != nil {
			b.Fatal(err)
		}
		if _, err := getCachedProxyRecord(proxyID); err != nil {
			b.Fatal(err)
		}
		tried := map[int64]bool{}
		triedKeys := map[string]bool{}
		if _, err := pickSessionUpstream(FormatOpenAIChat, "m1", skey, tried, triedKeys, false, nil); err != nil {
			b.Fatal(err)
		}
	}
}
