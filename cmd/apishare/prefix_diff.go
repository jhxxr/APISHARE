package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type prefixSnapshot struct {
	paths  []string
	hashes map[string]string
	at     time.Time
}

var geminiPrefixes = struct {
	sync.Mutex
	sessions map[string]*prefixSnapshot
}{sessions: make(map[string]*prefixSnapshot)}

// Keep unusual keys (including path delimiters and control characters) out of logs.
func prefixField(key string) string {
	if key != "" && len(key) <= 64 && key != "$" && !strings.ContainsAny(key, ".[]") && strings.IndexFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) < 0 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "[#" + hex.EncodeToString(sum[:8]) + "]"
}

func buildPrefixSnapshot(body []byte) (*prefixSnapshot, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if dec.Decode(&root) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, false
	}
	s := &prefixSnapshot{hashes: make(map[string]string), at: time.Now()}
	// Preorder, with "$" for the root only. Bound path storage for deeply nested inputs.
	pathBudget := 1 << 20
	var visit func(string, any) bool
	visit = func(path string, node any) bool {
		pathBudget -= len(path)
		if len(s.paths) >= 8192 || pathBudget < 0 {
			return false
		}
		s.paths = append(s.paths, path)
		h := sha256.New()
		// Tag the digest so even empty containers can be distinguished from scalars.
		kind := "s"
		base := path
		if path == "$" {
			base = ""
		}
		switch v := node.(type) {
		case map[string]any:
			kind = "o"
			if len(v) > 8192-len(s.paths) {
				return false
			}
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if base != "" {
				base += "."
			}
			for _, k := range keys {
				child := base + prefixField(k)
				if !visit(child, v[k]) {
					return false
				}
				io.WriteString(h, s.hashes[child])
			}
		case []any:
			kind = "a"
			for i, item := range v {
				child := base + "[" + strconv.Itoa(i) + "]"
				if !visit(child, item) {
					return false
				}
				io.WriteString(h, s.hashes[child])
			}
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				return false
			}
			h.Write(raw)
		}
		s.hashes[path] = kind + hex.EncodeToString(h.Sum(nil)[:8])
		return true
	}
	if !visit("$", root) {
		return nil, false
	}
	return s, true
}

func firstPrefixDivergence(prev, curr *prefixSnapshot) string {
	for _, path := range prev.paths {
		before, after := prev.hashes[path], curr.hashes[path]
		if after == "" || before[0] != after[0] {
			return path
		}
		// Only old children matter: new keys or appended elements may change
		// every ancestor digest without changing the shared prefix.
		if before[0] == 's' && before != after {
			return path
		}
	}
	return ""
}

func rememberGeminiPrefix(key string, curr *prefixSnapshot) *prefixSnapshot {
	geminiPrefixes.Lock()
	defer geminiPrefixes.Unlock()
	sessions := geminiPrefixes.sessions
	curr.at = time.Now()
	oldest := ""
	for k, s := range sessions {
		if curr.at.Sub(s.at) >= 2*time.Hour {
			delete(sessions, k)
			continue
		}
		if oldest == "" || s.at.Before(sessions[oldest].at) {
			oldest = k
		}
	}
	prev := sessions[key]
	if prev == nil && len(sessions) >= 512 {
		delete(sessions, oldest)
	}
	sessions[key] = curr
	return prev
}

func observeGeminiPrefix(sessionKey, model, upstream string, body []byte) {
	if sessionKey == "" {
		return
	}
	// Best-effort diagnostics must never interrupt a relay.
	defer func() { _ = recover() }()
	curr, ok := buildPrefixSnapshot(body)
	if !ok {
		return
	}
	if prev := rememberGeminiPrefix(sessionKey+"|"+model, curr); prev != nil {
		if path := firstPrefixDivergence(prev, curr); path != "" {
			log.Printf("[prefix-diff] model=%s upstream=%s path=%s", model, upstream, path)
		}
	}
}
