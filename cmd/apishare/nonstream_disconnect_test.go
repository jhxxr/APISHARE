package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func disconnectRelayContext(t *testing.T) (*gin.Context, context.CancelFunc) {
	t.Helper()
	parent, cancel := context.WithCancel(context.Background())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"alias","messages":[{"role":"user","content":"hi"}]}`))
	c.Request = request.WithContext(parent)
	return c, cancel
}

func disconnectRelayUpstream(t *testing.T, started chan<- struct{}, release <-chan struct{}, canceled chan<- struct{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-release:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"done"}}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`))
		case <-r.Context().Done():
			close(canceled)
		}
	}))
}

func nonStreamDisconnectTestRelay(t *testing.T, serverURL string, stream bool) (*gin.Context, context.CancelFunc, *ApiKey, *Upstream, *relayTask) {
	t.Helper()
	key := &ApiKey{Name: "disconnect-key", Key: "sk-disconnect", Enabled: true, QPS: 100, Concurrency: 5, Models: "alias"}
	if err := dbInsertKey(key); err != nil {
		t.Fatal(err)
	}
	up := fixtureUpstream(FormatOpenAIChat, serverURL)
	up.Name = "disconnect-upstream"
	up.Models = "alias"
	up.Enabled = true
	task := fixtureTask(t, FormatOpenAIChat, stream)
	c, cancel := disconnectRelayContext(t)
	c.Set("apiKey", *key)
	return c, cancel, key, up, task
}

func TestNonStreamDisconnectCompletesAndBillsUsage(t *testing.T) {
	modelsTestDB(t)
	started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := disconnectRelayUpstream(t, started, release, canceled)
	defer server.Close()
	var releaseOnce sync.Once
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseUpstream()
	previous := relayNetwork
	relayNetwork.NonStreamDisconnectTimeout = time.Second
	t.Cleanup(func() { relayNetwork = previous })
	c, cancel, key, up, task := nonStreamDisconnectTestRelay(t, server.URL, false)
	result := make(chan struct {
		info  relayInfo
		wrote bool
		err   error
	}, 1)
	go func() {
		info, wrote, err := doRelay(c, up, task)
		result <- struct {
			info  relayInfo
			wrote bool
			err   error
		}{info, wrote, err}
	}()
	<-started
	cancel()
	select {
	case <-result:
		t.Fatal("non-stream relay stopped before its grace period ended")
	case <-time.After(30 * time.Millisecond):
	}
	releaseUpstream()
	out := <-result
	if out.err != nil || !out.wrote || out.info.PromptTok != 7 || out.info.CompletionTok != 2 {
		t.Fatalf("relay did not finish with usage: wrote=%v err=%v info=%+v", out.wrote, out.err, out.info)
	}
	finalizeCall(c, *key, task, out.info, out.wrote, out.err, -1)
	logs, err := dbListLogs(1, 0)
	if err != nil || len(logs) != 1 || logs[0].Status != http.StatusOK || logs[0].PromptTokens != 7 || logs[0].CompletionTokens != 2 {
		t.Fatalf("completed disconnected call was not billed: %v %+v", err, logs)
	}
	select {
	case <-canceled:
		t.Fatal("upstream was canceled after it was released")
	default:
	}
}

func TestNonStreamDisconnectTimeoutZeroCancelsUpstream(t *testing.T) {
	modelsTestDB(t)
	started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := disconnectRelayUpstream(t, started, release, canceled)
	defer server.Close()
	defer close(release)
	previous := relayNetwork
	relayNetwork.NonStreamDisconnectTimeout = 0
	t.Cleanup(func() { relayNetwork = previous })
	c, cancel, key, up, task := nonStreamDisconnectTestRelay(t, server.URL, false)
	result := make(chan struct {
		info  relayInfo
		wrote bool
		err   error
	}, 1)
	go func() {
		info, wrote, err := doRelay(c, up, task)
		result <- struct {
			info  relayInfo
			wrote bool
			err   error
		}{info, wrote, err}
	}()
	<-started
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream was not canceled with timeout disabled")
	}
	out := <-result
	if out.wrote || out.err == nil {
		t.Fatalf("legacy cancellation unexpectedly completed: wrote=%v err=%v", out.wrote, out.err)
	}
	finalizeCall(c, *key, task, out.info, out.wrote, out.err, -1)
	logs, err := dbListLogs(1, 0)
	if err != nil || len(logs) != 1 || logs[0].PromptTokens != 0 || logs[0].CompletionTokens != 0 {
		t.Fatalf("canceled call was billed: %v %+v", err, logs)
	}
}

func TestStreamDisconnectCancelsUpstream(t *testing.T) {
	modelsTestDB(t)
	started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := disconnectRelayUpstream(t, started, release, canceled)
	defer server.Close()
	defer close(release)
	previous := relayNetwork
	relayNetwork.NonStreamDisconnectTimeout = time.Second
	t.Cleanup(func() { relayNetwork = previous })
	c, cancel, _, up, task := nonStreamDisconnectTestRelay(t, server.URL, true)
	result := make(chan struct {
		wrote bool
		err   error
	}, 1)
	go func() {
		_, wrote, err := doRelay(c, up, task)
		result <- struct {
			wrote bool
			err   error
		}{wrote, err}
	}()
	<-started
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("stream upstream was not canceled")
	}
	out := <-result
	if out.wrote {
		t.Fatalf("stream cancellation unexpectedly wrote a response: err=%v", out.err)
	}
}

func TestNonStreamDisconnectWaitTimeoutCancelsUpstream(t *testing.T) {
	modelsTestDB(t)
	started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := disconnectRelayUpstream(t, started, release, canceled)
	defer server.Close()
	defer close(release)
	previous := relayNetwork
	relayNetwork.NonStreamDisconnectTimeout = 30 * time.Millisecond
	t.Cleanup(func() { relayNetwork = previous })
	c, cancel, key, up, task := nonStreamDisconnectTestRelay(t, server.URL, false)
	result := make(chan struct {
		info  relayInfo
		wrote bool
		err   error
	}, 1)
	go func() {
		info, wrote, err := doRelay(c, up, task)
		result <- struct {
			info  relayInfo
			wrote bool
			err   error
		}{info, wrote, err}
	}()
	<-started
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream was not canceled after disconnect grace period")
	}
	out := <-result
	if out.wrote || out.err == nil {
		t.Fatalf("timed out relay unexpectedly completed: wrote=%v err=%v", out.wrote, out.err)
	}
	finalizeCall(c, *key, task, out.info, out.wrote, out.err, -1)
	logs, err := dbListLogs(1, 0)
	if err != nil || len(logs) != 1 || logs[0].PromptTokens != 0 || logs[0].CompletionTokens != 0 {
		t.Fatalf("timed out call was billed: %v %+v", err, logs)
	}
}
