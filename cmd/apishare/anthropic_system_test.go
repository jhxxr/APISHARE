package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func anthropicSystemFixture(t *testing.T, stream bool) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(protocolRequests[FormatAnthropic]), &body); err != nil {
		t.Fatal(err)
	}
	body["stream"] = stream
	msgs := array(body["messages"])
	body["messages"] = []any{
		msgs[0],
		map[string]any{"role": "system", "content": "Use explicit types."},
		msgs[1],
		msgs[2],
		map[string]any{"role": "system", "content": []any{
			map[string]any{"type": "text", "text": "Keep answers concise.", "cache_control": map[string]any{"type": "ephemeral"}},
			map[string]any{"type": "text", "text": " Include examples."},
		}},
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAnthropicSystemMessagesRelay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const wantSystem = "System instruction\nUse explicit types."
	const midturnReminder = "Keep answers concise. Include examples."
	const markedReminder = "<system-reminder>\n" + midturnReminder + "\n</system-reminder>"
	for _, out := range protocolFormats {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_stream_%t", out, stream), func(t *testing.T) {
				body := anthropicSystemFixture(t, stream)
				cr, err := parseClientRequest(FormatAnthropic, body, "")
				if err != nil || cr.ConversionError != nil {
					t.Fatalf("parse system messages: %v / %v", err, cr.ConversionError)
				}
				if cr.System != wantSystem {
					t.Fatalf("system instructions lost or reordered: %q", cr.System)
				}
				if cr.InputText != "System instruction\n<u>Look" {
					t.Errorf("mid-conversation instructions changed session fingerprint: %q", cr.InputText)
				}
				if out == FormatAnthropic {
					// Native relay bypasses rendering. Check the converted representation separately.
					rendered, err := renderProtocolRequest(out, cr, "mapped")
					if err != nil {
						t.Fatal(err)
					}
					var wire map[string]any
					if err := json.Unmarshal(rendered, &wire); err != nil {
						t.Fatal(err)
					}
					messages := array(wire["messages"])
					if contentText(wire["system"]) != wantSystem || len(messages) != 3 || object(messages[2])["role"] != "user" {
						t.Fatalf("unexpected Anthropic system or messages: %s", rendered)
					}
					parts := array(object(messages[2])["content"])
					if len(parts) != 3 || object(parts[0])["type"] != "tool_result" || object(parts[1])["text"] != "Continue" ||
						object(parts[2])["type"] != "text" || object(parts[2])["text"] != markedReminder {
						t.Fatalf("expected Anthropic reminder after tool result: %v", parts)
					}
				}
				upstreamCalled := false
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					upstreamCalled = true
					b, _ := io.ReadAll(r.Body)
					if out == FormatAnthropic {
						if string(b) != string(body) {
							t.Error("native Anthropic request was modified")
						}
					} else {
						var wire map[string]any
						if err := json.Unmarshal(b, &wire); err != nil {
							t.Error(err)
							return
						}
						var system string
						var messages []any
						wantCount, wantRole, wantText, field := 5, "system", midturnReminder, "content"
						switch out {
						case FormatOpenAIChat:
							messages = array(wire["messages"])
							wantCount = 6
							system = contentText(object(messages[0])["content"])
							object(messages[0])["content"] = "System instruction"
						case FormatOpenAIResponse:
							system = str(wire["instructions"])
							messages = array(wire["input"])
							wire["instructions"] = "System instruction"
						case FormatGemini:
							system = contentText(object(wire["systemInstruction"])["parts"])
							messages = array(wire["contents"])
							wantRole, wantText, field = "user", markedReminder, "parts"
							wire["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": "System instruction"}}}
						}
						if system != wantSystem {
							t.Errorf("outbound instructions lost: %q", system)
						}
						if len(messages) != wantCount {
							t.Errorf("got %d messages, want %d: %v", len(messages), wantCount, messages)
							return
						}
						prev := object(messages[wantCount-2])
						if prev["role"] != "user" || contentText(prev[field]) != "Continue" {
							t.Errorf("expected user continuation before reminder, got %v", prev)
						}
						last := object(messages[wantCount-1])
						if last["role"] != wantRole || contentText(last[field]) != wantText {
							t.Errorf("expected %s reminder after tool result, got %v", wantRole, last)
						}
						// Reuse independent image/tool wire checks after checking the added instructions.
						r.Body = io.NopCloser(strings.NewReader(jsonText(wire)))
						checkWireRequest(t, r, out)
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						if out == FormatAnthropic {
							for _, frame := range strings.Split(strings.TrimSpace(fixtureSSE(out)), "\r\n\r\n") {
								var event map[string]any
								if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, "data: ")), &event); err != nil {
									t.Error(err)
									return
								}
								fmt.Fprintf(w, "event: %s\r\n%s\r\n\r\n", str(event["type"]), frame)
							}
						} else {
							fmt.Fprint(w, fixtureSSE(out))
						}
					} else {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprint(w, protocolResponses[out])
					}
				}))
				defer server.Close()
				u := fixtureUpstream(out, server.URL)
				if out == FormatAnthropic {
					u.ModelMap = ""
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				task := &relayTask{format: FormatAnthropic, endpoint: "/v1/messages", model: "alias", body: body, canon: cr, stream: stream}
				info, wrote, err := doRelay(c, u, task)
				if err != nil || !wrote || !upstreamCalled || info.Status != http.StatusOK || rec.Code != http.StatusOK {
					t.Fatalf("relay failed: status=%d response=%s wrote=%t err=%v", info.Status, rec.Body.String(), wrote, err)
				}
				if stream {
					checkClientStream(t, FormatAnthropic, rec.Body.String())
				} else {
					response, err := parseProtocolResponse(FormatAnthropic, rec.Body.Bytes())
					if err != nil {
						t.Fatal(err)
					}
					checkToolResponse(t, response)
				}
			})
		}
	}
}

func TestAnthropicSystemMessageValidation(t *testing.T) {
	for _, tc := range []struct {
		name, message, wantError string
	}{
		{"tool_addition", `{"role":"system","content":[{"type":"tool_addition","definition":{"name":"new_tool"}}]}`, "content block tool_addition"},
		{"image", `{"role":"system","content":[{"type":"image","source":{"type":"url","url":"https://example.com/image.png"}}]}`, "system message content"},
		{"clear_at", `{"role":"system","clear_at":"next_user_message","content":"One turn only"}`, "system message clear_at"},
		{"output_config", `{"role":"system","output_config":{"effort":"high"},"content":[]}`, "system message output_config"},
		{"invalid_role", `{"role":"operator","content":"unknown role"}`, `invalid message role "operator"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"alias","messages":[{"role":"user","content":"hi"},` + tc.message + `]}`)
			cr, err := parseClientRequest(FormatAnthropic, body, "")
			if err != nil {
				t.Fatal(err)
			}
			if cr.ConversionError == nil || !strings.Contains(cr.ConversionError.Error(), tc.wantError) {
				t.Fatalf("unsupported feature discarded: %v", cr.ConversionError)
			}
			if _, err := renderProtocolRequest(FormatOpenAIChat, cr, "mapped"); err == nil {
				t.Error("invalid request was rendered")
			}
			if tc.name == "invalid_role" {
				return
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != string(body) {
					t.Error("native Anthropic feature was modified")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, protocolResponses[FormatAnthropic])
			}))
			defer server.Close()
			u := fixtureUpstream(FormatAnthropic, server.URL)
			u.ModelMap = ""
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			task := &relayTask{format: FormatAnthropic, endpoint: "/v1/messages", model: "alias", body: body, canon: cr}
			info, wrote, err := doRelay(c, u, task)
			if err != nil || !wrote || info.Status != http.StatusOK || rec.Code != http.StatusOK {
				t.Fatalf("native feature failed: status=%d response=%s err=%v", info.Status, rec.Body.String(), err)
			}
		})
	}
}

func TestAnthropicSystemMessagesWithoutTopLevelSystem(t *testing.T) {
	long := strings.Repeat("系统指令", 1500)
	body := []byte(fmt.Sprintf(`{"model":"alias","messages":[{"role":"system","content":"Initial instruction"},{"role":"user","content":"hi"},{"role":"system","content":[]},{"role":"system","clear_at":"never","content":%q}]}`, long))
	cr, err := parseClientRequest(FormatAnthropic, body, "")
	if err != nil || cr.ConversionError != nil {
		t.Fatalf("parse system messages: %v / %v", err, cr.ConversionError)
	}
	if cr.System != "Initial instruction\n"+long || len(cr.Messages) != 1 || cr.Messages[0].Role != "user" {
		t.Fatal("system text truncated, empty messages inserted, or user message lost")
	}
	if cr.InputText != "Initial instruction\n<u>hi" {
		t.Fatalf("unstable session fingerprint: %q", cr.InputText)
	}
}
