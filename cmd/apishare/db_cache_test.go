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
