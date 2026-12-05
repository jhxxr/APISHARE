package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestResponsesWSConcurrencyTurnLeaseAndReject(t *testing.T) {
	key, _, gateway := responsesWSTestGateway(t)
	finish := make(chan struct{})
	defer close(finish)
	var creates atomic.Int32
	fixture := responsesWSFixture(t, func(ctx context.Context, conn *websocket.Conn, r *http.Request) {
		for i := 1; i <= 2; i++ {
			_, _, err := conn.Read(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			creates.Add(1)
			responsesWSWrite(t, ctx, conn, fmt.Sprintf(`{"type":"response.created","response":{"id":"r-%d"}}`, i))
			if i == 1 {
				select {
				case <-finish:
				case <-ctx.Done():
					return
				}
			}
			responsesWSWrite(t, ctx, conn, responsesWSTerminal(fmt.Sprintf("r-%d", i), "", 0, 0))
		}
		_, _, _ = conn.Read(ctx)
	})
	up := responsesWSTestUpstream(t, fixture.URL, "openai", 0)
	up.MaxConcurrency = 1
	if err := dbUpdateUpstream(up); err != nil {
		t.Fatal(err)
	}
	ctx, conn := responsesWSDial(t, gateway, key, nil)
	responsesWSWrite(t, ctx, conn, `{"type":"response.create","model":"ws-alias"}`)
	if body := responsesWSRead(t, ctx, conn); !bytes.Contains(body, []byte(`"response.created"`)) {
		t.Fatalf("first turn was acquired twice: %s", body)
	}
	if count := concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}); count != 1 {
		t.Fatalf("first turn owns %d slots", count)
	}
	for i := 0; i < 5; i++ {
		responsesWSWrite(t, ctx, conn, `{"type":"response.create","model":"ws-alias"}`)
		if body := responsesWSRead(t, ctx, conn); !bytes.Contains(body, []byte(`"upstream_concurrency_limit"`)) {
			t.Fatalf("overlapping turn not explicitly rejected: %s", body)
		}
	}
	if creates.Load() != 1 || len(getLimit(*key).sem) != 1 {
		t.Fatalf("local rejects forwarded or leaked client slots: creates=%d slots=%d", creates.Load(), len(getLimit(*key).sem))
	}
	finish <- struct{}{}
	responsesWSRead(t, ctx, conn)
	if count := concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}); count != 0 {
		t.Fatalf("terminal event leaked slot: %d", count)
	}
	responsesWSWrite(t, ctx, conn, `{"type":"response.create","model":"ws-alias"}`)
	responsesWSRead(t, ctx, conn)
	responsesWSRead(t, ctx, conn)
	if creates.Load() != 2 || len(getLimit(*key).sem) != 0 {
		t.Fatal("next turn failed to reuse slot")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func TestResponsesWSConcurrencyInitiallySaturated(t *testing.T) {
	key, _, gateway := responsesWSTestGateway(t)
	up := responsesWSTestUpstream(t, "http://never-called.invalid", "openai", 0)
	up.MaxConcurrency = 1
	if err := dbUpdateUpstream(up); err != nil {
		t.Fatal(err)
	}
	release, err := up.acquireConcurrency()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, conn := responsesWSDial(t, gateway, key, nil)
	for i := 0; i < 6; i++ {
		responsesWSWrite(t, ctx, conn, `{"type":"response.create","model":"ws-alias"}`)
		body := responsesWSRead(t, ctx, conn)
		if !bytes.Contains(body, []byte(`"upstream_concurrency_limit"`)) || len(getLimit(*key).sem) != 0 {
			t.Fatalf("initial saturation leaked pending/client lease: %s slots=%d", body, len(getLimit(*key).sem))
		}
	}
	if healthFails(up.ID) != 0 || !up.cooldownUntil().IsZero() {
		t.Fatal("initial local capacity rejection changed health")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func TestResponsesWSConcurrencyCleanupPaths(t *testing.T) {
	for _, mode := range []string{"dial-failure", "provider-reject", "upstream-close", "client-close"} {
		t.Run(mode, func(t *testing.T) {
			key, router, _ := responsesWSTestGateway(t)
			finished := make(chan struct{})
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(finished)
				router.ServeHTTP(w, r)
			}))
			defer gateway.Close()
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "dial-failure" {
					w.WriteHeader(400)
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
				switch mode {
				case "provider-reject":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"error","status":400,"error":{"code":"invalid_request_error"}}`))
				case "upstream-close":
					_ = conn.Close(websocket.StatusNormalClosure, "done")
					return
				case "client-close":
					_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"pending"}}`))
				}
				_, _, _ = conn.Read(ctx)
			}))
			defer fixture.Close()
			up := responsesWSTestUpstream(t, fixture.URL, "openai", 0)
			up.MaxConcurrency = 1
			if err := dbUpdateUpstream(up); err != nil {
				t.Fatal(err)
			}
			ctx, conn := responsesWSDial(t, gateway, key, nil)
			responsesWSWrite(t, ctx, conn, `{"type":"response.create","model":"ws-alias"}`)
			_, _, _ = conn.Read(ctx)
			_ = conn.CloseNow()
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("session teardown did not finish")
			}
			if n := concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}); n != 0 || len(getLimit(*key).sem) != 0 {
				t.Fatalf("cleanup leaked upstream/client slots: %d / %d", n, len(getLimit(*key).sem))
			}
		})
	}
}

func TestRealtimeConcurrencyRejectAndReleaseWithoutUsage(t *testing.T) {
	ak, router := realtimeTestGateway(t)
	endTurn := make(chan struct{})
	defer close(endTurn)
	var creates atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for i, terminal := range []string{
			`{"type":"response.done","response":{"id":"r-1","status":"completed"}}`,
			`{"type":"error","error":{"type":"invalid_request_error","code":"bad_create"}}`,
			`{"type":"response.done","response":{"id":"r-3","status":"cancelled"}}`,
		} {
			_, body, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if !bytes.Contains(body, []byte(`"response.create"`)) {
				t.Errorf("unexpected forwarded message: %s", body)
			}
			creates.Add(1)
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created"}`))
			if i == 0 {
				select {
				case <-endTurn:
				case <-ctx.Done():
					return
				}
			}
			_ = conn.Write(ctx, websocket.MessageText, []byte(terminal))
		}
		// Fourth turn is deliberately interrupted without terminal usage.
		if _, _, err := conn.Read(ctx); err == nil {
			creates.Add(1)
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created"}`))
			_, _, _ = conn.Read(ctx)
		}
	}))
	defer fixture.Close()
	up := realtimeTestUpstream(t, fixture.URL)
	up.MaxConcurrency = 2 // A second create on this connection must still error.
	if err := dbUpdateUpstream(up); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		router.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, gateway.URL+"/v1/realtime?model=voice-alias", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + ak.Key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	responsesWSWrite(t, ctx, conn, `{"type":"response.create"}`)
	responsesWSRead(t, ctx, conn)
	responsesWSWrite(t, ctx, conn, `{"type":"response.create"}`)
	if body := responsesWSRead(t, ctx, conn); !strings.Contains(string(body), `"upstream_concurrency_limit"`) {
		t.Fatalf("overlap was silently dropped or forwarded: %s", body)
	}
	endTurn <- struct{}{}
	responsesWSRead(t, ctx, conn)
	for i := 0; i < 2; i++ {
		responsesWSWrite(t, ctx, conn, `{"type":"response.create"}`)
		responsesWSRead(t, ctx, conn)
		responsesWSRead(t, ctx, conn)
		if n := concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}); n != 0 {
			t.Fatalf("terminal event without usage left %d slots", n)
		}
	}
	responsesWSWrite(t, ctx, conn, `{"type":"response.create"}`)
	responsesWSRead(t, ctx, conn)
	_ = conn.CloseNow()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("Realtime pumps did not exit")
	}
	if creates.Load() != 4 || concurrencyActive(upstreamConcurrencyKey{database: db, upstream: up.ID}) != 0 {
		t.Fatalf("forwarding or disconnect lease mismatch: creates=%d", creates.Load())
	}
}

func TestRealtimeConcurrencyTerminalEvents(t *testing.T) {
	for _, kind := range []string{"response.done", "response.failed", "response.cancelled", "response.canceled", "response.incomplete", "response.completed", "error"} {
		if _, terminal := realtimeTerminalEvent([]byte(fmt.Sprintf(`{"type":%q,"response":{"id":"r"}}`, kind))); !terminal {
			t.Errorf("%s did not terminate lease", kind)
		}
	}
	for _, body := range []string{`{"type":"response.created"}`, `{"type":"response.audio.done"}`, `{"type":"response.output_item.done"}`, "not json"} {
		if _, terminal := realtimeTerminalEvent([]byte(body)); terminal {
			t.Errorf("nonterminal released inference: %s", body)
		}
	}
}
