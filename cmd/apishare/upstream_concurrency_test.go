package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func TestUpstreamConcurrencyUnlimitedAndLimits(t *testing.T) {
	up := &Upstream{ID: 70001}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := up.acquireConcurrency()
			if err != nil {
				t.Errorf("unlimited acquisition failed: %v", err)
				return
			}
			release()
		}()
	}
	wg.Wait()

	up.MaxConcurrency = 2
	first, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	second, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.acquireConcurrency(); err != errUpstreamAtCapacity {
		t.Fatalf("third acquisition = %v, want capacity error", err)
	}
	first()
	first() // release is idempotent
	third, err := up.acquireConcurrency()
	if err != nil {
		t.Fatalf("slot was not reusable: %v", err)
	}
	second()
	third()
}

func TestUpstreamCredentialAndCrossConcurrencyLimits(t *testing.T) {
	up := &Upstream{ID: 70002, APIKeys: []UpstreamCredential{{ID: "a", MaxConcurrency: 1}, {ID: "b", MaxConcurrency: 1}}}
	a, b := up.withAPIKey(up.APIKeys[0]), up.withAPIKey(up.APIKeys[1])
	releaseA, err := a.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.acquireConcurrency(); err != errUpstreamAtCapacity {
		t.Fatalf("key A did not saturate: %v", err)
	}
	releaseB, err := b.acquireConcurrency()
	if err != nil {
		t.Fatalf("key A blocked key B: %v", err)
	}
	releaseA()
	releaseB()

	up.MaxConcurrency = 3
	up.APIKeys = []UpstreamCredential{{ID: "a", MaxConcurrency: 5}, {ID: "b", MaxConcurrency: 5}, {ID: "c", MaxConcurrency: 5}, {ID: "d", MaxConcurrency: 5}}
	var releases []func()
	for i := 0; i < 3; i++ {
		release, err := up.withAPIKey(up.APIKeys[i]).acquireConcurrency()
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	if _, err := up.withAPIKey(up.APIKeys[3]).acquireConcurrency(); err != errUpstreamAtCapacity {
		t.Fatalf("supplier limit did not constrain credentials: %v", err)
	}
	for _, release := range releases {
		release()
	}
}

func TestUpstreamConcurrencyLimitEditsPreserveActiveCount(t *testing.T) {
	up := &Upstream{ID: 70003, MaxConcurrency: 3}
	releaseA, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	releaseB, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	up.MaxConcurrency = 1
	if _, err := up.acquireConcurrency(); err != errUpstreamAtCapacity {
		t.Fatalf("lowered limit ignored active requests: %v", err)
	}
	up.MaxConcurrency = 2
	if _, err := up.acquireConcurrency(); err != errUpstreamAtCapacity {
		t.Fatalf("limit edit reset active requests: %v", err)
	}
	releaseA()
	third, err := up.acquireConcurrency()
	if err != nil {
		t.Fatalf("release did not free capacity: %v", err)
	}
	third()
	releaseB()
	releaseB()
	if up.upstreamAtCapacity() {
		t.Fatal("double release left invalid active count")
	}
}

func TestUpstreamConcurrencyRoutingSkipsSaturatedUpstream(t *testing.T) {
	modelsTestDB(t)
	primary := &Upstream{Type: "openai", OpenAIProtocol: "chat", Models: "capacity-model", Weight: 10, Enabled: true, MaxConcurrency: 1}
	backup := &Upstream{Type: "openai", OpenAIProtocol: "chat", Models: "capacity-model", Weight: 1, Enabled: true}
	for _, up := range []*Upstream{primary, backup} {
		if err := dbInsertUpstream(up); err != nil {
			t.Fatal(err)
		}
	}
	release, err := primary.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	selected, err := pickUpstream(FormatOpenAIChat, "capacity-model", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if selected.ID != backup.ID {
		t.Fatalf("selected saturated upstream %d, want backup %d", selected.ID, backup.ID)
	}
}

func TestUpstreamConcurrencyAdminRoundTripAndValidation(t *testing.T) {
	router := testProxyAdminRouter(t)
	created := proxyAdminRequest(router, "POST", "upstreams", `{"name":"limited","type":"openai","base_url":"https://example.invalid","api_key":"secret","max_concurrency":7,"api_keys":[{"id":"a","api_key":"key-a","max_concurrency":2}]}`, true)
	if created.Code != 200 {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	var result struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	up, err := dbGetUpstream(result.ID)
	if err != nil || up.MaxConcurrency != 7 || len(up.APIKeys) != 1 || up.APIKeys[0].MaxConcurrency != 2 {
		t.Fatalf("create roundtrip: %+v / %v", up, err)
	}
	updated := proxyAdminRequest(router, "PATCH", fmt.Sprintf("upstreams/%d", result.ID), `{"max_concurrency":9}`, true)
	if updated.Code != 200 {
		t.Fatalf("patch: %d %s", updated.Code, updated.Body.String())
	}
	up, err = dbGetUpstream(result.ID)
	if err != nil || up.MaxConcurrency != 9 || up.Name != "limited" || up.APIKeys[0].MaxConcurrency != 2 {
		t.Fatalf("PATCH changed unrelated configuration: %+v / %v", up, err)
	}
	duplicate := proxyAdminRequest(router, "POST", fmt.Sprintf("upstreams/%d/duplicate", result.ID), `{}`, true)
	if duplicate.Code != 200 {
		t.Fatalf("duplicate: %d %s", duplicate.Code, duplicate.Body.String())
	}
	var duplicateResult struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(duplicate.Body.Bytes(), &duplicateResult); err != nil {
		t.Fatal(err)
	}
	copy, err := dbGetUpstream(duplicateResult.ID)
	if err != nil || copy.MaxConcurrency != 9 || copy.APIKeys[0].MaxConcurrency != 2 {
		t.Fatalf("duplicate lost limits: %+v / %v", copy, err)
	}
	invalid := proxyAdminRequest(router, "PATCH", fmt.Sprintf("upstreams/%d", result.ID), `{"max_concurrency":-1}`, true)
	if invalid.Code != 400 {
		t.Fatalf("negative limit returned %d: %s", invalid.Code, invalid.Body.String())
	}
}

func TestUpstreamConcurrencyLimitValidation(t *testing.T) {
	for _, n := range []int{-1, 1025} {
		if err := validateUpstreamConcurrency(n); err == nil {
			t.Fatalf("accepted invalid limit %d", n)
		}
	}
	if err := validateUpstreamConcurrency(0); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{-1, 1025} {
		up := &Upstream{APIKeys: []UpstreamCredential{{APIKey: "secret", MaxConcurrency: n}}}
		if err := up.normalizeAPIKeys(nil); err == nil {
			t.Fatalf("accepted invalid credential limit %d", n)
		}
	}
}
