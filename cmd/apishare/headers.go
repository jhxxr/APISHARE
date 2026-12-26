package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

type headerVarKind uint8

const (
	headerVarNone headerVarKind = iota
	headerVarAPIKey
	headerVarClientAgent
	headerVarClientHeader
)

type headerSegment struct {
	text string
	kind headerVarKind
	arg  string
}

type headerRule struct {
	name          string
	canonicalName string
	pattern       *regexp.Regexp
	value         string
	segments      []headerSegment
	copy          bool
	literal       bool
}

var headerVariable = regexp.MustCompile(`\{(api_key|codex_user_agent|claude_code_user_agent|opencode_user_agent|client_header:([^{}]+))\}`)

var headerTokenCharTable = func() [256]bool {
	var t [256]bool
	for c := 'a'; c <= 'z'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for i := 0; i < len("!#$%&'*+-.^_`|~"); i++ {
		t["!#$%&'*+-.^_`|~"[i]] = true
	}
	return t
}()

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !headerTokenCharTable[name[i]] {
			return false
		}
	}
	return true
}

func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if (value[i] < 32 && value[i] != '\t') || value[i] == 127 {
			return false
		}
	}
	return true
}

func transportHeader(name string) bool {
	switch strings.ToLower(name) {
	case "host", "content-length", "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

func credentialHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "x-api-key", "x-goog-api-key", "cookie", "set-cookie":
		return true
	}
	return false
}

func parseHeaderOverrides(raw string) ([]headerRule, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > 64<<10 {
		return nil, fmt.Errorf("请求头配置不能超过 64 KiB")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, fmt.Errorf("请求头配置必须是 JSON 对象")
	}
	var rules []headerRule
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("请求头 JSON 格式不正确")
		}
		name, ok := token.(string)
		if !ok || seen[strings.ToLower(name)] {
			return nil, fmt.Errorf("请求头名称不能重复（不区分大小写）")
		}
		seen[strings.ToLower(name)] = true
		rule := headerRule{name: name}
		if strings.HasPrefix(name, "re:") {
			if len(name) == 3 {
				return nil, fmt.Errorf("请求头正则表达式不能为空")
			}
			rule.pattern, err = regexp.Compile("(?i)" + name[3:])
			if err != nil {
				return nil, fmt.Errorf("请求头规则 %q 的正则表达式无效", name)
			}
		} else if name != "*" {
			if !validHeaderName(name) {
				return nil, fmt.Errorf("请求头名称 %q 无效", name)
			}
			if transportHeader(name) {
				return nil, fmt.Errorf("请求头 %q 由 HTTP 连接自动管理，不能覆盖", name)
			}
			rule.canonicalName = http.CanonicalHeaderKey(name)
		}
		var value any
		if decoder.Decode(&value) != nil {
			return nil, fmt.Errorf("请求头 JSON 格式不正确")
		}
		switch value := value.(type) {
		case bool:
			rule.copy = value
		case string:
			if name == "*" || rule.pattern != nil {
				return nil, fmt.Errorf("通配符和正则规则的值必须是 true 或 false")
			}
			if !validHeaderValue(value) {
				return nil, fmt.Errorf("请求头 %q 的值不能包含换行或控制字符", name)
			}
			indices := headerVariable.FindAllStringSubmatchIndex(value, -1)
			if len(indices) > 0 {
				segments := make([]headerSegment, 0, len(indices)*2+1)
				cursor := 0
				for _, idx := range indices {
					if idx[0] > cursor {
						segments = append(segments, headerSegment{text: value[cursor:idx[0]]})
					}
					expr := value[idx[2]:idx[3]]
					switch {
					case expr == "api_key":
						segments = append(segments, headerSegment{kind: headerVarAPIKey})
					case expr == "codex_user_agent" || expr == "claude_code_user_agent" || expr == "opencode_user_agent":
						segments = append(segments, headerSegment{kind: headerVarClientAgent, arg: strings.TrimSuffix(expr, "_user_agent")})
					case idx[4] >= 0 && idx[5] >= 0:
						hdr := value[idx[4]:idx[5]]
						if !validHeaderName(hdr) {
							return nil, fmt.Errorf("请求头 %q 引用的客户端请求头名称无效", name)
						}
						segments = append(segments, headerSegment{kind: headerVarClientHeader, arg: http.CanonicalHeaderKey(hdr)})
					}
					cursor = idx[1]
				}
				if cursor < len(value) {
					segments = append(segments, headerSegment{text: value[cursor:]})
				}
				rule.segments = segments
			}
			rule.literal, rule.value = true, value
		default:
			return nil, fmt.Errorf("请求头 %q 的值必须是字符串、true 或 false", name)
		}
		rules = append(rules, rule)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("请求头 JSON 格式不正确")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("请求头 JSON 格式不正确")
	}
	// Apply broad rules first, exclusions after copies, then exact overrides.
	sort.Slice(rules, func(i, j int) bool {
		priority := func(r headerRule) int {
			if r.name == "*" {
				return 0
			}
			if r.pattern != nil {
				if r.copy {
					return 1
				}
				return 2
			}
			return 3
		}
		if a, b := priority(rules[i]), priority(rules[j]); a != b {
			return a < b
		}
		return rules[i].name < rules[j].name
	})
	return rules, nil
}

func applyHeaderOverrides(req *http.Request, raw, apiKey string, incoming http.Header) error {
	rules, err := parseHeaderOverrides(raw)
	if err != nil {
		return err
	}
	return applyHeaderRules(req, rules, apiKey, incoming)
}

func applyHeaderRules(req *http.Request, rules []headerRule, apiKey string, incoming http.Header) error {
	if len(rules) == 0 {
		return nil
	}
	var connectionHeaders map[string]bool
	if connVals := incoming["Connection"]; len(connVals) > 0 {
		connectionHeaders = make(map[string]bool, len(connVals))
		for _, value := range connVals {
			for _, name := range strings.Split(value, ",") {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					connectionHeaders[strings.ToLower(trimmed)] = true
				}
			}
		}
	}
	isConnHeader := func(name string) bool {
		return connectionHeaders != nil && connectionHeaders[strings.ToLower(name)]
	}
	copyHeader := func(canonicalName, rawName string, values []string) error {
		if len(values) == 0 || transportHeader(rawName) || isConnHeader(rawName) {
			return nil
		}
		if !validHeaderName(rawName) {
			return fmt.Errorf("客户端请求头名称无效")
		}
		for _, value := range values {
			if !validHeaderValue(value) {
				return fmt.Errorf("客户端请求头 %q 含非法字符", rawName)
			}
		}
		if canonicalName == "" {
			canonicalName = http.CanonicalHeaderKey(rawName)
		}
		copied := make([]string, len(values))
		copy(copied, values)
		req.Header[canonicalName] = copied
		return nil
	}
	for i := range rules {
		rule := &rules[i]
		if rule.name == "*" || rule.pattern != nil {
			if rule.copy {
				for name, values := range incoming {
					if transportHeader(name) || credentialHeader(name) || isConnHeader(name) || (rule.pattern != nil && !rule.pattern.MatchString(name)) {
						continue
					}
					if err := copyHeader("", name, values); err != nil {
						return err
					}
				}
			} else {
				for name := range req.Header {
					if transportHeader(name) || credentialHeader(name) || isConnHeader(name) || (rule.pattern != nil && !rule.pattern.MatchString(name)) {
						continue
					}
					delete(req.Header, name)
				}
			}
			continue
		}
		canonical := rule.canonicalName
		if canonical == "" {
			canonical = http.CanonicalHeaderKey(rule.name)
		}
		if rule.literal {
			if len(rule.segments) == 0 {
				req.Header[canonical] = []string{rule.value}
				continue
			}
			missing := false
			var sb strings.Builder
			sb.Grow(len(rule.value) + 32)
			for _, seg := range rule.segments {
				switch seg.kind {
				case headerVarNone:
					sb.WriteString(seg.text)
				case headerVarAPIKey:
					sb.WriteString(apiKey)
				case headerVarClientAgent:
					ua, err := clientVersions.userAgent(seg.arg)
					if err != nil {
						return err
					}
					sb.WriteString(ua)
				case headerVarClientHeader:
					var val string
					if vals := incoming[seg.arg]; len(vals) > 0 {
						val = vals[0]
					} else {
						val = incoming.Get(seg.arg)
					}
					if val == "" {
						missing = true
						break
					}
					sb.WriteString(val)
				}
				if missing {
					break
				}
			}
			// Probes have no client headers; never substitute administrator credentials.
			if missing {
				continue
			}
			value := sb.String()
			if !validHeaderValue(value) {
				return fmt.Errorf("请求头 %q 替换后的值含非法字符", rule.name)
			}
			req.Header[canonical] = []string{value}
		} else if rule.copy {
			var vals []string
			if incoming != nil {
				if v, ok := incoming[canonical]; ok {
					vals = v
				} else {
					vals = incoming.Values(rule.name)
				}
			}
			if err := copyHeader(canonical, rule.name, vals); err != nil {
				return err
			}
		} else {
			delete(req.Header, canonical)
		}
	}
	return nil
}
