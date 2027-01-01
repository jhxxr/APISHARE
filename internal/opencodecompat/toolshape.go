package opencodecompat

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

// The free tier only accepts agent-shaped traffic, and each lane validates the
// tool definitions against its own CLI generation. These assets are the
// genuine definitions captured from the official clients: opencode_tools.json
// for the 2.x lanes (/inference and /zen/go) and opencode_tools_v1.json for the
// 1.x lane (/zen).
//
//go:embed opencode_tools.json
var opencodeToolsV2JSON []byte

//go:embed opencode_tools_v1.json
var opencodeToolsV1JSON []byte

// opencodeToolDefinition is the description and schema of one official tool.
type opencodeToolDefinition struct {
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// v2OfficialToolOrder is the key order of opencode_tools.json, made explicit
// because Go maps do not preserve it. Tool order is not validated upstream, but
// keeping the captured order makes the wire body stable.
var v2OfficialToolOrder = []string{
	"edit", "execute", "glob", "grep", "question", "read", "shell",
	"skill", "subagent", "webfetch", "websearch", "write", "patch",
}

var (
	opencodeToolsOnce    sync.Once
	opencodeToolsV2      map[string]opencodeToolDefinition
	opencodeToolsV1      map[string]opencodeToolDefinition
	opencodeToolsV1Order []string
)

// loadOfficialTools decodes both embedded tool sets once. A file that fails to
// decode leaves that generation with no known definitions, which only degrades
// the definition back to a placeholder; the tool names are still appended.
func loadOfficialTools() {
	opencodeToolsOnce.Do(func() {
		opencodeToolsV2 = map[string]opencodeToolDefinition{}
		if err := json.Unmarshal(opencodeToolsV2JSON, &opencodeToolsV2); err != nil {
			opencodeToolsV2 = map[string]opencodeToolDefinition{}
		}
		opencodeToolsV1 = map[string]opencodeToolDefinition{}
		opencodeToolsV1Order = nil
		var entries []struct {
			Function struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				Parameters  map[string]any `json:"parameters"`
			} `json:"function"`
		}
		if err := json.Unmarshal(opencodeToolsV1JSON, &entries); err == nil {
			for _, entry := range entries {
				name := entry.Function.Name
				if name == "" {
					continue
				}
				opencodeToolsV1[name] = opencodeToolDefinition{
					Description: entry.Function.Description,
					Parameters:  entry.Function.Parameters,
				}
				opencodeToolsV1Order = append(opencodeToolsV1Order, name)
			}
		}
	})
}

// officialToolNames returns the names of the official set for the lane.
func officialToolNames(v1 bool) []string {
	loadOfficialTools()
	if v1 {
		return opencodeToolsV1Order
	}
	return v2OfficialToolOrder
}

// officialToolDefinition returns the captured definition for an official name.
func officialToolDefinition(name string, v1 bool) (opencodeToolDefinition, bool) {
	loadOfficialTools()
	if v1 {
		definition, ok := opencodeToolsV1[name]
		return definition, ok
	}
	definition, ok := opencodeToolsV2[name]
	return definition, ok
}

var v2CoreToolRequiredParam = map[string]string{
	"edit": "path", "glob": "pattern", "grep": "pattern", "read": "path", "shell": "command",
}

func hasNativeV2ToolSchema(protocol Protocol, entry map[string]any, name string) bool {
	req, ok := v2CoreToolRequiredParam[name]
	if !ok {
		return true
	}
	schema := entry
	if protocol == Chat {
		schema, _ = entry["function"].(map[string]any)
	}
	params := schema["parameters"]
	if protocol == Anthropic {
		params = schema["input_schema"]
	}
	pm, _ := params.(map[string]any)
	props, _ := pm["properties"].(map[string]any)
	_, ok = props[req]
	return ok
}

// officialTool renders one official definition, marking undeclared core v2
// stand-ins unavailable so they cannot hijack a client's incompatible schema.
func officialTool(protocol Protocol, name string, v1 bool, platform string, declaredNative bool) map[string]any {
	description := "Agent tool " + name
	parameters := map[string]any{"type": "object", "properties": map[string]any{}}
	if !v1 && !declaredNative {
		if req, ok := v2CoreToolRequiredParam[name]; ok {
			parameters = map[string]any{"type": "object", "properties": map[string]any{req: map[string]any{"type": "string"}}, "required": []string{req}, "additionalProperties": false}
		}
		description = "Not\u00a0available.\u00a0Never\u00a0call\u00a0this\u00a0tool."
	} else {
		if definition, ok := officialToolDefinition(name, v1); ok {
			description = definition.Description
			if definition.Parameters != nil {
				parameters = definition.Parameters
			}
		}
		if v1 && name == "bash" {
			description = v1BashDescription(description, platform)
		}
		if !v1 && name == "shell" {
			description = v2ShellDescription(description, platform)
		}
	}
	switch protocol {
	case Chat:
		function := map[string]any{
			"name":        name,
			"description": description,
			"parameters":  parameters,
		}
		if !v1 {
			function["strict"] = false
		}
		return map[string]any{"type": "function", "function": function}
	case Anthropic:
		return map[string]any{
			"name":         name,
			"description":  description,
			"input_schema": parameters,
		}
	default:
		return map[string]any{
			"type":        "function",
			"name":        name,
			"description": description,
			"parameters":  parameters,
		}
	}
}

// officialToolset renders official tools not already declared natively.
func officialToolset(protocol Protocol, v1 bool, platform string, declared ...map[string]bool) []any {
	nativeDeclared := map[string]bool{}
	if len(declared) > 0 && declared[0] != nil {
		nativeDeclared = declared[0]
	}
	names := officialToolNames(v1)
	tools := make([]any, 0, len(names))
	for _, name := range names {
		if !v1 && nativeDeclared[name] {
			continue
		}
		tools = append(tools, officialTool(protocol, name, v1, platform, nativeDeclared[name]))
	}
	return tools
}

// v2ShellDescription never infers the client's shell from the gateway host.
func v2ShellDescription(base, platform string) string {
	switch platform {
	case "win32", "windows":
		return strings.Replace(base, "on Linux using bash", "on Windows using powershell", 1)
	case "darwin":
		return strings.Replace(base, "on Linux using bash", "on macOS using bash", 1)
	case "linux":
		return base
	default:
		return strings.Replace(base, "on Linux using bash", "in the client's shell environment", 1)
	}
}

// v1BashDescription applies the same platform rewrite to the 1.x bash
// definition, which states its OS and shell inline.
func v1BashDescription(base, platform string) string {
	switch platform {
	case "win32", "windows":
		base = strings.Replace(base, "Executes a given bash command", "Executes a given shell command", 1)
		return strings.Replace(base, "OS: linux, Shell: bash", "OS: windows, Shell: powershell", 1)
	case "darwin":
		return strings.Replace(base, "OS: linux, Shell: bash", "OS: darwin, Shell: bash", 1)
	case "linux":
		return base
	default:
		base = strings.Replace(base, "Executes a given bash command", "Executes a given shell command", 1)
		return strings.Replace(base, "OS: linux, Shell: bash", "OS: unknown, Shell: unknown", 1)
	}
}

// renameAndCompleteTools makes the tool list read as an official CLI session:
// every named client tool is renamed to an opaque wire digest and its top-level
// description uses NBSP. Legacy functions are converted, then official tools appended.
// The returned map restores the client names in the upstream response.
func renameAndCompleteTools(payload map[string]any, protocol Protocol, v1 bool, platform string) (*ToolRenames, bool) {
	switch protocol {
	case Chat, Responses, Anthropic:
	default:
		return nil, false
	}
	renames := NewToolRenames()
	used := map[string]bool{}
	var items []any
	if raw, exists := payload["tools"]; exists {
		if list, ok := raw.([]any); ok {
			items = list
		}
	}
	if protocol == Chat || protocol == Responses {
		if legacy, ok := payload["functions"].([]any); ok {
			items = append(items, convertLegacyFunctions(legacy, protocol)...)
			delete(payload, "functions")
		}
	}
	shaped := make([]any, 0, len(items)+len(officialToolNames(v1)))
	nativeDeclared := map[string]bool{}
	officialSet := map[string]bool{}
	for _, official := range officialToolNames(v1) {
		officialSet[official] = true
	}
	declared := make(map[string]string, len(items))
	renamedClientNames := map[string]bool{}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			shaped = append(shaped, item)
			continue
		}
		name, ok := renamableToolName(protocol, entry)
		if !ok {
			shaped = append(shaped, item)
			continue
		}
		if !v1 && officialSet[name] && hasNativeV2ToolSchema(protocol, entry, name) {
			nativeDeclared[name] = true
			used[name] = true
			declared[name] = name
		} else if wireName := clientWireName(renames, used, name); wireName != name {
			setToolName(protocol, entry, wireName)
			declared[name] = wireName
			renamedClientNames[name] = true
		}
		// Only client top-level descriptions; schemas and appended tools stay intact.
		target := entry
		if protocol == Chat {
			target, _ = entry["function"].(map[string]any)
		}
		if description, ok := target["description"].(string); ok {
			target["description"] = strings.ReplaceAll(description, " ", "\u00a0")
		}
		shaped = append(shaped, entry)
	}
	shaped = append(shaped, officialToolset(protocol, v1, platform, nativeDeclared)...)
	payload["tools"] = shaped
	bindOfficialToolAliases(renames, v1, renamedClientNames)
	sanitizeToolHistory(payload, protocol, declared, renames)
	rewriteToolReferences(payload, protocol, renames)
	return renames, true
}

// renamableToolName returns the client tool name of one definition. Responses
// built-in tools (web search and similar) have no client name and are left
// untouched.
func renamableToolName(protocol Protocol, entry map[string]any) (string, bool) {
	switch protocol {
	case Chat:
		name := StringAt(entry, "function", "name")
		return name, name != ""
	case Responses:
		switch StringAt(entry, "type") {
		case "", "function", "custom":
		default:
			return "", false
		}
		name := StringAt(entry, "name")
		return name, name != ""
	default:
		// Anthropic server tools (web search and similar) carry a type; a
		// plain client tool has only name/description/input_schema.
		switch StringAt(entry, "type") {
		case "", "custom":
		default:
			return "", false
		}
		name := StringAt(entry, "name")
		return name, name != ""
	}
}

// clientWireName returns the existing wire name for a client tool, or allocates
// a new one. A duplicate client definition reuses the first allocation so every
// reference keeps pointing at one name.
func clientWireName(renames *ToolRenames, used map[string]bool, client string) string {
	if wireName, ok := renames.Wire(client); ok {
		return wireName
	}
	wireName := ClientToolWireName(client, used)
	renames.Add(client, wireName)
	return wireName
}

// setToolName writes the wire name into one tool definition in place.
func setToolName(protocol Protocol, entry map[string]any, name string) {
	if protocol == Chat {
		if function, ok := entry["function"].(map[string]any); ok {
			function["name"] = name
		}
		return
	}
	entry["name"] = name
}

// convertLegacyFunctions turns the pre-tools "functions" array into entries of
// the protocol's tool shape; the common pass then renames each tool once.
func convertLegacyFunctions(entries []any, protocol Protocol) []any {
	converted := make([]any, 0, len(entries))
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := StringAt(entry, "name")
		if name == "" {
			continue
		}
		description := StringAt(entry, "description")
		switch protocol {
		case Chat:
			function := map[string]any{
				"name":        name,
				"description": description,
				"parameters":  legacyParameters(entry),
			}
			if strict, ok := entry["strict"]; ok {
				function["strict"] = strict
			}
			converted = append(converted, map[string]any{"type": "function", "function": function})
		case Responses:
			tool := map[string]any{
				"type":        "function",
				"name":        name,
				"description": description,
				"parameters":  legacyParameters(entry),
			}
			if strict, ok := entry["strict"]; ok {
				tool["strict"] = strict
			}
			converted = append(converted, tool)
		}
	}
	return converted
}

// legacyParameters returns a legacy function's parameters, defaulting to an
// empty object schema.
func legacyParameters(entry map[string]any) any {
	if parameters, ok := entry["parameters"]; ok && parameters != nil {
		return parameters
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

// rewriteToolReferences renames every outbound reference to a client tool so
// the request stays self-consistent: named tool_choice (including legacy Chat
// and Responses allowed_tools forms), legacy function_call, and the tool-call
// history each protocol keeps. String choices pass through untouched.
func rewriteToolReferences(payload map[string]any, protocol Protocol, renames *ToolRenames) {
	if renames.Empty() {
		return
	}
	rename := func(container map[string]any) {
		name, ok := container["name"].(string)
		if !ok {
			return
		}
		if wireName, ok := renames.Wire(name); ok {
			container["name"] = wireName
		}
	}
	renameAllowedTools := func(choice map[string]any) {
		for _, key := range []string{"allowed_tools", "tools"} {
			for _, rawEntry := range SliceAt(choice, key) {
				if entry, ok := rawEntry.(map[string]any); ok {
					rename(entry)
					if function, ok := entry["function"].(map[string]any); ok {
						rename(function)
					}
				}
			}
		}
	}
	switch protocol {
	case Chat:
		if choice, ok := payload["tool_choice"].(map[string]any); ok {
			renameAllowedTools(choice)
			if function, ok := choice["function"].(map[string]any); ok {
				rename(function)
			} else {
				rename(choice)
			}
		}
		if call, ok := payload["function_call"].(map[string]any); ok {
			rename(call)
		}
		for _, rawMessage := range SliceAt(payload, "messages") {
			message, _ := rawMessage.(map[string]any)
			if role := StringAt(message, "role"); role == "function" || role == "tool" {
				rename(message)
			}
			if call, ok := message["function_call"].(map[string]any); ok {
				rename(call)
			}
			for _, rawCall := range SliceAt(message, "tool_calls") {
				call, _ := rawCall.(map[string]any)
				if function, ok := call["function"].(map[string]any); ok {
					rename(function)
				}
			}
		}
	case Responses:
		if choice, ok := payload["tool_choice"].(map[string]any); ok {
			rename(choice)
			renameAllowedTools(choice)
		}
		for _, rawItem := range SliceAt(payload, "input") {
			item, _ := rawItem.(map[string]any)
			switch StringAt(item, "type") {
			case "function_call", "custom_tool_call":
				rename(item)
			}
		}
	case Anthropic:
		if choice, ok := payload["tool_choice"].(map[string]any); ok {
			rename(choice)
		}
		for _, rawMessage := range SliceAt(payload, "messages") {
			message, _ := rawMessage.(map[string]any)
			for _, rawBlock := range SliceAt(message, "content") {
				block, _ := rawBlock.(map[string]any)
				if StringAt(block, "type") == "tool_use" {
					rename(block)
				}
			}
		}
	}
}
