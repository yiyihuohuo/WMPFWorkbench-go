package macpreview

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Log actual process invocations. This stub reads stdin to EOF and never runs
// project code. The second branch models a JS module with a JSON dependency.
func countingCompiler(t *testing.T) (string, func() string) {
	t.Helper()
	dir := t.TempDir()
	const script = `#!/bin/sh
data=$(cat)
printf '%s\n' "${1:-compile}" >> "${0%/*}/calls"
case "$1" in
  --bundle-all)
    case "$data" in
      *lib.js*) echo '{"compiled":false,"dependencies":{"Scripts":{"home.js":["./lib.js"]},"Templates":{}}}' ;;
      *) echo '{"compiled":true,"html":"<p>home</p>"}' ;;
    esac ;;
  --dependencies) echo '{"Scripts":{"lib.js":["./value.json"]},"Templates":{}}' ;;
  *) printf '%s' "$data" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "TemplateCompiler"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, func() string {
		t.Helper()
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(calls)), " ")
	}
}

func TestCompileCacheBundle(t *testing.T) {
	res, calls := countingCompiler(t)
	dir := writeTestProject(t, map[string]string{
		"app.json": `{"pages":["home"]}`, "home.js": "Page({})", "home.wxml": "<view/>",
	})
	compile := func(path string, want int) {
		t.Helper()
		doc, err := compileLaunch(context.Background(), res, dir, "", path)
		if err != nil || string(doc.html) != "<p>home</p>" {
			t.Fatal(err, string(doc.html))
		}
		if got := calls(); got != strings.TrimSpace(strings.Repeat("--bundle-all ", want)) {
			t.Fatalf("compiler calls = %q, want %d bundles", got, want)
		}
	}
	compile("", 1)
	compile("", 1)
	compile("home?x=1", 2)
	compile("home?x=1", 2)
	for i, path := range []string{filepath.Join(dir, "home.wxml"), filepath.Join(res, "acorn.js"), filepath.Join(res, "encoding.js")} {
		if err := os.WriteFile(path, []byte("<text/>"), 0600); err != nil {
			t.Fatal(err)
		}
		compile("home?x=1", 3+i)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := compileLaunch(ctx, res, dir, "", "home?x=1"); err != context.Canceled {
		t.Fatalf("cancelled compile = %v", err)
	}
}

func TestCompileCacheRechecksDependencies(t *testing.T) {
	res, calls := countingCompiler(t)
	dir := writeTestProject(t, map[string]string{
		"app.json": `{"pages":["home"]}`, "home.js": `require('./lib.js')`, "home.wxml": "<view/>",
		"lib.js": `module.exports=require('./value.json')`, "value.json": "42",
	})
	compile := func() []byte {
		t.Helper()
		doc, err := compileProject(context.Background(), res, dir)
		if err != nil {
			t.Fatal(err)
		}
		return doc.html
	}
	first := compile()
	if !bytes.Equal(first, compile()) || calls() != "--bundle-all --dependencies compile" {
		t.Fatalf("warm compiler calls = %q", calls())
	}
	leaf := filepath.Join(dir, "value.json")
	if err := os.WriteFile(leaf, []byte("43"), 0600); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, compile()) || calls() != "--bundle-all --dependencies compile compile" {
		t.Fatalf("leaf change calls = %q", calls())
	}
	if err := os.WriteFile(filepath.Join(dir, "lib.js"), []byte(`exports.x=require('./value.json')`), 0600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(compile(), []byte("exports.x=")) || !strings.HasSuffix(calls(), "compile --dependencies compile") {
		t.Fatalf("module change calls = %q", calls())
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("43"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(leaf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, leaf); err != nil {
		t.Fatal(err)
	}
	if _, err := compileProject(context.Background(), res, dir); err == nil {
		t.Fatal("warm cache masked a symlink escape")
	}
}

func TestCompileCacheBoundedMRU(t *testing.T) {
	c := compilerCache{entries: make([]compilerResult, 3)}
	// Share one buffer to exercise the byte budget without allocating 33 MiB.
	html := make([]byte, 11<<20)
	for _, key := range []string{"a", "b", "c"} {
		c.store(compilerResult{key: key, html: html})
	}
	if _, ok := c.lookup("a"); ok {
		t.Fatal("retained document over HTML budget")
	}
	if _, ok := c.lookup("b"); !ok {
		t.Fatal("MRU document disappeared")
	}
	c.store(compilerResult{key: "d", html: html})
	if _, ok := c.lookup("c"); ok {
		t.Fatal("did not evict least recently used document")
	}
	if _, ok := c.lookup("b"); !ok {
		t.Fatal("lookup failed to promote document")
	}
}

// WMPF_TEST_RESOURCES is only needed for benchmarking the bundled compiler;
// this benchmark never starts a host or opens a preview window.
func BenchmarkCompileLaunchWarm(b *testing.B) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		b.Skip("requires bundled compiler")
	}
	for _, name := range []string{"direct", "dependency"} {
		b.Run(name, func(b *testing.B) {
			dir := b.TempDir()
			files := map[string]string{
				"app.json": `{"pages":["home"]}`, "home.js": "Page({})", "home.wxml": "<view/>",
			}
			if name == "dependency" {
				files["home.js"] = `Page({data:require('./lib')})`
				files["lib.js"] = `module.exports=require('./value.json')`
				files["value.json"] = `{"n":42}`
			}
			for file, data := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
					b.Fatal(err)
				}
			}
			doc, err := compileProject(context.Background(), res, dir)
			if err != nil || len(doc.html) < 1000 {
				b.Fatal(err, len(doc.html))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				next, err := compileProject(context.Background(), res, dir)
				if err != nil || !bytes.Equal(next.html, doc.html) {
					b.Fatal(err, "inconsistent output")
				}
			}
		})
	}
}

func TestCompileCacheStableComponentOrder(t *testing.T) {
	res, calls := countingCompiler(t)
	files := map[string]string{
		"app.json": `{"pages":["home"],"usingComponents":{"third":"./c","second":"./b","first":"./a"}}`,
		"home.js":  "Page({})", "home.wxml": "<view/>",
	}
	for _, name := range []string{"a", "b", "c"} {
		files[name+".js"] = "Component({})"
		files[name+".json"] = `{"component":true}`
		files[name+".wxml"] = "<view/>"
	}
	dir := writeTestProject(t, files)
	for range 12 {
		if _, err := compileProject(context.Background(), res, dir); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls(); got != "--bundle-all" {
		t.Fatalf("identical component set recompiled: %s", got)
	}
}

func TestCompileCacheSharedSourceBudget(t *testing.T) {
	res, calls := countingCompiler(t)
	// Root files fit the budget, but the subsequently loaded module exceeds it.
	chunk := strings.Repeat(" ", 1<<20)
	dir := writeTestProject(t, map[string]string{
		"app.json": `{"pages":["home"]}`,
		"app.js":   chunk, "home.js": `require('./lib.js')`, "home.wxml": chunk, "home.wxss": chunk,
		"lib.js": chunk, "value.json": "42",
	})
	for range 2 {
		if _, err := compileProject(context.Background(), res, dir); err == nil || !strings.Contains(err.Error(), "4 MiB") {
			t.Fatalf("missing shared source limit: %v", err)
		}
	}
	if got := calls(); got != "--bundle-all" {
		t.Fatalf("expected to stop before compiling dependencies: %s", got)
	}
}
