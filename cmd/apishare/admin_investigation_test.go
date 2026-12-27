package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDashboardLogDrillDownBoundaries(t *testing.T) {
	modelOverviewTestDB(t)
	now := time.Date(2026, 8, 10, 11, 13, 1, 300000000, beijingLocation)
	hour := now.Truncate(time.Hour).Add(-23 * time.Hour)
	ctx := context.Background()
	empty, err := buildDashboard(ctx, now)
	if err != nil || empty.KPI.SuccessWindow.Calls != 0 || empty.KPI.ErrorWindow.Calls != 0 {
		t.Fatalf("empty window: %+v %v", empty, err)
	}
	for i, at := range []time.Time{hour.Add(-time.Second), hour, now.Add(-time.Hour - time.Second), now.Add(-time.Hour), now.Add(-time.Second), now} {
		_, err := db.Exec("INSERT INTO call_logs(status,created_at,trace_id) VALUES(?,?,?)", []int{502, 503, 299, 204, 429, 500}[i], at.UTC().Format(time.RFC3339), fmt.Sprintf("trace%d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := buildDashboard(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	for i, win := range []dashboardRequestWindow{data.KPI.SuccessWindow, data.KPI.ErrorWindow} {
		if win.Calls != []int64{4, 2}[i] || win.Successes != []int64{2, 1}[i] || win.End != now.Add(-time.Second).Format(time.RFC3339) {
			t.Fatalf("window %d: %+v", i, win)
		}
		values := url.Values{"start": {win.Start}, "end": {win.End}, "status": {"failed"}}
		for _, trace := range []string{"", "trace4", "trace5"} {
			values.Set("trace_id", trace)
			q, err := parseAdminLogQuery(values)
			if err != nil {
				t.Fatal(err)
			}
			logs, err := queryLogs(ctx, q)
			want := map[string]int64{"": win.Calls - win.Successes, "trace4": 1, "trace5": 0}[trace]
			if err != nil || logs.Total != want {
				t.Fatalf("drill-down %+v: %+v %v", values, logs, err)
			}
		}
	}
	if _, err := parseAdminLogQuery(url.Values{"features": {"slow,failed"}, "status": {"success"}}); err == nil {
		t.Fatal("conflicting legacy filters accepted")
	}
}

func TestAdminFailureGroupingAndDetail(t *testing.T) {
	router := testProxyAdminRouter(t)
	store := testFailureLogs(t, 64<<10)
	base := time.Date(2026, 8, 10, 11, 0, 0, 300000000, beijingLocation)
	write := func(i int, model, kind, summary, channel string, at time.Time) {
		t.Helper()
		err := store.write(failureLogEntry{
			Time: at, RequestID: fmt.Sprintf("%032x", i), Status: 502,
			Request:  failureRequest{Model: model, Headers: map[string]string{"Test": "private-header"}, Raw: "private-input"},
			Upstream: failureResponse{ChannelID: 7, Channel: channel, Kind: kind, Summary: summary, Body: "private-output"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 63; i++ {
		write(i, "m", "routing_failure", "same cause", "north", base.Add(time.Duration(i)*time.Second))
	}
	write(63, "m", "routing_failure", "same cause", "south", base.Add(time.Minute))
	write(64, "m", "routing_failure", "other cause", "north", base)
	write(65, "m", "routing_failure", "same cause", "north", base.Add(time.Hour))
	write(66, "m", "upstream_timeout", "same cause", "north", base)
	write(67, "m2", "routing_failure", "same cause", "north", base)
	get := func(query string) failureLogPage {
		t.Helper()
		w := proxyAdminRequest(router, "GET", "failure-logs?"+query, "", true)
		var page failureLogPage
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private-") || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("invalid list response for %s (status %d)", query, w.Code)
		}
		return page
	}
	if w := proxyAdminRequest(router, "GET", "failure-logs?view=groups", "", false); w.Code != 401 {
		t.Fatal("unauthenticated grouping")
	}
	for _, q := range []string{"view=bad", "group=../path", "start=invalid", "start=2026-01-02T00:00:00Z&end=2026-01-01T00:00:00Z"} {
		if w := proxyAdminRequest(router, "GET", "failure-logs?"+q, "", true); w.Code != 400 {
			t.Fatalf("accepted %s", q)
		}
	}
	if page := get("offset=1&limit=2"); page.Total != 68 || len(page.Items) != 2 || page.Items[0].Count != 0 {
		t.Fatalf("legacy page: %+v", page)
	}
	page := get("view=groups&limit=1")
	if page.Total != 5 || page.Matched != 68 || len(page.Items) != 1 || page.Items[0].Count != 64 || !page.Items[0].Time.Equal(base.Add(62*time.Second)) {
		t.Fatalf("groups: %+v", page)
	}
	sample := page.Items[0]
	if page = get("view=records&group=" + sample.Name + "&limit=50&offset=50"); page.Total != 64 || len(page.Items) != 14 || page.Items[0].Count != 0 {
		t.Fatalf("members: %+v", page)
	}
	filter := url.Values{"view": {"groups"}, "model": {"m"}, "kind": {"routing_failure"}, "channel": {"NOR"}, "start": {base.Format(time.RFC3339)}, "end": {base.Add(2 * time.Second).Format(time.RFC3339)}}
	if page = get(filter.Encode()); page.Total != 2 || page.Matched != 4 || page.Items[0].Count != 3 {
		t.Fatalf("filtered groups: %+v", page)
	}
	if page = get("view=records&channel=%237&request_id=" + sample.RequestID); page.Total != 1 || page.Items[0].Name != sample.Name {
		t.Fatalf("trace: %+v", page)
	}
	detail := proxyAdminRequest(router, "GET", "failure-logs/"+sample.Name, "", true)
	if detail.Code != 200 || !strings.Contains(detail.Body.String(), "private-output") {
		t.Fatal("individual request unavailable")
	}
	if err := store.remove(sample.Name); err != nil {
		t.Fatal(err)
	}
	if w := proxyAdminRequest(router, "GET", "failure-logs?group="+sample.Name, "", true); w.Code != 404 {
		t.Fatal("expired sample was not reported")
	}
	if page = get("view=groups"); page.Items[0].Count != 63 {
		t.Fatal("stale grouped metadata")
	}
}

func TestFailureMetadataMatchesStoredContentOnRestart(t *testing.T) {
	store := testFailureLogs(t, 1024)
	for i := range 12 {
		row := failureLogEntry{
			Time: time.Date(2026, 9, 1, 9, i, 0, 0, beijingLocation), RequestID: fmt.Sprintf("%032x", i), Status: 502,
			Request:  failureRequest{Model: strings.Repeat("model", 50), Raw: strings.Repeat("private-input", 400)},
			Upstream: failureResponse{Kind: "routing_failure", Summary: strings.Repeat("reason", 200)},
		}
		if err := store.write(row); err != nil {
			t.Fatal(err)
		}
	}
	filter := failureFilter{view: "groups"}
	before, err := store.query(t.Context(), filter, 0, 50)
	if err != nil || before.Total != 1 || before.Items[0].Count != 12 {
		t.Fatalf("active groups: %+v %v", before, err)
	}
	sample := before.Items[0]
	entry, err := store.entry(sample.Name)
	if err != nil || !entry.Truncated || sample.Model != entry.Request.Model || sample.Summary != entry.Upstream.Summary {
		t.Fatalf("list does not reflect truncated metadata: %v", err)
	}
	unreadable := "1000000000000000000-" + strings.Repeat("a", 32) + ".json"
	if err := os.WriteFile(filepath.Join(store.dir, unreadable), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := openFailureLogStore(store.dir, store.maxBytes, store.entryBytes)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reopened.query(cancelled, filter, 0, 50); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query returned %v", err)
	}
	after, err := reopened.query(t.Context(), filter, 0, 50)
	if err != nil || after.Skipped != 1 || after.Stored != 13 || !reflect.DeepEqual(before.Items, after.Items) {
		t.Fatalf("reopened groups: %+v %v", after, err)
	}
}
