package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
)

func concurrencyActive(key upstreamConcurrencyKey) int64 {
	upstreamConcurrencyRegistry.RLock()
	defer upstreamConcurrencyRegistry.RUnlock()
	if state := upstreamConcurrencyRegistry.states[key]; state != nil {
		return state.active.Load()
	}
	return 0
}

func TestUpstreamConcurrencyLegacyMigration(t *testing.T) {
	previous := db
	legacy, err := sql.Open("sqlite", "file:"+filepathToSlash(filepath.Join(t.TempDir(), "legacy-concurrency.db")))
	if err != nil {
		t.Fatal(err)
	}
	legacy.SetMaxOpenConns(1)
	db = legacy
	defer func() { db = previous; legacy.Close() }()
	_, err = db.Exec(`CREATE TABLE upstreams (
		id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT '', type TEXT NOT NULL DEFAULT 'openai',
		base_url TEXT NOT NULL DEFAULT '', api_key TEXT NOT NULL DEFAULT '', api_keys TEXT NOT NULL DEFAULT '[]',
		weight INTEGER NOT NULL DEFAULT 1, models TEXT NOT NULL DEFAULT '', model_map TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL DEFAULT '');
		INSERT INTO upstreams(id,name,api_keys) VALUES(1,'legacy','[{"id":"a","api_key":"legacy-secret"}]')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatal(err)
	}
	if err := migrate(); err != nil {
		t.Fatalf("migration not idempotent: %v", err)
	}
	var column, limit int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('upstreams') WHERE name='max_concurrency'`).Scan(&column); err != nil || column != 1 {
		t.Fatalf("missing migrated column: %d / %v", column, err)
	}
	if err := db.QueryRow(`SELECT max_concurrency FROM upstreams WHERE id=1`).Scan(&limit); err != nil || limit != 0 {
		t.Fatalf("SQL default = %d / %v", limit, err)
	}
	up, err := dbGetUpstream(1)
	if err != nil || up.MaxConcurrency != 0 || len(up.APIKeys) != 1 || up.APIKeys[0].MaxConcurrency != 0 {
		t.Fatalf("legacy defaults = %+v / %v", up, err)
	}
	if err := settingsSet("session_secret", "legacy-concurrency-secret"); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	registerAdmin(router)
	response := proxyAdminRequest(router, "GET", "upstreams", "", true)
	var views []map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &views); err != nil || response.Code != 200 || len(views) != 1 {
		t.Fatalf("GET legacy upstreams: %s / %v", response.Body, err)
	}
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal(views[0]["api_keys"], &keys); err != nil || len(keys) != 1 {
		t.Fatalf("legacy credential views: %s / %v", views[0]["api_keys"], err)
	}
	if string(views[0]["max_concurrency"]) != "0" || string(keys[0]["max_concurrency"]) != "0" {
		t.Fatalf("API must expose explicit zero defaults: %s", response.Body)
	}
}

func TestUpstreamConcurrencyConcurrentRegistryAndSnapshots(t *testing.T) {
	modelsTestDB(t)
	up := &Upstream{ID: 72001, MaxConcurrency: 4, APIKeys: []UpstreamCredential{{ID: "a", MaxConcurrency: 2}, {ID: "b", MaxConcurrency: 2}}}
	var group sync.WaitGroup
	var admitted atomic.Int64
	for worker := 0; worker < 32; worker++ {
		group.Add(1)
		go func(worker int) {
			defer group.Done()
			for i := 0; i < 200; i++ {
				// Repeated value copies share the backing APIKeys array exactly as
				// routing snapshots do; neither capacity checks nor admission writes it.
				copy := *up
				selected := copy.withAPIKey(copy.APIKeys[worker%2])
				_ = selected.keyAtCapacity()
				_ = copy.concurrencyAtCapacity("")
				release, err := selected.acquireConcurrency()
				if errors.Is(err, errUpstreamAtCapacity) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				admitted.Add(1)
				if n := concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}); n < 1 || n > 4 {
					t.Errorf("supplier count outside cap: %d", n)
				}
				if n := concurrencyActive(upstreamConcurrencyKey{db, up.ID, selected.selectedKeyID}); n < 1 || n > 2 {
					t.Errorf("key count outside cap: %d", n)
				}
				runtime.Gosched()
				release()
				release()
			}
		}(worker)
	}
	group.Wait()
	if admitted.Load() == 0 {
		t.Fatal("no requests admitted")
	}
	upstreamConcurrencyRegistry.RLock()
	defer upstreamConcurrencyRegistry.RUnlock()
	for key, state := range upstreamConcurrencyRegistry.states {
		if key.database == db && key.upstream == up.ID {
			t.Errorf("idle entry not pruned: %+v count=%d", key, state.active.Load())
		}
	}
}

func TestUpstreamConcurrencyEditsRollbackAndCleanup(t *testing.T) {
	modelsTestDB(t)
	up := &Upstream{ID: 72002, MaxConcurrency: 3, APIKeys: []UpstreamCredential{{ID: "a", MaxConcurrency: 3}}}
	selected := up.withAPIKey(up.APIKeys[0])
	key := upstreamConcurrencyKey{database: db, upstream: up.ID}
	first, err := selected.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	second, err := selected.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	selected.MaxConcurrency, selected.selectedKeyConcurrency = 1, 1
	if _, err := selected.acquireConcurrency(); !errors.Is(err, errUpstreamAtCapacity) {
		t.Fatalf("lowering below active count allowed admission: %v", err)
	}
	first()
	first()
	if concurrencyActive(key) != 1 || !selected.upstreamAtCapacity() {
		t.Fatal("double release damaged active count")
	}
	selected.MaxConcurrency = 3
	if _, err := selected.acquireConcurrency(); !errors.Is(err, errUpstreamAtCapacity) || concurrencyActive(key) != 1 {
		t.Fatalf("credential rejection did not roll back supplier: count=%d err=%v", concurrencyActive(key), err)
	}
	selected.MaxConcurrency, selected.selectedKeyConcurrency = 0, 0
	unlimited, err := selected.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	unlimited()
	if concurrencyActive(key) != 1 {
		t.Fatal("setting unlimited reset in-flight leases")
	}
	selected.MaxConcurrency, selected.selectedKeyConcurrency = 1, 1
	if _, err := selected.acquireConcurrency(); !errors.Is(err, errUpstreamAtCapacity) {
		t.Fatal("re-enabling cap lost old lease")
	}
	second()
	second()
	third, err := selected.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	third()
	upstreamConcurrencyRegistry.RLock()
	defer upstreamConcurrencyRegistry.RUnlock()
	if upstreamConcurrencyRegistry.states[key] != nil || upstreamConcurrencyRegistry.states[upstreamConcurrencyKey{db, up.ID, "a"}] != nil {
		t.Fatal("idle entries retained after release")
	}
}

func TestUpstreamConcurrencyUnlimitedAndConcurrentDoubleRelease(t *testing.T) {
	modelsTestDB(t)
	up := &Upstream{ID: 72005}
	key := upstreamConcurrencyKey{database: db, upstream: up.ID}
	unlimited, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	unlimited()
	upstreamConcurrencyRegistry.RLock()
	state := upstreamConcurrencyRegistry.states[key]
	upstreamConcurrencyRegistry.RUnlock()
	if state != nil {
		t.Fatal("unlimited admission created state")
	}
	up.MaxConcurrency = 2
	first, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	second, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	var group sync.WaitGroup
	for i := 0; i < 24; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			first()
		}()
	}
	group.Wait()
	if got := concurrencyActive(key); got != 1 {
		t.Fatalf("concurrent double release damaged another lease: %d", got)
	}
	second()
	if got := concurrencyActive(key); got != 0 {
		t.Fatalf("release produced invalid count: %d", got)
	}
}

func TestUpstreamConcurrencyDatabaseIsolation(t *testing.T) {
	// Equal IDs from different databases must not share any admission state.
	firstDB, secondDB := &sql.DB{}, &sql.DB{}
	firstKey := upstreamConcurrencyKey{database: firstDB, upstream: 1}
	release, ok := acquireUpstreamConcurrency(firstKey, 1)
	if !ok {
		t.Fatal("first acquire failed")
	}
	defer release()
	other, ok := acquireUpstreamConcurrency(upstreamConcurrencyKey{database: secondDB, upstream: 1}, 1)
	if !ok {
		t.Fatal("one DB saturated another DB")
	}
	other()
	if !upstreamConcurrencyAtCapacity(firstKey, 1) {
		t.Fatal("other DB release damaged first DB")
	}
}

func TestUpstreamConcurrencySessionSkipsSaturatedCredentials(t *testing.T) {
	modelsTestDB(t)
	up := &Upstream{Type: "openai", OpenAIProtocol: "chat", Models: "capacity-model", Weight: 1, Enabled: true,
		APIKeys: []UpstreamCredential{{ID: "a", APIKey: "secret-a", MaxConcurrency: 1}, {ID: "b", APIKey: "secret-b", MaxConcurrency: 1}}}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	a := up.withAPIKey(up.APIKeys[0])
	releaseA, err := a.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseA()
	const session = "capacity-session"
	affinitySet(session, up.ID)
	keyAffinitySet(session, a)
	if selected := up.selectAPIKey(session, "capacity-model", nil); selected == nil || selected.selectedKeyID != "b" {
		t.Fatalf("selectAPIKey did not skip saturated sticky credential: %+v", selected)
	}
	tried, triedKeys := map[int64]bool{}, map[string]bool{}
	selected, err := pickSessionUpstream(FormatOpenAIChat, "capacity-model", session, tried, triedKeys, true, nil)
	if err != nil || selected.selectedKeyID != "b" || !triedKeys[selected.triedKey()] {
		t.Fatalf("session selected saturated key or failed to mark tried: %+v / %v", selected, err)
	}
	if again, _ := pickSessionUpstream(FormatOpenAIChat, "capacity-model", session, tried, triedKeys, true, nil); again != nil {
		t.Fatalf("tried credential was selected again: %+v", again)
	}
	releaseB, err := selected.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	if selected := up.selectAPIKey(session, "capacity-model", nil); selected != nil {
		t.Fatalf("all saturated keys still selectable: %+v", selected)
	}
	if _, err := pickSessionUpstream(FormatOpenAIChat, "capacity-model", session, map[int64]bool{}, map[string]bool{}, true, nil); !errors.Is(err, errUpstreamAtCapacity) {
		t.Fatalf("all saturated session error: %v", err)
	}
}

func TestUpstreamConcurrencyLocalRejectionDoesNotCooldown(t *testing.T) {
	modelsTestDB(t)
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		t.Error("local rejection reached the provider")
		w.WriteHeader(500)
	}))
	defer provider.Close()
	for _, pooled := range []bool{false, true} {
		up := fixtureUpstream(FormatOpenAIChat, provider.URL)
		up.ID, up.Enabled, up.Weight, up.Models, up.MaxConcurrency = 72003, true, 1, "alias", 1
		if pooled {
			up.ID++
			up.APIKeys = []UpstreamCredential{{ID: "a", APIKey: "key-a", MaxConcurrency: 1}}
			up = up.withAPIKey(up.APIKeys[0])
		}
		release, err := up.acquireConcurrency()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
			if _, wrote, err := doRelay(c, up, fixtureTask(t, FormatOpenAIChat, false)); wrote || !errors.Is(err, errUpstreamAtCapacity) {
				t.Fatalf("local admission = wrote %v / %v", wrote, err)
			}
		}
		if healthFails(up.ID) != 0 || !up.cooldownUntil().IsZero() || up.keyHealth().failures != 0 || !up.keyHealth().until.IsZero() {
			t.Fatalf("capacity rejection caused cooldown: %+v", up.keyHealth())
		}
		if _, status, err := testUpstreamModel(context.Background(), up, "alias", "hi", 10, false); status != 429 || !errors.Is(err, errUpstreamAtCapacity) {
			t.Fatalf("admin inference bypassed cap: %d / %v", status, err)
		}
		release()
	}
	if requests.Load() != 0 {
		t.Fatal("local rejections sent network requests")
	}
}
