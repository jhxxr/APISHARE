package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// The intermediate representation retains structured content; Text is only for accounting.
type canonPart struct{ Kind, Text, URL, MIME, Data string }
type canonCall struct{ ID, Name, Arguments, ThoughtSignature string }
type canonTool struct {
	Name, Description string
	Schema            any
	Strict            *bool
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func array(v any) []any           { a, _ := v.([]any); return a }
func str(v any) string            { s, _ := v.(string); return s }
func jsonText(v any) string       { b, _ := json.Marshal(v); return string(b) }
func argumentsText(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case map[string]any:
		return jsonText(value)
	default:
		return ""
	}
}
func unsupported(feature string) error {
	return fmt.Errorf("cross-format conversion does not support %s; use a native upstream for this feature", feature)
}

// OpenAIProtocol fixes the outbound endpoint independently of the client's endpoint.
// OpenCode auto resolves the model's native format from the tier's catalog.
// Empty/auto on OpenAI preserves its existing Chat/Responses behavior.
func (u *Upstream) wireFormat(in clientFormat) clientFormat {
	switch u.Type {
	case "cliproxy":
		return in
	case "cline":
		return FormatOpenAIChat
	case "anthropic":
		return FormatAnthropic
	case "gemini":
		return FormatGemini
	case "opencode", openCodeFreeType:
		switch u.OpenAIProtocol {
		case "chat":
			return FormatOpenAIChat
		case "responses":
			return FormatOpenAIResponse
		case "anthropic":
			return FormatAnthropic
		default:
			return "" // Requires resolveWireFormat with the mapped model.
		}
	default:
		switch u.OpenAIProtocol {
		case "chat":
			return FormatOpenAIChat
		case "responses":
			return FormatOpenAIResponse
		default:
			if in == FormatOpenAIResponse {
				return in
			}
			return FormatOpenAIChat
		}
	}
}

func validOpenAIProtocol(p string) bool {
	return p == "" || p == "auto" || p == "chat" || p == "responses"
}

func validUpstreamType(t string) bool {
	return t == "openai" || t == "cliproxy" || t == "opencode" || t == openCodeFreeType || t == "cline" || t == "anthropic" || t == "gemini"
}

func validUpstreamProtocol(upstreamType, protocol string) bool {
	if upstreamType == "cliproxy" {
		return protocol == "" || protocol == "auto"
	}
	if upstreamType == "cline" {
		return protocol == "" || protocol == "auto" || protocol == "chat"
	}
	if upstreamType == "opencode" || upstreamType == openCodeFreeType {
		return protocol == "" || protocol == "auto" || protocol == "chat" || protocol == "responses" || protocol == "anthropic"
	}
	return validOpenAIProtocol(protocol)
}

func enrichCanonRequest(cr *canonReq, format clientFormat, body []byte) error {
	m, decodeErr := decodeProtocolObject(body)
	if decodeErr != nil {
		return fmt.Errorf("invalid JSON object")
	}
	return enrichCanonRequestObject(cr, format, m)
}

// enrichCanonRequestRaw consumes the same top-level RawMessage map used by the
// format-specific parser. Only fields interpreted during conversion are
// decoded into interface values; UseNumber preserves opaque/native integers.
func enrichCanonRequestRaw(cr *canonReq, format clientFormat, raw map[string]json.RawMessage) error {
	m := make(map[string]any, len(raw))
	for _, field := range []string{
		"metadata", "conversation_id", "prompt_cache_key", "top_p", "parallel_tool_calls", "reasoning_effort", "reasoning",
		"output_config", "output_format", "thinking", "response_format", "context_management", "functions",
		"function_call", "audio", "modalities", "text", "generationConfig", "stop", "stop_sequences",
		"previous_response_id", "conversation", "n", "tools", "tool_choice", "toolConfig", "messages",
		"instructions", "input", "system", "systemInstruction", "contents", "cachedContent",
		"continuationToken", "safetySettings",
	} {
		value, exists := raw[field]
		if !exists {
			continue
		}
		var decoded any
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.UseNumber()
		if err := decoder.Decode(&decoded); err != nil {
			return fmt.Errorf("invalid JSON object")
		}
		m[field] = decoded
	}
	return enrichCanonRequestObject(cr, format, m)
}

func enrichCanonRequestObject(cr *canonReq, format clientFormat, m map[string]any) error {
	cr.SessionID = str(object(m["metadata"])["session_id"])
	if cr.SessionID == "" {
		cr.SessionID = str(m["conversation_id"])
	}
	if cr.SessionID == "" {
		cr.SessionID = claudeCodeSessionID(str(object(m["metadata"])["user_id"]))
	}
	if cr.SessionID == "" {
		// Ignore keys over 256 bytes rather than merging sessions by truncation.
		if key := strings.TrimSpace(str(m["prompt_cache_key"])); key != "" && len(key) <= 256 {
			cr.SessionID = "pck:" + key
		}
	}
	cr.Messages = nil
	cr.System = ""
	var systemForInput string
	if v, ok := protocolFloat(m["top_p"]); ok {
		cr.TopP = &v
	}
	if v, ok := m["parallel_tool_calls"].(bool); ok {
		cr.Parallel = &v
	}
	cr.ReasoningEffort = str(m["reasoning_effort"])
	if r := object(m["reasoning"]); r != nil {
		cr.ReasoningEffort = str(r["effort"])
	}
	if config := object(m["output_config"]); config != nil {
		if effort := str(config["effort"]); effort != "" {
			cr.ReasoningEffort = effort
		}
	}
	if format == FormatAnthropic {
		var err error
		cr.OutputFormat, err = parseAnthropicOutputFormat(m)
		if err != nil {
			return err
		}
	} else if object(m["output_config"])["format"] != nil || m["output_format"] != nil {
		return unsupported("Anthropic structured output on a non-Anthropic request")
	}
	if err := parseProtocolThinking(cr, format, m); err != nil {
		return err
	}
	if cfg := object(m["response_format"]); m["response_format"] != nil && str(cfg["type"]) != "text" {
		return unsupported("Chat structured output format")
	}
	for _, key := range []string{"context_management", "functions", "function_call", "audio", "modalities"} {
		if m[key] != nil {
			return unsupported(key)
		}
	}
	if cfg := object(m["text"]); cfg["format"] != nil {
		if str(object(cfg["format"])["type"]) != "text" {
			return unsupported("Responses structured output format")
		}
	}
	if cfg := object(m["generationConfig"]); cfg["responseSchema"] != nil || cfg["responseJsonSchema"] != nil || (cfg["responseMimeType"] != nil && str(cfg["responseMimeType"]) != "text/plain") {
		return unsupported("Gemini structured output format")
	}
	stopKey := "stop"
	if format == FormatAnthropic {
		stopKey = "stop_sequences"
	}
	if s := str(m[stopKey]); s != "" {
		cr.Stop = []string{s}
	} else {
		for _, v := range array(m[stopKey]) {
			cr.Stop = append(cr.Stop, str(v))
		}
	}
	for _, key := range []string{"previous_response_id", "conversation"} {
		if v := m[key]; v != nil && v != "" {
			return unsupported(key + " (send the full conversation when converting)")
		}
	}
	if n, _ := protocolFloat(m["n"]); n > 1 {
		return unsupported("multiple choices (n > 1)")
	}
	if format == FormatOpenAIResponse {
		if err := lowerResponsesTools(cr, m); err != nil {
			return err
		}
	}
	if err := parseCanonTools(cr, format, m); err != nil {
		return err
	}
	toolNames := map[string]string{}
	usedGeminiToolIDs := map[string]bool{}
	pendingReasoning := ""
	var pendingReasoningIDs []string
	var pendingReasoningItems []canonReasoning
	pendingAssigned := false
	conversationStarted := false
	appendMessage := func(msg canonMsg) {
		if msg.Role == "assistant" || msg.Role == "tool" {
			conversationStarted = true
		}
		for _, c := range msg.Calls {
			toolNames[c.ID] = c.Name
		}
		if msg.ToolID != "" && msg.ToolName == "" {
			msg.ToolName = toolNames[msg.ToolID]
		}
		if format == FormatOpenAIResponse {
			if msg.Role == "user" {
				pendingReasoning, pendingReasoningIDs = "", nil
				pendingReasoningItems, pendingAssigned = nil, false
			}
			if msg.Role == "assistant" {
				msg.Reasoning = pendingReasoning
				msg.ReasoningIDs = append([]string(nil), pendingReasoningIDs...)
				msg.ReasoningItems = append([]canonReasoning(nil), pendingReasoningItems...)
				// One Responses turn may contain several calls. Chat providers require
				// one assistant tool_calls batch followed by all matching tool results.
				if n := len(cr.Messages); n > 0 && cr.Messages[n-1].Role == "assistant" {
					last := &cr.Messages[n-1]
					last.Calls = append(last.Calls, msg.Calls...)
					last.Parts = append(last.Parts, msg.Parts...)
					last.Text = partsText(last.Parts)
					if !pendingAssigned {
						if msg.Reasoning != "" {
							last.Reasoning = joinSystem(last.Reasoning, msg.Reasoning)
						}
						last.ReasoningIDs = append(last.ReasoningIDs, msg.ReasoningIDs...)
						last.ReasoningItems = append(last.ReasoningItems, msg.ReasoningItems...)
					}
					pendingAssigned = true
					return
				}
				pendingAssigned = true
			}
		}
		cr.Messages = append(cr.Messages, msg)
	}
	switch format {
	case FormatOpenAIChat:
		for _, v := range array(m["messages"]) {
			j := object(v)
			role := str(j["role"])
			if role == "system" || role == "developer" {
				text := contentText(j["content"])
				if !conversationStarted {
					cr.System = joinSystem(cr.System, text)
				} else {
					appendMessage(canonMsg{Role: role, Text: text, Parts: []canonPart{{Kind: "text", Text: text}}})
				}
				continue
			}
			msg := canonMsg{Role: role, ToolID: str(j["tool_call_id"]), ToolName: str(j["name"])}
			if role == "assistant" {
				msg.Reasoning = chatReasoningText(j)
			}
			parts, err := parseCanonParts(format, j["content"])
			if err != nil {
				return err
			}
			msg.Parts, msg.Text = parts, partsText(parts)
			if role == "tool" && msg.ToolID == "" {
				return fmt.Errorf("tool result is missing tool_call_id")
			}
			for _, call := range array(j["tool_calls"]) {
				c := object(call)
				f := object(c["function"])
				if str(c["type"]) != "function" || f == nil {
					return unsupported("non-function tool calls")
				}
				msg.Calls = append(msg.Calls, canonCall{ID: str(c["id"]), Name: str(f["name"]), Arguments: str(f["arguments"]), ThoughtSignature: str(object(object(c["extra_content"])["google"])["thought_signature"])})
			}
			if j["function_call"] != nil {
				return unsupported("legacy function_call")
			}
			appendMessage(msg)
		}
	case FormatOpenAIResponse:
		cr.System = str(m["instructions"])
		if s, ok := m["input"].(string); ok {
			appendMessage(canonMsg{Role: "user", Text: s, Parts: []canonPart{{Kind: "text", Text: s}}})
		} else {
			for _, v := range array(m["input"]) {
				j := object(v)
				switch str(j["type"]) {
				case "reasoning":
					conversationStarted = true
					if pendingAssigned {
						pendingReasoning, pendingReasoningIDs = "", nil
						pendingReasoningItems, pendingAssigned = nil, false
					}
					var texts []string
					for _, raw := range array(j["summary"]) {
						if text := str(object(raw)["text"]); text != "" {
							texts = append(texts, text)
						}
					}
					if len(texts) == 0 {
						if text := contentText(j["content"]); text != "" {
							texts = append(texts, text)
						}
					}
					text := strings.Join(texts, "\n")
					if text != "" {
						conversationStarted = true
						pendingReasoning = joinSystem(pendingReasoning, text)
					}
					pendingReasoningItems = append(pendingReasoningItems, canonReasoning{str(j["id"]), text})
					if id := str(j["id"]); id != "" {
						pendingReasoningIDs = append(pendingReasoningIDs, id)
					}
				case "", "message":
					role := str(j["role"])
					if role == "system" || role == "developer" {
						text := contentText(j["content"])
						if !conversationStarted {
							cr.System = joinSystem(cr.System, text)
						} else {
							appendMessage(canonMsg{Role: role, Text: text, Parts: []canonPart{{Kind: "text", Text: text}}})
						}
						continue
					}
					parts, err := parseCanonParts(format, j["content"])
					if err != nil {
						return err
					}
					appendMessage(canonMsg{Role: role, Parts: parts, Text: partsText(parts)})
				case "function_call":
					appendMessage(canonMsg{Role: "assistant", Calls: []canonCall{{ID: str(j["call_id"]), Name: str(j["name"]), Arguments: argumentsText(j["arguments"])}}})
				case "function_call_output":
					if text, ok := codexDelegationInput(j); ok {
						appendMessage(canonMsg{Role: "user", Text: text, Parts: []canonPart{{Kind: "text", Text: text}}})
						continue
					}
					parts, err := parseResponsesToolOutput(j["output"])
					if err != nil {
						return err
					}
					appendMessage(canonMsg{Role: "tool", ToolID: str(j["call_id"]), Parts: parts, Text: partsText(parts)})
				case "agent_message":
					// Preserve readable task content; opaque encrypted content requires
					// a native endpoint, not treating ciphertext as a user prompt.
					parts, err := parseCanonParts(format, j["content"])
					if err != nil {
						return err
					}
					if len(parts) > 0 {
						appendMessage(canonMsg{Role: "user", Parts: parts, Text: partsText(parts)})
					}
				default:
					return unsupported("Responses input item " + str(j["type"]))
				}
			}
		}
	case FormatAnthropic:
		cr.System = contentText(m["system"])
		systemForInput = cr.System
		for _, v := range array(m["messages"]) {
			j := object(v)
			role := str(j["role"])
			if role == "system" {
				// Claude Code can inject system instructions between conversation turns.
				// Other protocols receive them through the canonical system prompt.
				if j["clear_at"] != nil && j["clear_at"] != "never" {
					return unsupported("Anthropic system message clear_at")
				}
				if j["output_config"] != nil {
					return unsupported("Anthropic system message output_config")
				}
				parts, err := parseCanonParts(format, j["content"])
				if err != nil {
					return err
				}
				for _, p := range parts {
					if p.Kind != "text" {
						return unsupported("Anthropic system message content (only text is supported)")
					}
				}
				if text := partsText(parts); text != "" {
					if !conversationStarted {
						cr.System = joinSystem(cr.System, text)
						if len(cr.Messages) == 0 {
							systemForInput = cr.System
						}
					} else {
						appendMessage(canonMsg{Role: "system", Text: text, Parts: []canonPart{{Kind: "text", Text: text}}})
					}
				}
				continue
			}
			if s, ok := j["content"].(string); ok {
				appendMessage(canonMsg{Role: role, Text: s, Parts: []canonPart{{Kind: "text", Text: s}}})
				continue
			}
			msg := canonMsg{Role: role}
			flush := func() {
				if len(msg.Parts) > 0 || len(msg.Calls) > 0 || msg.Reasoning != "" {
					msg.Text = partsText(msg.Parts)
					appendMessage(msg)
					msg = canonMsg{Role: role}
				}
			}
			for _, v := range array(j["content"]) {
				b := object(v)
				switch str(b["type"]) {
				case "tool_use":
					msg.Calls = append(msg.Calls, canonCall{ID: str(b["id"]), Name: str(b["name"]), Arguments: jsonText(b["input"])})
				case "tool_result":
					flush()
					parts, err := parseCanonParts(format, b["content"])
					if err != nil {
						return err
					}
					if b["is_error"] == true {
						parts = append([]canonPart{{Kind: "text", Text: "Tool error: "}}, parts...)
					}
					appendMessage(canonMsg{Role: "tool", ToolID: str(b["tool_use_id"]), Parts: parts, Text: partsText(parts)})
				case "thinking":
					if text := str(b["thinking"]); text != "" {
						msg.Reasoning = joinSystem(msg.Reasoning, text)
					}
				case "redacted_thinking":
					// Provider signatures and encrypted state cannot be replayed.
				default:
					parts, err := parseCanonParts(format, []any{b})
					if err != nil {
						return err
					}
					msg.Parts = append(msg.Parts, parts...)
				}
			}
			flush()
		}
	case FormatGemini:
		cr.System = contentText(object(m["systemInstruction"])["parts"])
		gc := object(m["generationConfig"])
		if v, ok := protocolFloat(gc["topP"]); ok {
			cr.TopP = &v
		}
		if n, _ := protocolFloat(gc["candidateCount"]); n > 1 {
			return unsupported("multiple Gemini candidates")
		}
		for _, field := range []string{"cachedContent", "continuationToken", "safetySettings"} {
			if m[field] != nil {
				return unsupported("Gemini " + field)
			}
		}
		for _, field := range []string{"topK", "responseModalities", "mediaResolution"} {
			if gc[field] != nil {
				return unsupported("Gemini " + field)
			}
		}
		for _, v := range array(gc["stopSequences"]) {
			cr.Stop = append(cr.Stop, str(v))
		}
		for _, v := range array(m["contents"]) {
			j := object(v)
			role := "user"
			if str(j["role"]) == "model" {
				role = "assistant"
			}
			msg := canonMsg{Role: role}
			flush := func() {
				if len(msg.Parts) > 0 || len(msg.Calls) > 0 {
					msg.Text = partsText(msg.Parts)
					appendMessage(msg)
					msg = canonMsg{Role: role}
				}
			}
			for _, v := range array(j["parts"]) {
				b := object(v)
				if f := object(b["functionCall"]); f != nil {
					id := str(f["id"])
					if id == "" {
						id = fmt.Sprintf("call_%d_%d", len(cr.Messages), len(msg.Calls))
					}
					msg.Calls = append(msg.Calls, canonCall{ID: id, Name: str(f["name"]), Arguments: jsonText(f["args"]), ThoughtSignature: str(b["thoughtSignature"])})
					continue
				}
				if f := object(b["functionResponse"]); f != nil {
					flush()
					if f["parts"] != nil {
						return unsupported("Gemini image functionResponse parts")
					}
					id := str(f["id"])
					name := str(f["name"])
					if id == "" {
						for i := len(cr.Messages) - 1; i >= 0 && id == ""; i-- {
							for _, c := range cr.Messages[i].Calls {
								if c.Name == name && !usedGeminiToolIDs[c.ID] {
									id = c.ID
									break
								}
							}
						}
					}
					if id == "" {
						return fmt.Errorf("Gemini functionResponse %q has no matching functionCall", name)
					}
					usedGeminiToolIDs[id] = true
					s := jsonText(f["response"])
					appendMessage(canonMsg{Role: "tool", ToolID: id, ToolName: name, Text: s, Parts: []canonPart{{Kind: "text", Text: s}}})
					continue
				}
				if b["thought"] == true {
					continue
				}
				parts, err := parseCanonParts(format, []any{b})
				if err != nil {
					return err
				}
				msg.Parts = append(msg.Parts, parts...)
			}
			flush()
		}
	}
	for _, msg := range cr.Messages {
		if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "tool" && msg.Role != "system" && msg.Role != "developer" {
			return fmt.Errorf("invalid message role %q", msg.Role)
		}
		if msg.Role == "tool" && msg.ToolID == "" {
			return fmt.Errorf("tool result is missing call ID")
		}
		for _, call := range msg.Calls {
			var arguments map[string]any
			if call.ID == "" || call.Name == "" || json.Unmarshal([]byte(call.Arguments), &arguments) != nil || arguments == nil {
				return fmt.Errorf("invalid function call id, name or arguments")
			}
		}
	}
	// All converted formats must supply complete call/result batches. Native
	// requests keep their original transcript, even when conversion fails.
	var historyErr error
	cr.Messages, historyErr = normalizeResponsesHistory(cr.Messages)
	if historyErr != nil {
		return historyErr
	}
	if len(cr.Messages) > 0 || cr.System != "" {
		if format != FormatAnthropic {
			systemForInput = cr.System
		}
		// Mid-conversation instructions must not change the stable session prefix.
		cr.InputText = buildInputText(systemForInput, cr.Messages)
	}
	return nil
}

func joinSystem(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n" + b
}
func contentText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b strings.Builder
	for _, v := range array(v) {
		j := object(v)
		b.WriteString(str(j["text"]))
	}
	return b.String()
}
func partsText(parts []canonPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Kind == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func parseCanonParts(format clientFormat, v any) ([]canonPart, error) {
	if v == nil {
		return nil, nil
	}
	if s, ok := v.(string); ok {
		return []canonPart{{Kind: "text", Text: s}}, nil
	}
	a, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("content must be a string or an array")
	}
	var out []canonPart
	for _, v := range a {
		j := object(v)
		typ := str(j["type"])
		switch {
		case typ == "text" || typ == "input_text" || typ == "output_text" || (format == FormatGemini && j["text"] != nil):
			out = append(out, canonPart{Kind: "text", Text: str(j["text"])})
		case typ == "image_url" || typ == "input_image":
			u := str(j["image_url"])
			if o := object(j["image_url"]); o != nil {
				u = str(o["url"])
			}
			if u == "" {
				return nil, unsupported("image file IDs")
			}
			out = append(out, canonPart{Kind: "image", URL: u})
		case typ == "image":
			s := object(j["source"])
			p := canonPart{Kind: "image"}
			if str(s["type"]) == "url" {
				p.URL = str(s["url"])
			} else if str(s["type"]) == "base64" {
				p.MIME = str(s["media_type"])
				p.Data = str(s["data"])
			} else {
				return nil, unsupported("image source " + str(s["type"]))
			}
			out = append(out, p)
		case format == FormatGemini && j["inlineData"] != nil:
			s := object(j["inlineData"])
			if !strings.HasPrefix(str(s["mimeType"]), "image/") {
				return nil, unsupported("non-image inlineData")
			}
			out = append(out, canonPart{Kind: "image", MIME: str(s["mimeType"]), Data: str(s["data"])})
		case format == FormatGemini && j["fileData"] != nil:
			s := object(j["fileData"])
			if !strings.HasPrefix(str(s["mimeType"]), "image/") {
				return nil, unsupported("non-image fileData")
			}
			out = append(out, canonPart{Kind: "image", URL: str(s["fileUri"]), MIME: str(s["mimeType"])})
		default:
			return nil, unsupported("content block " + typ)
		}
	}
	return out, nil
}

func isPlaceholderToolEntry(format clientFormat, entry any) bool {
	if format != FormatOpenAIResponse && format != FormatAnthropic {
		return false
	}
	if entry == nil {
		return true
	}
	raw, exists := object(entry)["type"]
	if raw == nil {
		return exists
	}
	typ, ok := raw.(string)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "none", "null":
		return true
	case "":
		return format == FormatOpenAIResponse
	}
	return false
}

func parseCanonTools(cr *canonReq, format clientFormat, m map[string]any) error {
	for _, v := range array(m["tools"]) {
		if isPlaceholderToolEntry(format, v) {
			continue
		}
		j := object(v)
		if format == FormatGemini {
			decls := array(j["functionDeclarations"])
			if len(decls) == 0 {
				return unsupported("Gemini built-in tools")
			}
			for _, v := range decls {
				f := object(v)
				schema := f["parametersJsonSchema"]
				if schema == nil {
					schema = f["parameters"]
				}
				if str(f["name"]) == "" {
					return fmt.Errorf("tool name is required")
				}
				cr.Tools = append(cr.Tools, canonTool{Name: str(f["name"]), Description: str(f["description"]), Schema: normalizeGeminiSchema(schema)})
			}
			continue
		}
		f := j
		schemaKey := "parameters"
		switch format {
		case FormatOpenAIChat:
			if str(j["type"]) != "function" {
				return unsupported("non-function tools")
			}
			f = object(j["function"])
		case FormatOpenAIResponse:
			if str(j["type"]) != "function" {
				return unsupported("Responses built-in tools")
			}
		case FormatAnthropic:
			if typ, exists := j["type"]; exists && typ != "" && typ != "custom" {
				return unsupported("Anthropic server tools")
			}
			schemaKey = "input_schema"
		}
		t := canonTool{Name: str(f["name"]), Description: str(f["description"]), Schema: f[schemaKey]}
		if strict, ok := f["strict"].(bool); ok {
			t.Strict = &strict
		}
		if t.Name == "" {
			return fmt.Errorf("tool name is required")
		}
		cr.Tools = append(cr.Tools, t)
	}
	c := m["tool_choice"]
	if s, ok := c.(string); ok {
		cr.ToolChoice = s
	} else if j := object(c); j != nil {
		switch format {
		case FormatAnthropic:
			cr.ToolChoice = str(j["type"])
			if cr.ToolChoice == "any" {
				cr.ToolChoice = "required"
			}
			if cr.ToolChoice == "tool" {
				cr.ToolChoice = "function"
				cr.ToolName = str(j["name"])
			}
			if v, ok := j["disable_parallel_tool_use"].(bool); ok {
				p := !v
				cr.Parallel = &p
			}
		case FormatOpenAIResponse:
			cr.ToolChoice = "function"
			cr.ToolName = str(j["name"])
		default:
			cr.ToolChoice = "function"
			cr.ToolName = str(object(j["function"])["name"])
		}
	}
	if format == FormatGemini {
		fc := object(object(m["toolConfig"])["functionCallingConfig"])
		switch str(fc["mode"]) {
		case "AUTO":
			cr.ToolChoice = "auto"
		case "NONE":
			cr.ToolChoice = "none"
		case "ANY":
			cr.ToolChoice = "required"
		}
		names := array(fc["allowedFunctionNames"])
		if len(names) == 1 {
			cr.ToolChoice = "function"
			cr.ToolName = str(names[0])
		} else if len(names) > 1 {
			return unsupported("multiple allowedFunctionNames")
		}
	}
	switch cr.ToolChoice {
	case "", "auto", "none", "required":
	case "function":
		if cr.ToolName == "" {
			return fmt.Errorf("tool_choice is missing function name")
		}
	default:
		return unsupported("tool_choice " + cr.ToolChoice)
	}
	declared := map[string]bool{}
	for _, tool := range cr.Tools {
		if declared[tool.Name] {
			return fmt.Errorf("duplicate tool name %q", tool.Name)
		}
		declared[tool.Name] = true
	}
	if cr.ToolChoice == "function" && !declared[cr.ToolName] {
		return fmt.Errorf("tool_choice references undeclared function %q", cr.ToolName)
	}
	if cr.ToolChoice == "required" && len(cr.Tools) == 0 {
		return fmt.Errorf("required tool_choice has no tools")
	}
	return nil
}

// Gemini's Schema uses uppercase enum values; JSON Schema expects lowercase types.
func normalizeGeminiSchema(v any) any {
	switch j := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, value := range j {
			out[key] = value
			switch key {
			case "properties", "$defs", "definitions":
				props := map[string]any{}
				for name, schema := range object(value) {
					props[name] = normalizeGeminiSchema(schema)
				}
				out[key] = props
			case "items", "anyOf", "oneOf", "allOf", "not", "additionalProperties":
				out[key] = normalizeGeminiSchema(value)
			}
		}
		if typ, ok := j["type"].(string); ok {
			out["type"] = strings.ToLower(typ)
		}
		return out
	case []any:
		out := make([]any, len(j))
		for i, value := range j {
			out[i] = normalizeGeminiSchema(value)
		}
		return out
	default:
		return v
	}
}

func messageParts(msg canonMsg) []canonPart {
	if msg.Parts != nil {
		return msg.Parts
	}
	if msg.Text != "" {
		return []canonPart{{Kind: "text", Text: msg.Text}}
	}
	return nil
}
func imageURL(p canonPart) string {
	if p.URL != "" {
		return p.URL
	}
	return "data:" + p.MIME + ";base64," + p.Data
}
func imageData(p canonPart) (string, string, bool) {
	if p.Data != "" {
		return p.MIME, p.Data, true
	}
	if strings.HasPrefix(p.URL, "data:") {
		head, data, ok := strings.Cut(strings.TrimPrefix(p.URL, "data:"), ";base64,")
		return head, data, ok
	}
	return "", "", false
}

func renderCanonParts(format clientFormat, parts []canonPart) ([]any, error) {
	out := []any{}
	for _, p := range parts {
		if p.Kind == "text" {
			typ := "text"
			if format == FormatOpenAIResponse {
				typ = "input_text"
			}
			if format == FormatGemini {
				out = append(out, map[string]any{"text": p.Text})
			} else {
				out = append(out, map[string]any{"type": typ, "text": p.Text})
			}
			continue
		}
		switch format {
		case FormatOpenAIChat:
			out = append(out, map[string]any{"type": "image_url", "image_url": map[string]any{"url": imageURL(p)}})
		case FormatOpenAIResponse:
			out = append(out, map[string]any{"type": "input_image", "image_url": imageURL(p)})
		case FormatAnthropic:
			s := map[string]any{"type": "url", "url": p.URL}
			if mime, data, ok := imageData(p); ok {
				s = map[string]any{"type": "base64", "media_type": mime, "data": data}
			}
			out = append(out, map[string]any{"type": "image", "source": s})
		case FormatGemini:
			if mime, data, ok := imageData(p); ok {
				out = append(out, map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": data}})
			} else {
				if p.MIME == "" {
					return nil, unsupported("remote image without MIME type for Gemini; use a base64 image")
				}
				out = append(out, map[string]any{"fileData": map[string]any{"mimeType": p.MIME, "fileUri": p.URL}})
			}
		}
	}
	return out, nil
}

func isClaudeCacheModel(model string) bool {
	name := protocolModelName(model)
	return name == "claude" || strings.HasPrefix(name, "claude-")
}

func cacheControlObjectRaw(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func cacheControlOptOut(raw json.RawMessage) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	return value == nil || value == false
}

// appendAnthropicCacheControlBlocks collects block-level breakpoints without
// interpreting opaque tool schemas or other nested provider data as blocks.
func appendAnthropicCacheControlBlocks(value any, entries *[]map[string]any) {
	for _, item := range array(value) {
		block := object(item)
		if isJSONObjectValue(block["cache_control"]) {
			*entries = append(*entries, block)
		}
	}
}

// enforceAnthropicCacheControlLimit keeps Anthropic's maximum of four
// breakpoints. A top-level breakpoint counts and is preserved; older nested
// breakpoints are removed first.
func enforceAnthropicCacheControlLimit(body []byte) []byte {
	root, err := decodeProtocolObject(body)
	if err != nil {
		return body
	}
	entries := []map[string]any{}
	appendAnthropicCacheControlBlocks(root["tools"], &entries)
	for _, messageValue := range array(root["messages"]) {
		message := object(messageValue)
		appendAnthropicCacheControlBlocks(message["content"], &entries)
	}
	appendAnthropicCacheControlBlocks(root["system"], &entries)
	count := len(entries)
	if _, ok := root["cache_control"].(map[string]any); ok {
		count++
	}
	if count <= 4 {
		return body
	}
	for _, entry := range entries[:count-4] {
		delete(entry, "cache_control")
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

// applyAnthropicAutoCacheControl adds the gateway's default top-level
// breakpoint only for Chat/Responses conversions to an Anthropic API-key
// channel serving a Claude model. Client top-level objects are preserved, and
// null/false remains an explicit opt-out.
func applyAnthropicAutoCacheControl(body, clientBody []byte, source, target clientFormat, up *Upstream, model string) []byte {
	if source != FormatOpenAIChat && source != FormatOpenAIResponse || target != FormatAnthropic || up == nil || up.Type != "anthropic" || !isClaudeCacheModel(model) {
		return body
	}

	client, err := rawMap(clientBody)
	if err != nil {
		return body
	}
	clientCacheControl, hasClientCacheControl := client["cache_control"]
	root, err := decodeProtocolObject(body)
	if err != nil {
		return body
	}

	changed := false
	switch {
	case hasClientCacheControl && cacheControlOptOut(clientCacheControl):
		// Explicit null/false disables automatic injection.
	case hasClientCacheControl && cacheControlObjectRaw(clientCacheControl):
		root["cache_control"] = json.RawMessage(clientCacheControl)
		changed = true
	default:
		if cache, exists := root["cache_control"]; !exists || !isJSONObjectValue(cache) {
			root["cache_control"] = map[string]any{"type": "ephemeral"}
			changed = true
		}
	}
	if changed {
		encoded, err := json.Marshal(root)
		if err != nil {
			return body
		}
		body = encoded
	}
	if !isJSONObjectValue(root["cache_control"]) {
		return body
	}
	return enforceAnthropicCacheControlLimit(body)
}

func isJSONObjectValue(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		return value != nil
	case json.RawMessage:
		return cacheControlObjectRaw(value)
	default:
		return false
	}
}

var claudeAttributionField = regexp.MustCompile(`^[ \t]*([a-z_]+)=[^;\r\n]*([;\n]|\r\n)`)

func stripClaudeCodeAttribution(system string) string {
	const prefix = "x-anthropic-billing-header:"
	header := strings.TrimLeftFunc(system, unicode.IsSpace)
	if !strings.HasPrefix(header, prefix) {
		return system
	}
	// contentText may concatenate the next block without a newline. Only
	// consume consecutive complete fields, never scan the body for a final ';'.
	window := header[:min(len(header), 512)]
	end := len(prefix)
	matched := false
	for {
		field := claudeAttributionField.FindStringSubmatch(window[end:])
		if field == nil {
			break
		}
		matched = matched || field[1] == "cc_version" || field[1] == "cch"
		end += len(field[0])
		if field[2] != ";" {
			break
		}
	}
	if !matched {
		return system
	}
	return strings.TrimLeftFunc(header[end:], unicode.IsSpace)
}

func renderProtocolRequest(format clientFormat, cr *canonReq, model string, outputModes ...string) ([]byte, error) {
	if cr.ConversionError != nil {
		return nil, cr.ConversionError
	}
	mode := ""
	if len(outputModes) > 0 {
		mode = outputModes[0]
	}
	var err error
	cr, err = prepareStructuredOutput(format, cr, mode)
	if err != nil {
		return nil, err
	}
	m := map[string]any{"model": model, "stream": cr.Stream}
	msgs := []any{}
	effectiveSystem := cr.System
	if format != FormatAnthropic {
		effectiveSystem = stripClaudeCodeAttribution(cr.System)
	}
	if effectiveSystem != "" && format == FormatOpenAIChat {
		msgs = append(msgs, map[string]any{"role": "system", "content": effectiveSystem})
	}
	messages := cr.Messages
	if format == FormatOpenAIChat || format == FormatGemini {
		messages = liftToolResultImages(messages)
	}
	for _, msg := range messages {
		if format != FormatOpenAIChat && msg.Role == "assistant" && msg.Reasoning != "" && len(messageParts(msg)) == 0 && len(msg.Calls) == 0 {
			// Plaintext reasoning alone is not a valid portable assistant turn.
			continue
		}
		parts, err := renderCanonParts(format, messageParts(msg))
		if err != nil {
			return nil, err
		}
		switch format {
		case FormatOpenAIChat:
			var content any = parts
			if len(parts) == 0 {
				content = nil
			} else if len(parts) == 1 && len(messageParts(msg)) == 1 && messageParts(msg)[0].Kind == "text" {
				content = msg.Text
				if msg.Parts != nil {
					content = msg.Parts[0].Text
				}
			}
			j := map[string]any{"role": msg.Role, "content": content}
			if msg.Role == "assistant" && msg.Reasoning != "" {
				j["reasoning_content"] = msg.Reasoning
			}
			if msg.Role == "tool" {
				for _, p := range messageParts(msg) {
					if p.Kind != "text" {
						return nil, unsupported("image tool results in Chat Completions")
					}
				}
				j["content"] = partsText(messageParts(msg))
				j["tool_call_id"] = msg.ToolID
			}
			if len(msg.Calls) > 0 {
				calls := []any{}
				for _, c := range msg.Calls {
					calls = append(calls, map[string]any{"id": c.ID, "type": "function", "function": map[string]any{"name": c.Name, "arguments": c.Arguments}})
				}
				j["tool_calls"] = calls
			}
			msgs = append(msgs, j)
		case FormatOpenAIResponse:
			if msg.Role == "tool" {
				msgs = append(msgs, map[string]any{"type": "function_call_output", "call_id": msg.ToolID, "output": parts})
				continue
			}
			if len(parts) > 0 {
				if msg.Role == "assistant" {
					for _, v := range parts {
						j := object(v)
						if str(j["type"]) == "input_text" {
							j["type"] = "output_text"
						}
					}
				}
				msgs = append(msgs, map[string]any{"type": "message", "role": msg.Role, "content": parts})
			}
			for _, c := range msg.Calls {
				msgs = append(msgs, map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": c.Arguments})
			}
		case FormatAnthropic:
			role := msg.Role
			if role == "system" || role == "developer" {
				role = "user"
				text := partsText(messageParts(msg))
				parts = []any{map[string]any{"type": "text", "text": "<system-reminder>\n" + text + "\n</system-reminder>"}}
			}
			if role == "tool" {
				role = "user"
				parts = []any{map[string]any{"type": "tool_result", "tool_use_id": msg.ToolID, "content": parts}}
			}
			for _, c := range msg.Calls {
				input, decodeErr := decodeProtocolObject([]byte(c.Arguments))
				if decodeErr != nil {
					return nil, fmt.Errorf("invalid tool arguments")
				}
				parts = append(parts, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
			}
			if len(msgs) > 0 && str(object(msgs[len(msgs)-1])["role"]) == role {
				last := object(msgs[len(msgs)-1])
				last["content"] = append(array(last["content"]), parts...)
			} else {
				msgs = append(msgs, map[string]any{"role": role, "content": parts})
			}
		case FormatGemini:
			role := "user"
			if msg.Role == "system" || msg.Role == "developer" {
				text := partsText(messageParts(msg))
				parts = []any{map[string]any{"text": "<system-reminder>\n" + text + "\n</system-reminder>"}}
			}
			if msg.Role == "assistant" {
				role = "model"
			}
			if msg.Role == "tool" {
				if msg.ToolName == "" {
					return nil, fmt.Errorf("tool result %q has no matching function name", msg.ToolID)
				}
				var result any
				decoded, decodeErr := decodeProtocolObject([]byte(msg.Text))
				result = decoded
				if decodeErr != nil {
					result = map[string]any{"result": msg.Text}
				}
				parts = []any{map[string]any{"functionResponse": map[string]any{"id": msg.ToolID, "name": msg.ToolName, "response": result}}}
			}
			for _, c := range msg.Calls {
				args, decodeErr := decodeProtocolObject([]byte(c.Arguments))
				if decodeErr != nil {
					return nil, fmt.Errorf("invalid Gemini function arguments: %w", decodeErr)
				}
				part := map[string]any{"functionCall": map[string]any{"id": c.ID, "name": c.Name, "args": args}}
				sig := c.ThoughtSignature
				if sig == "" {
					sig = lookupThoughtSignature(c.ID)
				}
				if sig != "" {
					part["thoughtSignature"] = sig
				}
				parts = append(parts, part)
			}
			msgs = append(msgs, map[string]any{"role": role, "parts": parts})
		}
	}
	gc := map[string]any{}
	reasoningEffort := protocolReasoningEffort(format, cr)
	switch format {
	case FormatAnthropic:
		m["messages"] = msgs
		if reasoningEffort != "" {
			m["output_config"] = map[string]any{"effort": reasoningEffort}
		}
		m["max_tokens"] = cr.MaxTokens
		if cr.MaxTokens <= 0 {
			m["max_tokens"] = 4096
		}
		if effectiveSystem != "" {
			m["system"] = effectiveSystem
		}
		if len(cr.Stop) > 0 {
			m["stop_sequences"] = cr.Stop
		}
	case FormatOpenAIResponse:
		m["input"] = msgs
		if effectiveSystem != "" {
			m["instructions"] = effectiveSystem
		}
		if cr.MaxTokens > 0 {
			m["max_output_tokens"] = cr.MaxTokens
		}
		if len(cr.Stop) > 0 {
			return nil, unsupported("stop sequences on a Responses upstream")
		}
		if reasoningEffort != "" {
			m["reasoning"] = map[string]any{"effort": reasoningEffort}
		}
	case FormatGemini:
		delete(m, "model")
		delete(m, "stream")
		m["contents"] = msgs
		if effectiveSystem != "" {
			m["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": effectiveSystem}}}
		}
		if cr.MaxTokens > 0 {
			gc["maxOutputTokens"] = cr.MaxTokens
		}
		if len(cr.Stop) > 0 {
			gc["stopSequences"] = cr.Stop
		}
	default:
		m["messages"] = msgs
		if cr.MaxTokens > 0 {
			field := "max_tokens"
			// Reasoning model families use the current Chat token limit field.
			for _, prefix := range []string{"o1", "o3", "o4", "gpt-5", "gpt-6"} {
				if strings.HasPrefix(model, prefix) {
					field = "max_completion_tokens"
					break
				}
			}
			m[field] = cr.MaxTokens
		}
		if cr.Stream {
			m["stream_options"] = map[string]any{"include_usage": true}
		}
		if len(cr.Stop) > 0 {
			m["stop"] = cr.Stop
		}
		if reasoningEffort != "" {
			m["reasoning_effort"] = reasoningEffort
		}
	}
	if err := applyProtocolThinking(format, cr, model, m, gc); err != nil {
		return nil, err
	}
	if format == FormatGemini {
		if cr.Temperature != nil {
			gc["temperature"] = *cr.Temperature
		}
		if cr.TopP != nil {
			gc["topP"] = *cr.TopP
		}
		if len(gc) > 0 {
			m["generationConfig"] = gc
		}
	} else if format != FormatAnthropic || !anthropicRejectsSampling(model) {
		if cr.Temperature != nil {
			m["temperature"] = *cr.Temperature
		}
		if cr.TopP != nil {
			m["top_p"] = *cr.TopP
		}
	}
	if len(cr.Tools) > 0 {
		tools := []any{}
		for _, t := range cr.Tools {
			schema := functionParameterSchema(t.Schema)
			f := map[string]any{"name": t.Name, "description": t.Description, "parameters": schema}
			switch format {
			case FormatAnthropic:
				delete(f, "parameters")
				f["input_schema"] = schema
			case FormatOpenAIChat:
				if t.Strict != nil {
					f["strict"] = *t.Strict
				}
			case FormatOpenAIResponse:
				f["type"] = "function"
				if t.Strict != nil {
					f["strict"] = *t.Strict
				} else {
					// Converted Chat/Anthropic functions are non-strict by default.
					// Responses otherwise attempts to strengthen their schemas.
					f["strict"] = false
				}
			case FormatGemini:
				delete(f, "parameters")
				f["parametersJsonSchema"] = schema
			}
			if format == FormatOpenAIChat {
				tools = append(tools, map[string]any{"type": "function", "function": f})
			} else {
				tools = append(tools, f)
			}
		}
		if format == FormatGemini {
			m["tools"] = []any{map[string]any{"functionDeclarations": tools}}
		} else {
			m["tools"] = tools
		}
	}
	if cr.ToolChoice != "" && len(cr.Tools) > 0 {
		switch format {
		case FormatAnthropic:
			typ := cr.ToolChoice
			if typ == "required" {
				typ = "any"
			}
			if typ == "function" {
				typ = "tool"
			}
			choice := map[string]any{"type": typ}
			if typ == "tool" {
				choice["name"] = cr.ToolName
			}
			if cr.Parallel != nil {
				choice["disable_parallel_tool_use"] = !*cr.Parallel
			}
			m["tool_choice"] = choice
		case FormatGemini:
			mode := map[string]string{"auto": "AUTO", "none": "NONE", "required": "ANY", "function": "ANY"}[cr.ToolChoice]
			choice := map[string]any{"mode": mode}
			if cr.ToolName != "" {
				choice["allowedFunctionNames"] = []string{cr.ToolName}
			}
			m["toolConfig"] = map[string]any{"functionCallingConfig": choice}
		default:
			var choice any = cr.ToolChoice
			if cr.ToolChoice == "function" {
				if format == FormatOpenAIChat {
					choice = map[string]any{"type": "function", "function": map[string]any{"name": cr.ToolName}}
				} else {
					choice = map[string]any{"type": "function", "name": cr.ToolName}
				}
			}
			m["tool_choice"] = choice
		}
	}
	if format == FormatAnthropic && cr.ToolChoice == "" && cr.Parallel != nil && len(cr.Tools) > 0 {
		m["tool_choice"] = map[string]any{"type": "auto", "disable_parallel_tool_use": !*cr.Parallel}
	}
	if format == FormatGemini && cr.Parallel != nil && !*cr.Parallel {
		return nil, unsupported("disabling parallel tool calls on a Gemini upstream")
	}
	if cr.Parallel != nil && (format == FormatOpenAIChat || format == FormatOpenAIResponse) {
		m["parallel_tool_calls"] = *cr.Parallel
	}
	if err := renderStructuredOutput(format, cr, mode, m); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}
