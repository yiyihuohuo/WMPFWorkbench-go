package macpreview

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Force fresh compiler invocations while keeping fixture setup outside the timed region.
func BenchmarkCompileLaunchCold(b *testing.B) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		b.Skip("requires bundled compiler")
	}
	for _, depth := range []int{0, 1, 4} {
		b.Run(fmt.Sprintf("modules%d", depth), func(b *testing.B) {
			dir := b.TempDir()
			files := map[string]string{
				"app.json": `{"pages":["home"]}`, "home.js": "Page({})", "home.wxml": "<view/>",
			}
			if depth > 0 {
				files["home.js"] = `Page({data:require('./lib1')})`
				for i := 1; i < depth; i++ {
					files[fmt.Sprintf("lib%d.js", i)] = fmt.Sprintf("module.exports=require('./lib%d')", i+1)
				}
				files[fmt.Sprintf("lib%d.js", depth)] = `module.exports={n:42}`
			}
			for name, src := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0600); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, cache := range []*compilerCache{&projectCache, &dependencyCache} {
					cache.mu.Lock()
					clear(cache.entries)
					cache.mu.Unlock()
				}
				doc, err := compileProject(context.Background(), res, dir)
				if err != nil || len(doc.html) < 1000 {
					b.Fatal(err, len(doc.html))
				}
			}
		})
	}
}

func TestCompilerUsesOnlyRequiredResources(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires bundled compiler")
	}
	for _, tc := range []struct {
		name, input, output string
		scripts             []string
	}{
		{"script", `{"Scripts":{"main.js":"require('./x')"},"Templates":{}}`, `{"Scripts":{"main.js":["./x"]},"Templates":{}}`, []string{"acorn.js"}},
		{"template", `{"Scripts":{},"Templates":{"main":"<include src='./foo.wxml'/>"}}`, `{"Scripts":{},"Templates":{"main":["foo"]}}`, []string{"encoding.js", "template-compiler.js"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, file := range append(tc.scripts, "TemplateCompiler", "compile.js") {
				src, err := os.ReadFile(filepath.Join(res, file))
				if err != nil {
					t.Fatal(err)
				}
				if file == "encoding.js" {
					// Exercise the fallback used by older JavaScriptCore releases
					// even if this machine supports native Base64 decoding.
					src = append([]byte("Uint8Array.fromBase64 = undefined;\n"), src...)
				}
				if err := os.WriteFile(filepath.Join(dir, file), src, 0700); err != nil {
					t.Fatal(err)
				}
			}
			output, err := runCompilerRaw(context.Background(), dir, []byte(tc.input), "--dependencies")
			if err != nil || string(output) != tc.output {
				t.Fatalf("dependency output %q, error %v", output, err)
			}
		})
	}
}
