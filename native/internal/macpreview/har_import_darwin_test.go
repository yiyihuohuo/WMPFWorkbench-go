package macpreview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func harFixtureFile(t testing.TB, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHARImportBoundaries(t *testing.T) {
	dir := t.TempDir()
	harFixtureFile(t, dir, "app.json", `{"pages":["pages/home"]}`)
	folder := t.TempDir()
	for _, raw := range []string{
		`{}`, `[]`, `{"log":null}`, `{"log":{"entries":null}}`, `{"log":{"entries":{}}}`,
		`{"log":{"entries":[]}} {}`, `{"log":{"entries":[{"request":{}}`, `{"log":{"entries":[false]}}`,
		`{"log":{"entries":[]},"extra":[invalid]}`, `{"log":{"entries":[{"response":{"status":"200"}}]}}`,
	} {
		f := harFixtureFile(t, folder, "bad.har", raw)
		if _, err := CorrelateHARWithProject(f, dir); err == nil {
			t.Errorf("malformed HAR was accepted: %q", raw)
		}
	}
	f := harFixtureFile(t, folder, "empty.har", `{"extra": true, "Log":{"pages":[{}],"ENTRIES":[], "creator":{}}} `)
	res, err := CorrelateHARWithProject(f, dir)
	if err != nil || res.TotalHAREntries != 0 || res.ConfirmedStaticAndLive == nil || res.LiveOnly == nil {
		t.Fatalf("empty HAR: %+v / %v", res, err)
	}
	if err := os.Truncate(f, maxHARBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := CorrelateHARWithProject(f, dir); err == nil {
		t.Error("oversized HAR was accepted")
	}
}

func TestHARImportGrouping(t *testing.T) {
	dir := t.TempDir()
	harFixtureFile(t, dir, "app.json", `{"pages":["pages/home"]}`)
	harFixtureFile(t, dir, "app.js", `
    const urls=["https://api.example.test","https://api.example.test/orders","https://api.example.test/orders/list","https://api.example.test/users"];
  `)
	f := harFixtureFile(t, t.TempDir(), "test.har", `{
    "extra":{"entries":[{}]},
    "log":{"pages":[{}],"entries":[
      {"request":{"method":"post","url":"http://API.example.test/orders/next?secret","headers":[{"value":"secret"}]},"response":{"status":204}},
      {"request":{"method":" POST ","url":"http://api.example.test/orders/next#secret"},"response":{"status":200}},
      {"request":{"method":"POST","url":"http://api.example.test/orders/next"}},
      {"request":{"method":"POST","url":"http://api.example.test/orders/next"},"response":{"status":200}},
      {"request":{"method":"POST","url":"http://api.example.test/orders/next"},"response":{"status":400}},
      {"request":{"url":"https://api.example.test"}},
      {"request":{"url":"https://api.example.test/other"}},
      {"request":{"url":"https://else.example.test/orders"}},
      {"request":{"url":"data:secret"}},{},null
    ],"comment":"secret"},"other":[false]
  }`)
	res, err := CorrelateHARWithProject(f, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalHAREntries != 11 || res.UniqueLiveEndpoints != 4 || res.ConfirmedCount != 2 || res.LiveOnlyCount != 2 {
		t.Fatalf("unexpected totals: %+v", res)
	}
	p := res.ConfirmedStaticAndLive[0]
	if p.Method != "POST" || p.URL != "http://api.example.test/orders/next" || p.Count != 5 || !slices.Equal(p.Statuses, []int{200, 204, 400}) {
		t.Errorf("bad aggregate: %+v", p)
	}
	if root := res.ConfirmedStaticAndLive[1]; root.Method != "GET" || root.Path != "/" || root.Statuses == nil || len(root.Statuses) != 0 {
		t.Errorf("stale entry: %+v", root)
	}
	if out, err := json.Marshal(res); err != nil || strings.Contains(string(out), "secret") {
		t.Fatal("unexpected HAR metadata in result")
	}
}

// Keep the archive outside the project tree and exclude fixture generation from timing.
func BenchmarkCorrelateHAR(b *testing.B) {
	for _, tc := range []struct {
		name            string
		n, unique, body int
	}{
		{"Repeated", 20000, 16, 0},
		{"Distinct", 10000, 10000, 0},
		{"LargeBodies", 1024, 16, 8192},
	} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			harFixtureFile(b, dir, "app.json", `{"pages":["pages/home"]}`)
			var src, doc strings.Builder
			for i := 0; i < 200; i++ {
				fmt.Fprintf(&src, "const p%d = \"https://api.example.test/static/%03d\";\n", i, i)
			}
			harFixtureFile(b, dir, "app.js", src.String())
			doc.WriteString(`{"log":{"version":"1.2","entries":[`)
			body := strings.Repeat("x", tc.body)
			for i := 0; i < tc.n; i++ {
				if i > 0 {
					doc.WriteByte(',')
				}
				fmt.Fprintf(&doc, `{"request":{"method":"GET","url":"https://api.example.test/dynamic/resource/%05d?q=%d"},"response":{"status":200,"content":{"text":"%s"}}}`, i%tc.unique, i, body)
			}
			doc.WriteString(`]}}`)
			path := harFixtureFile(b, b.TempDir(), "fixture.har", doc.String())
			b.SetBytes(int64(doc.Len()))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				res, err := CorrelateHARWithProject(path, dir)
				if err != nil || res.TotalHAREntries != tc.n || res.LiveOnlyCount != tc.unique || res.StaticCandidateTotal != 200 {
					b.Fatalf("invalid result: %d entries / %d unique / %d static: %v", res.TotalHAREntries, res.LiveOnlyCount, res.StaticCandidateTotal, err)
				}
			}
		})
	}
}

func TestHARIndexMatchesDirectComparison(t *testing.T) {
	paths := []string{"/", "/", "/a", "/abc", "/abd", "/abc", "/b/test", "/z/child", "/z", "/你好"}
	var rows []any
	for _, p := range paths {
		rows = append(rows, []any{"https://api.example.test" + p})
	}
	index, total := newHARPathIndex(rows)
	if total != len(paths) {
		t.Fatalf("candidate count changed: %d", total)
	}
	for _, path := range []string{"/", "/0", "/a", "/abe", "/abc", "/ab", "/b", "/b/test", "/b/testing", "/c", "/z/next", "/你好/1"} {
		want := slices.ContainsFunc(paths, func(p string) bool { return path == p || p != "/" && strings.HasPrefix(path, p) })
		if index.matches("api.example.test", path) != want || index.matches("else.example.test", path) {
			t.Errorf("unexpected match for %q", path)
		}
	}
}

func TestHARGroupMethodOrder(t *testing.T) {
	dir := t.TempDir()
	harFixtureFile(t, dir, "app.json", `{"pages":["pages/home"]}`)
	f := harFixtureFile(t, t.TempDir(), "methods.har", `{"log":{"entries":[
    {"request":{"method":"POST","url":"https://user:secret@api.example.test/test?key=value"}},
    {"request":{"method":"GET","url":"https://api.example.test/test#other"}}
  ]}}`)
	res, err := CorrelateHARWithProject(f, dir)
	if err != nil || len(res.LiveOnly) != 2 {
		t.Fatal(err, res.LiveOnly)
	}
	for i, method := range []string{"GET", "POST"} {
		if ep := res.LiveOnly[i]; ep.URL != "https://api.example.test/test" || ep.Method != method || ep.Host != "api.example.test" || ep.Path != "/test" {
			t.Errorf("bad endpoint: %+v", ep)
		}
	}
}
