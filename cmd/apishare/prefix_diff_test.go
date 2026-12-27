package main

import (
	"strings"
	"testing"
)

func TestPrefixDiff(t *testing.T) {
	const history = `{"contents":[{"parts":[{"text":"hello"}]}]}`
	for _, tc := range []struct{ name, prev, curr, want string }{
		{"same", history, history, ""},
		{"append", history, `{"contents":[{"parts":[{"text":"hello"}]},{"parts":[{"text":"world"}]}]}`, ""},
		{"system", `{"systemInstruction":{"parts":[{"text":"a"}]}}`, `{"systemInstruction":{"parts":[{"text":"b"}]}}`, "systemInstruction.parts[0].text"},
		{"rewrite", history, strings.Replace(history, "hello", "bye", 1), "contents[0].parts[0].text"},
		{"tools", `{"tools":[{"name":"a"},{"name":"b"}]}`, `{"tools":[{"name":"b"},{"name":"a"}]}`, "tools[0].name"},
		{"add", `{"a":1}`, `{"b":2,"a":1}`, ""},
		{"delete", `{"a":1,"b":2}`, `{"a":1}`, "b"},
		{"truncate", history, `{"contents":[]}`, "contents[0]"},
		{"after append", `{"z":1,"a":[]}`, `{"a":[1],"z":2}`, "z"},
		{"kind", `{"a":[]}`, `{"a":{}}`, "a"},
		{"numbers", `{"a":9007199254740992}`, `{"a":9007199254740993}`, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev, ok := buildPrefixSnapshot([]byte(tc.prev))
			if !ok {
				t.Fatal("previous snapshot failed")
			}
			curr, ok := buildPrefixSnapshot([]byte(tc.curr))
			if !ok {
				t.Fatal("current snapshot failed")
			}
			if got := firstPrefixDivergence(prev, curr); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrefixDiffInvalid(t *testing.T) {
	observeGeminiPrefix("", "m", "up", []byte(`{}`))
	observeGeminiPrefix("session", "m", "up", []byte(`not json`))
	for _, body := range []string{`{} {}`, `[` + strings.Repeat("0,", 8191) + `0]`} {
		if _, ok := buildPrefixSnapshot([]byte(body)); ok {
			t.Error("unexpected snapshot")
		}
	}
}
