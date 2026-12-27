package main

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func resetSchedulerStateForTest(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		upstreamSchedulerRegistry.Lock()
		clear(upstreamSchedulerRegistry.states)
		upstreamSchedulerRegistry.stateCount.Store(0)
		upstreamSchedulerRegistry.Unlock()
		upstreamKeyHealth.Lock()
		clear(upstreamKeyHealth.entries)
		upstreamKeyHealthCount.Store(0)
		upstreamKeyHealth.Unlock()
		upHealth.Lock()
		clear(upHealth.fails)
		clear(upHealth.until)
		clear(upHealth.failedAt)
		clear(upHealth.cooledAt)
		upHealthCount.Store(0)
		upHealth.Unlock()
	})
}

func TestSchedulerLoadAndLatencyAwareWithinSameTier(t *testing.T) {
	modelsTestDB(t)
	resetSchedulerStateForTest(t)

	fast := &Upstream{Name: "fast", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Priority: 0, Weight: 10, Enabled: true}
	slow := &Upstream{Name: "slow", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Priority: 0, Weight: 10, Enabled: true}
	backup := &Upstream{Name: "backup", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Priority: 1, Weight: 100, Enabled: true}
	for _, up := range []*Upstream{fast, slow, backup} {
		if err := dbInsertUpstream(up); err != nil {
			t.Fatal(err)
		}
	}

	// Seed telemetry: fast has 0 inflight / 50ms latency; slow has 10 inflight / 3000ms latency.
	finishFast := beginUpstreamTelemetry(fast)
	finishFast(50, true)
	finishSlow := beginUpstreamTelemetry(slow)
	finishSlow(3000, true)
	var slowHolders []func(int64, bool)
	for i := 0; i < 10; i++ {
		slowHolders = append(slowHolders, beginUpstreamTelemetry(slow))
	}
	defer func() {
		for _, fn := range slowHolders {
			fn(0, false)
		}
	}()

	counts := map[int64]int{}
	for i := 0; i < 600; i++ {
		picked, err := pickUpstream(FormatOpenAIChat, "m1", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		counts[picked.ID]++
	}
	if counts[backup.ID] != 0 {
		t.Fatalf("priority 1 backup leaked traffic while priority 0 available: %v", counts)
	}
	if counts[fast.ID] <= counts[slow.ID]*5 {
		t.Fatalf("expected fast/idle upstream to heavily out-receive slow/busy upstream: fast=%d slow=%d", counts[fast.ID], counts[slow.ID])
	}
}

func TestSchedulerHalfOpenSingleFlightAndFallback(t *testing.T) {
	modelsTestDB(t)
	resetSchedulerStateForTest(t)

	primary := &Upstream{Name: "primary", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Priority: 0, Weight: 1, Enabled: true}
	backup := &Upstream{Name: "backup", Type: "openai", OpenAIProtocol: "chat", Models: "m1", Priority: 1, Weight: 1, Enabled: true}
	for _, up := range []*Upstream{primary, backup} {
		if err := dbInsertUpstream(up); err != nil {
			t.Fatal(err)
		}
	}

	// Put primary into cooldown, then expire cooldown so it enters half-open state.
	for i := 0; i < 3; i++ {
		healthMarkFailureAt(primary, primary.ID, time.Time{}, time.Time{})
	}
	upHealth.Lock()
	upHealth.until[primary.ID] = time.Now().Add(-time.Second)
	upHealth.Unlock()
	if !primary.isHalfOpen() {
		t.Fatal("expired cooled upstream did not enter half-open state")
	}

	// First concurrent request may pick primary for single probe.
	first, err := pickUpstream(FormatOpenAIChat, "m1", nil, false)
	if err != nil || first.ID != primary.ID {
		t.Fatalf("half-open primary was not eligible for first probe: %+v %v", first, err)
	}
	// While primary has 1 in-flight probe, subsequent requests must spill to backup.
	releaseProbe := beginUpstreamTelemetry(primary)
	for i := 0; i < 20; i++ {
		picked, err := pickUpstream(FormatOpenAIChat, "m1", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if picked.ID != backup.ID {
			t.Fatalf("concurrent request joined busy half-open primary instead of backup: %d", picked.ID)
		}
	}

	// When no other upstream exists, the busy half-open upstream still serves as fallback.
	onlyPicked, err := pickUpstream(FormatOpenAIChat, "m1", map[int64]bool{backup.ID: true}, false)
	if err != nil || onlyPicked.ID != primary.ID {
		t.Fatalf("single half-open upstream rejected fallback request: %+v %v", onlyPicked, err)
	}
	releaseProbe(40, true)
}

func TestSchedulerCohortSafeBackoffAndStaleSuccessGuard(t *testing.T) {
	modelsTestDB(t)
	resetSchedulerStateForTest(t)

	up := &Upstream{
		Name: "single", Type: "openai", OpenAIProtocol: "chat", Models: "m1",
		Weight: 1, Enabled: true, CooldownThreshold: 2, CooldownSeconds: 30, CooldownMaxSeconds: 600,
	}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}

	// Cohort of concurrent requests started before cooldown began.
	startedBeforeCooldown := time.Now()
	healthMarkFailureAt(up, up.ID, time.Time{}, startedBeforeCooldown)
	healthMarkFailureAt(up, up.ID, time.Time{}, startedBeforeCooldown)
	failsAtCool := healthFails(up.ID)
	if failsAtCool != 2 || healthAvailable(up.ID) {
		t.Fatalf("expected cooldown at threshold 2, got fails=%d avail=%v", failsAtCool, healthAvailable(up.ID))
	}
	upHealth.Lock()
	firstUntil := upHealth.until[up.ID]
	upHealth.Unlock()

	// 10 more failures from the same pre-cooldown cohort must not compound backoff.
	for i := 0; i < 10; i++ {
		healthMarkFailureAt(up, up.ID, time.Time{}, startedBeforeCooldown)
	}
	upHealth.Lock()
	afterCohortFails := upHealth.fails[up.ID]
	afterCohortUntil := upHealth.until[up.ID]
	upHealth.Unlock()
	if afterCohortFails != failsAtCool || !afterCohortUntil.Equal(firstUntil) {
		t.Fatalf("cohort failures exploded backoff: fails %d->%d until %v->%v", failsAtCool, afterCohortFails, firstUntil, afterCohortUntil)
	}

	// Stale success started before the failure must not clear cooldown.
	healthMarkSuccessAt(up.ID, startedBeforeCooldown.Add(-time.Second))
	if healthAvailable(up.ID) || healthFails(up.ID) != failsAtCool {
		t.Fatal("stale success erased newer single-key upstream cooldown")
	}

	// Single-key OpenAI upstream must honor Retry-After header during relay.
	healthMarkSuccess(up.ID)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	up.BaseURL = srv.URL
	up.CooldownThreshold = 1
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	_, _, _ = doRelay(c, up, fixtureTask(t, FormatOpenAIChat, false))
	upHealth.Lock()
	rem := time.Until(upHealth.until[up.ID])
	upHealth.Unlock()
	if rem < 100*time.Second {
		t.Fatalf("single-key OpenAI upstream ignored Retry-After: remaining=%s", rem)
	}
}

func TestSchedulerMultiKeyRendezvousAndHealthyAffinityPreservation(t *testing.T) {
	modelsTestDB(t)
	resetSchedulerStateForTest(t)

	primary := &Upstream{
		Name: "primary-pool", Type: "openai", OpenAIProtocol: "chat", Models: "m1",
		Priority: 0, Weight: 1, Enabled: true,
		APIKeys: []UpstreamCredential{
			{ID: "k1", APIKey: "secret-1", MaxConcurrency: 1},
			{ID: "k2", APIKey: "secret-2", MaxConcurrency: 1},
			{ID: "k3", APIKey: "secret-3", MaxConcurrency: 1},
		},
	}
	backup := &Upstream{
		Name: "backup-single", Type: "openai", OpenAIProtocol: "chat", Models: "m1",
		Priority: 1, Weight: 1, Enabled: true,
	}
	for _, up := range []*Upstream{primary, backup} {
		if err := dbInsertUpstream(up); err != nil {
			t.Fatal(err)
		}
	}

	// Deterministic HRW selection before persistence.
	var choices []*Upstream
	for _, k := range primary.APIKeys {
		choices = append(choices, primary.withAPIKey(k))
	}
	firstPick := selectWeightedCredential(primary.ID, "conv-xyz", choices)
	for i := 0; i < 20; i++ {
		again := selectWeightedCredential(primary.ID, "conv-xyz", choices)
		if again.selectedKeyID != firstPick.selectedKeyID {
			t.Fatalf("HRW selection was not deterministic: %s vs %s", firstPick.selectedKeyID, again.selectedKeyID)
		}
	}

	// Bind session to primary/k1.
	const skey = "key:1:sid:preserve-test"
	affinitySet(skey, primary.ID)
	k1 := primary.withAPIKey(primary.APIKeys[0])
	keyAffinitySet(skey, k1)

	// Temporary key saturation overflows to another key WITHOUT overwriting k1 affinity.
	relK1, err := k1.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	overflow, err := pickSessionUpstream(FormatOpenAIChat, "m1", skey, map[int64]bool{}, map[string]bool{}, false, nil)
	if err != nil || overflow.ID != primary.ID || overflow.selectedKeyID == "k1" {
		t.Fatalf("expected overflow within primary pool, got %+v %v", overflow, err)
	}
	if got := keyAffinityGet(skey, primary.ID); got != "k1" {
		t.Fatalf("temporary key saturation overwrote healthy affinity binding: got %q, want k1", got)
	}

	// Temporary full-supplier saturation overflows to backup WITHOUT overwriting primary affinity.
	k2 := primary.withAPIKey(primary.APIKeys[1])
	k3 := primary.withAPIKey(primary.APIKeys[2])
	relK2, err := k2.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	relK3, err := k3.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	supOverflow, err := pickSessionUpstream(FormatOpenAIChat, "m1", skey, map[int64]bool{}, map[string]bool{}, false, nil)
	if err != nil || supOverflow.ID != backup.ID {
		t.Fatalf("expected overflow to backup supplier, got %+v %v", supOverflow, err)
	}
	if got, ok := affinityGet(skey); !ok || got != primary.ID {
		t.Fatalf("temporary supplier saturation overwrote healthy affinity binding: got %d (%v), want %d", got, ok, primary.ID)
	}
	relK1()
	relK2()
	relK3()

	// Real cooldown failure MUST rebind affinity to backup.
	for _, k := range primary.APIKeys {
		primary.withAPIKey(k).markRelayFailure(429, time.Now().Add(time.Minute))
	}
	rebound, err := pickSessionUpstream(FormatOpenAIChat, "m1", skey, map[int64]bool{}, map[string]bool{}, false, nil)
	if err != nil || rebound.ID != backup.ID {
		t.Fatalf("expected rebind to backup after all keys cooled, got %+v %v", rebound, err)
	}
	if got, ok := affinityGet(skey); !ok || got != backup.ID {
		t.Fatalf("real cooldown failure did not rebind affinity: got %d (%v), want %d", got, ok, backup.ID)
	}
}

func TestSchedulerMultiHopLocalCapacityReroute(t *testing.T) {
	modelsTestDB(t)
	resetSchedulerStateForTest(t)

	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	up := &Upstream{
		Name: "pool3", Type: "openai", OpenAIProtocol: "chat", BaseURL: srv.URL, Models: "m1",
		Weight: 1, Enabled: true,
		APIKeys: []UpstreamCredential{
			{ID: "k1", APIKey: "s1", MaxConcurrency: 1},
			{ID: "k2", APIKey: "s2", MaxConcurrency: 1},
			{ID: "k3", APIKey: "s3", MaxConcurrency: 1},
		},
	}
	if err := dbInsertUpstream(up); err != nil {
		t.Fatal(err)
	}
	// Saturate two of the three keys; a request with Retry=0 must still reroute
	// past both local capacity races and reach the remaining free key.
	rel1, err := up.withAPIKey(up.APIKeys[0]).acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer rel1()
	rel2, err := up.withAPIKey(up.APIKeys[1]).acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()

	ak := &ApiKey{Name: "caller", Key: "sk-reroute", Enabled: true, Models: "m1"}
	if err := dbInsertKey(ak); err != nil {
		t.Fatal(err)
	}
	oldSettings := getSettings()
	settingsMu.Lock()
	settingsCache.Retry = 0
	settingsMu.Unlock()
	t.Cleanup(func() {
		settingsMu.Lock()
		settingsCache = oldSettings
		settingsMu.Unlock()
	})

	r := gin.New()
	r.POST("/v1/chat/completions", func(c *gin.Context) { c.Set("apiKey", *ak) }, relayHandler(FormatOpenAIChat, false))

	var wg sync.WaitGroup
	// Run concurrent calls hitting the same pool; at least the free key succeeds.
	okCount := atomic.Int32{}
	capCount := atomic.Int32{}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("X-Session-Id", fmt.Sprintf("reroute-%d", idx))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			switch w.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusTooManyRequests:
				capCount.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", w.Code, w.Body.String())
			}
		}(i)
	}
	wg.Wait()
	if okCount.Load() == 0 || served.Load() == 0 {
		t.Fatalf("expected requests to succeed via local capacity reroute: ok=%d cap=%d served=%d", okCount.Load(), capCount.Load(), served.Load())
	}

	// Sequential check with 3 keys where Retry=0 and 2 saturated -> must return 200 every time.
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("X-Session-Id", fmt.Sprintf("seq-%d", i))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("sequential reroute %d failed: %d %s", i, w.Code, w.Body.String())
		}
	}
	// Sanity check math import isn't dropped if we verify rendezvous uniformity lightly.
	if math.IsNaN(rendezvousHashUnit(up.ID, "k1", "s")) {
		t.Fatal("rendezvousHashUnit returned NaN")
	}
}
