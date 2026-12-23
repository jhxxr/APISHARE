package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestProtocolSampling(t *testing.T) {
	for _, tc := range []struct {
		format clientFormat
		model  string
		keep   bool
	}{
		{FormatAnthropic, "claude-opus-5-6", false},
		{FormatAnthropic, "claude-sonnet-5.6", false},
		{FormatAnthropic, "claude-opus-4-7", false},
		{FormatAnthropic, "claude-opus-4-8", false},
		{FormatAnthropic, "claude-opus-4-6", true},
		{FormatAnthropic, "claude-sonnet-5", true},
		{FormatOpenAIChat, "claude-opus-5-6", true},
		{FormatOpenAIResponse, "claude-sonnet-5.6", true},
		{FormatGemini, "claude-opus-4-7", true},
	} {
		t.Run(string(tc.format)+"/"+tc.model, func(t *testing.T) {
			temp, topP := 0.3, 0.8
			wire, err := renderProtocolRequest(tc.format, &canonReq{Temperature: &temp, TopP: &topP}, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			body, err := decodeProtocolObject(wire)
			if err != nil {
				t.Fatal(err)
			}
			key := "top_p"
			if tc.format == FormatGemini {
				body = object(body["generationConfig"])
				key = "topP"
			}
			for k, want := range map[string]float64{"temperature": temp, key: topP} {
				raw, exists := body[k]
				if got, ok := protocolFloat(raw); exists != tc.keep || (tc.keep && (!ok || got != want)) {
					t.Errorf("unexpected %s: %s", k, wire)
				}
			}
		})
	}
}

func checkAdaptiveBudget(t *testing.T, body map[string]any, effort string) {
	t.Helper()
	thinking := object(body["thinking"])
	if _, fixed := thinking["budget_tokens"]; fixed || thinking["type"] != "adaptive" || object(body["output_config"])["effort"] != effort {
		t.Errorf("want adaptive thinking with effort %s: %v", effort, body)
	}
}

func TestProtocolAdaptiveBudget(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5.6", "claude-opus-4-7", "claude-opus-4-8"} {
		t.Run(model, func(t *testing.T) {
			for _, tc := range []struct {
				budget       int
				effort, want string
			}{{1024, "", "low"}, {4096, "", "medium"}, {9000, "", "high"}, {4096, "high", "high"}} {
				cr := fixedThinkingTask(t, FormatGemini, tc.budget, "", false).canon
				cr.ReasoningEffort = tc.effort
				wire, err := renderProtocolRequest(FormatAnthropic, cr, model)
				if err != nil {
					t.Fatal(err)
				}
				body, err := decodeProtocolObject(wire)
				if err != nil {
					t.Fatal(err)
				}
				checkAdaptiveBudget(t, body, tc.want)
			}
			for _, budget := range []int{-1, 0, maxProtocolThinkingBudget + 1} {
				if _, err := renderProtocolRequest(FormatAnthropic, &canonReq{ThinkingBudget: &budget}, model); err == nil {
					t.Errorf("accepted invalid budget %d", budget)
				}
			}
		})
	}
}

func TestClaude56BuiltInPricing(t *testing.T) {
	for model, want := range map[string]Price{
		"claude-opus-5-6":   {In: 4, Out: 20},
		"claude-opus-5.6":   {In: 4, Out: 20},
		"claude-sonnet-5-6": {In: 2, Out: 10},
		"claude-sonnet-5.6": {In: 2, Out: 10},
	} {
		if got, source, ok := lookupModelPrice(AppSettings{}, nil, model); !ok || source != "builtin" || got.In != want.In || got.Out != want.Out {
			t.Errorf("%s: got %+v from %s", model, got, source)
		}
	}
}

func TestProtocolToolPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		format      clientFormat
		tools, want string
	}{
		{FormatOpenAIResponse, `[null,{"type":"function","name":"b"},{"type":null},{"type":" none "},{"type":"NULL"},{"type":""},{"type":"function","name":"a"}]`, "b,a"},
		{FormatOpenAIResponse, `[null,{"type":null},{"type":"none"},{"type":"null"},{"type":" "}]`, ""},
		{FormatAnthropic, `[null,{"type":null},{"type":"none"},{"name":"first","type":""},{"type":"null"},{"name":"second"}]`, "first,second"},
		{FormatOpenAIResponse, `[{"type":"web_search"}]`, "unsupported"},
		{FormatOpenAIResponse, `[{"name":"legacy"}]`, "unsupported"},
		{FormatOpenAIResponse, `[{"type":2,"name":"bad"}]`, "unsupported"},
		{FormatAnthropic, `[{"type":2,"name":"bad"}]`, "unsupported"},
	} {
		body, err := decodeProtocolObject([]byte(`{"tools":` + tc.tools + `}`))
		if err != nil {
			t.Fatal(err)
		}
		cr := &canonReq{}
		err = parseCanonTools(cr, tc.format, body)
		if tc.want == "unsupported" {
			if err == nil || !strings.Contains(err.Error(), "does not support") {
				t.Errorf("%s: want unsupported, got %v", tc.tools, err)
			}
			continue
		}
		var names []string
		for _, tool := range cr.Tools {
			names = append(names, tool.Name)
		}
		if err != nil || strings.Join(names, ",") != tc.want {
			t.Errorf("%s: got %v, %v", tc.tools, names, err)
		}
	}
}

func TestNativeAnthropicInvalidBudget(t *testing.T) {
	for _, budget := range []string{"null", "-1", "0", "1023", "1024.5", `"4096"`} {
		body := []byte(`{"thinking":{"type":"enabled","budget_tokens":` + budget + `}}`)
		if _, err := shapeNativeAnthropic(body); err == nil {
			t.Errorf("accepted invalid budget %s", budget)
		}
	}
}

func TestNativeAnthropicSamplingWithoutModelOptions(t *testing.T) {
	const prompt = `"messages" : [ {"role":"user", "content":"hi <there>"} ]`
	const fields = `,"temperature":0.3, "top_p":0.8,"top_k":5, "thinking":{"type":"enabled","budget_tokens":4096,"display":"omitted"}`
	for _, tc := range []struct {
		model, extra, effort string
	}{
		{"claude-opus-5-6", fields, "medium"},
		{"claude-opus-4-7", fields + `,"output_config":{"effort":"high"}`, "high"},
		{"claude-opus-4-6", fields, ""},
		{"claude-opus-5-6", "", ""},
	} {
		t.Run(tc.model+"/"+tc.effort, func(t *testing.T) {
			raw := []byte(fmt.Sprintf(`{ "model":%q, %s, "max_tokens":8192%s }`, tc.model, prompt, tc.extra))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wire, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if tc.effort == "" {
					if !bytes.Equal(raw, wire) {
						t.Errorf("native body changed: %s", wire)
					}
				} else {
					body, err := decodeProtocolObject(wire)
					if err != nil || !bytes.Contains(wire, []byte(prompt)) || body["model"] != tc.model || fmt.Sprint(body["max_tokens"]) != "8192" || object(body["thinking"])["display"] != "omitted" {
						t.Errorf("native fields changed: %s (%v)", wire, err)
					}
					for _, key := range []string{"temperature", "top_p", "top_k"} {
						if _, exists := body[key]; exists {
							t.Errorf("unexpected %s: %s", key, wire)
						}
					}
					checkAdaptiveBudget(t, body, tc.effort)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, protocolResponses[FormatAnthropic])
			}))
			defer server.Close()
			cr, err := parseClientRequest(FormatAnthropic, raw, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			task := &relayTask{format: FormatAnthropic, endpoint: "/v1/messages", model: tc.model, body: raw, canon: cr}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/", nil)
			if info, wrote, err := doRelay(c, fixtureUpstream(FormatAnthropic, server.URL), task); err != nil || !wrote || info.Status != http.StatusOK {
				t.Fatalf("relay status=%d wrote=%t err=%v", info.Status, wrote, err)
			}
		})
	}
}
