package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParseModelRequestSpec1M(t *testing.T) {
	const oneM = 1048576
	for _, tc := range []struct {
		raw, base string
		ctx       int
		thinking  string
	}{
		{"model[1m]", "model", oneM, ""},
		{"model[1M]", "model", oneM, ""},
		{"model[1M][1m]", "model", oneM, ""},
		{"model [1m]", "model", oneM, ""},
		{" model[1m] ", "model", oneM, ""},
		{"model[1m]-preview", "model[1m]-preview", 0, ""},
		{"[1m]", "[1m]", 0, ""},
		{" [1m]", "[1m]", 0, ""},
		{"[1M][1m]", "[1M][1m]", 0, ""},
		{"model", "model", 0, ""},
		{"model[2m]", "model[2m]", 0, ""},
		{"model[1m", "model[1m", 0, ""},
		{"model(1m)", "model", oneM, ""},
		{"model[1m](high)", "model", oneM, "high"},
		{"model(high)[1m]", "model", oneM, "high"},
		{"model(ctx=200k)[1m]", "model", 200000, ""},
		{"model[1m](ctx=200k)", "model", 200000, ""},
		{"model(foo)", "model(foo)", 0, ""},
		{"model(foo)[1m]", "model(foo)", oneM, ""},
	} {
		want := modelRequestSpec{Raw: strings.TrimSpace(tc.raw), BaseModel: tc.base, ContextLimit: tc.ctx, Thinking: tc.thinking}
		if got := parseModelRequestSpec(tc.raw); got != want {
			t.Errorf("%q: got %+v, want %+v", tc.raw, got, want)
		}
	}
}

func TestModelSuffixAdmission(t *testing.T) {
	for _, tc := range []struct {
		requested, bound, exhausted string
		want                        int
	}{
		{"model[1m]", "model", "", http.StatusOK},
		{"model[1m]", "model[1m]", "", http.StatusOK},
		{"model(1m)", "model(1m)", "", http.StatusOK},
		{"model[1m]", "other", "", http.StatusForbidden},
		{"model[1m]", "model", "model", http.StatusPaymentRequired},
		{"model[1m]", "model[1m]", "model[1m]", http.StatusPaymentRequired},
	} {
		ak := ApiKey{Models: tc.bound}
		if tc.exhausted != "" {
			ak.ModelQuotas = map[string]ModelQuota{tc.exhausted: {QuotaUSD: 1, UsedUSD: 1}}
		}
		if got := relayModelStatus(ak, tc.requested, parseModelRequestSpec(tc.requested).BaseModel); got != tc.want {
			t.Errorf("%+v: got status %d", tc, got)
		}
	}
}

func TestModelSuffixNativeRelay(t *testing.T) {
	modelsTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "model" {
			t.Errorf("upstream model = %q, err = %v", body.Model, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"fixture","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer upstream.Close()
	ak := &ApiKey{Key: "sk-model-suffix", Enabled: true, Models: "model", QPS: 100, Concurrency: 10}
	if err := dbInsertKey(ak); err != nil {
		t.Fatal(err)
	}
	if err := dbInsertUpstream(&Upstream{Type: "anthropic", BaseURL: upstream.URL, APIKey: "fixture", Models: "model", Enabled: true, Weight: 1}); err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.POST("/v1/messages", keyAuth(), keyRateLimit(), relayHandler(FormatAnthropic, false))
	w := deploymentRequest(r, "POST", "/v1/messages", ak.Key, `{"model":"model[1m]","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	deploymentJSON(t, w, http.StatusOK)
}

func TestExplicitModelOptionsPreserveContextAndNativeExtensions(t *testing.T) {
	resetModelLimitsForTest(t)
	const raw = `{"model":"gpt-5.2","max_tokens":20000,"metadata":{"keep":"yes"},"messages":[{"role":"user","content":"hello"}]}`
	cr, err := parseClientRequest(FormatOpenAIChat, []byte(raw), "")
	if err != nil {
		t.Fatal(err)
	}
	task := &relayTask{model: "gpt-5.2", requestedModel: "gpt-5.2(high,ctx=4096)", canon: cr}
	up := &Upstream{Type: "openai", OpenAIProtocol: "chat"}
	body := adaptModelRequestBody([]byte(raw), FormatOpenAIChat, up, "gpt-5.2", task, nil)
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if result["reasoning_effort"] != "high" || object(result["metadata"])["keep"] != "yes" || cr.MaxTokens != 20000 || cr.ReasoningEffort != "" {
		t.Fatalf("explicit options lost data or mutated the original request: %s %+v", body, cr)
	}
	if output := readJSONInt(result["max_tokens"]); output <= 0 || estimateRequestContextTokens(cr)+output+256 > 4096 {
		t.Fatalf("explicit context window ignored: %s", body)
	}
	// The same explicit context limit must hold when converting to fixed-budget thinking.
	converted := *cr
	adaptModelRequestCanon(&converted, FormatAnthropic, &Upstream{Type: "anthropic"}, "claude-sonnet-4-5", task, nil)
	if converted.ThinkingBudget == nil || *converted.ThinkingBudget >= converted.MaxTokens || estimateRequestContextTokens(&converted)+converted.MaxTokens+256 > 4096 {
		t.Fatalf("converted thinking exceeds explicit context/output budget: %+v", converted)
	}
	if _, err := renderProtocolRequest(FormatAnthropic, &converted, "claude-sonnet-4-5", ""); err != nil {
		t.Fatalf("explicit model options no longer convert: %v", err)
	}
}

func TestAstraThinkingProfile(t *testing.T) {
	want := []string{"low", "medium", "high", "xhigh", "max"}
	for _, model := range []string{"gpt-6.2", "gpt-6.3", "gpt-6.2-astra", "openai/gpt-6.3-astra-2026-12-11"} {
		profile := classifyModelThinkingCapability(nil, model)
		if !profile.SupportsThinking || !slices.Equal(profile.Efforts, want) {
			t.Errorf("%s: unexpected profile %+v", model, profile)
		}
	}
}

func TestAstraExplicitThinking(t *testing.T) {
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.2-astra-2026-12-11"} {
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max", "minimal", "none"} {
			raw := model + "(" + effort + ")"
			plan := resolveModelThinking(nil, model, raw, nil)
			cr := &canonReq{ReasoningEffort: "medium"}
			applyModelThinking(cr, plan)
			want := effort
			switch effort {
			case "minimal":
				want = "low"
			case "none":
				want = ""
			}
			if plan.StripAll != (effort == "none") || cr.ReasoningEffort != want {
				t.Errorf("%s: plan %+v produced %q, want %q", raw, plan, cr.ReasoningEffort, want)
			}
		}
	}
}

func TestAstraBuiltinLimits(t *testing.T) {
	for _, model := range []string{"gpt-6.2", "gpt-6.3", "gpt-6.2-astra", "openai/gpt-6.3-astra-2026-12-11"} {
		if ctx, out := builtinModelContextAndOutputLimits(model); ctx != 922000 || out != 128000 {
			t.Errorf("%s: limits = %d/%d, want 922000/128000", model, ctx, out)
		}
	}
}

func TestModelContextOptionsDoNotInventThinking(t *testing.T) {
	cr := &canonReq{ReasoningEffort: "high", Messages: []canonMsg{{Role: "user", Text: "still broken, design a complex system"}}}
	for _, name := range []string{"custom-model(ctx=4096)", "custom-model(keep)", "gpt-5.2(auto)"} {
		plan := resolveModelThinking(&Upstream{Type: "openai"}, "custom-model", name, cr)
		copy := *cr
		applyModelThinking(&copy, plan)
		if copy.ReasoningEffort != "high" || copy.ThinkingBudget != nil || copy.ThinkingMode != "" {
			t.Fatalf("%s inferred or stripped thinking without an explicit override: %+v", name, copy)
		}
	}
}
