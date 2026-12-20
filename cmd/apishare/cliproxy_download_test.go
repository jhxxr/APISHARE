package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPoolCredentialDownload(t *testing.T) {
	router := testProxyAdminRouter(t)
	withTestCLIProxyPools(t)
	id, manager := jobTestPool(t, router, "download")
	if err := manager.Stop(); err != nil {
		t.Fatal(err)
	}
	const name = "测试 + team@example.invalid.json"
	const raw = `{"type":"codex","access_token":"PRIVATE-A","refresh_token":"PRIVATE-R","account_id":9007199254740993,"disabled":true,"proxy_url":"http://user:password@proxy.invalid","apishare_migration":"internal"}`
	if err := manager.SeedCredentials(map[string]json.RawMessage{
		name:          json.RawMessage(raw),
		"vertex.json": json.RawMessage(`{"type":"vertex","service_account":{"private_key":"PRIVATE-B"}}`),
		"other.json":  json.RawMessage(`{"type":"codex","access_token":"PRIVATE-C"}`),
	}); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("upstreams/%d/cliproxy/credentials/download", id)
	download := func(names ...string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string][]string{"names": names})
		return proxyAdminRequest(router, "POST", path, string(body), true)
	}
	revision := manager.Revision()
	single := download(name)
	disposition, params, err := mime.ParseMediaType(single.Header().Get("Content-Disposition"))
	if single.Code != 200 || err != nil || disposition != "attachment" || params["filename"] != name ||
		!strings.HasPrefix(single.Header().Get("Content-Type"), "application/json") ||
		single.Header().Get("Cache-Control") != "no-store" || single.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("invalid attachment: %d %v", single.Code, single.Header())
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(single.Body.Bytes(), &doc) != nil || string(doc["access_token"]) != `"PRIVATE-A"` ||
		string(doc["refresh_token"]) != `"PRIVATE-R"` || string(doc["account_id"]) != "9007199254740993" ||
		string(doc["disabled"]) != "true" || doc["proxy_url"] != nil || doc[migrationMarker] != nil {
		t.Fatal("credential fields changed or private pool settings were included")
	}
	multiple := download(name, "vertex.json")
	if multiple.Code != 200 || multiple.Header().Get("Content-Type") != "application/zip" || multiple.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid ZIP response: %d %v", multiple.Code, multiple.Header())
	}
	z, err := zip.NewReader(bytes.NewReader(multiple.Body.Bytes()), int64(multiple.Body.Len()))
	if err != nil || len(z.File) != 2 {
		t.Fatal("expected an archive of exactly the selected files")
	}
	if z.File[0].Name != name || z.File[1].Name != "vertex.json" {
		t.Fatal("archive names do not match the selection")
	}
	for _, entry := range z.File {
		f, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || !json.Valid(data) {
			t.Fatal("invalid credential in ZIP")
		}
		switch entry.Name {
		case name:
			if !bytes.Equal(data, single.Body.Bytes()) {
				t.Fatal("inconsistent single and batch downloads")
			}
		case "vertex.json":
			if !bytes.Contains(data, []byte("PRIVATE-B")) {
				t.Fatal("service account key missing")
			}
		}
	}
	files, err := manager.ReadCredentials()
	if err != nil || string(files[name]) != raw || manager.Running() || manager.Status().AutoStart || manager.Revision() != revision {
		t.Fatal("download mutated the credential or the stopped pool")
	}

	if err := manager.SeedCredentials(map[string]json.RawMessage{
		"broken.json": json.RawMessage(`{"access_token":"PRIVATE-D"`),
		"large.json":  json.RawMessage(`{"extra":"` + strings.Repeat("x", 2<<20) + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if result := download(name); result.Code != 200 {
		t.Fatal("an unrelated invalid file blocked a valid download")
	}
	for _, tc := range []struct {
		names []string
		code  int
	}{
		{nil, 400}, {make([]string, 101), 400}, {[]string{"../state.json"}, 400},
		{[]string{`..\state.json`}, 400}, {[]string{"bad\r\n.json"}, 400},
		{[]string{name, name}, 400}, {[]string{name, "missing.json"}, 404},
		{[]string{name, "broken.json"}, 422}, {[]string{"large.json"}, 422},
	} {
		result := download(tc.names...)
		if result.Code != tc.code || result.Header().Get("Content-Disposition") != "" ||
			!json.Valid(result.Body.Bytes()) || strings.Contains(result.Body.String(), "PRIVATE") {
			t.Fatalf("unsafe or unexpected download error: got %d, want %d", result.Code, tc.code)
		}
	}
	const request = `{"names":["vertex.json"]}`
	if got := proxyAdminRequest(router, "POST", path, request, false); got.Code != 401 {
		t.Fatal("unauthenticated download allowed")
	}
	if got := proxyAdminRequest(router, "POST", "cliproxy/credentials/download", request, true); got.Code != 404 {
		t.Fatal("download exposed outside a managed pool")
	}
	req := httptest.NewRequest("POST", adminPath+"/api/"+path, strings.NewReader(request))
	req.Header.Set("Authorization", "Bearer "+makeAdminToken())
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 415 {
		t.Fatal("simple cross-origin form request accepted")
	}
	t.Run("reject symlinks", func(t *testing.T) {
		var root string
		if err := db.QueryRow("SELECT data_dir FROM cliproxy_pools WHERE upstream_id=?", id).Scan(&root); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "state.json"), filepath.Join(root, "auths", "link.json")); err != nil {
			t.Skipf("cannot create test symlink: %v", err)
		}
		if result := download("link.json"); result.Code != 404 || result.Header().Get("Content-Disposition") != "" {
			t.Fatal("a link to private pool state was accepted")
		}
	})
}
