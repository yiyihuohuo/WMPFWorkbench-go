package macpreview

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProjectConfinesPageFiles(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("app.json", `{"pages":["../outside"]}`)
	if _, err := readProject(root); err == nil {
		t.Fatal("parent route accepted")
	}
	write("app.json", `{"pages":["index"]}`)
	write("index.js", "Page({})")
	write("../outside", "<view>private</view>")
	if err := os.Symlink("../outside", filepath.Join(root, "index.wxml")); err != nil {
		t.Fatal(err)
	}
	if _, err := readProject(root); err == nil {
		t.Fatal("read external symlink")
	}
	os.Remove(filepath.Join(root, "index.wxml"))
	write("index.wxml", "<view>Hello</view>")
	p, err := readProject(root)
	if err != nil || len(p.Pages) != 1 || p.Pages[0].Route != "index" || p.Pages[0].Template != "<view>Hello</view>" || p.Pages[0].Script != "Page({})" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRuntimeMissingDoesNotReportReady(t *testing.T) {
	m := New(t.TempDir(), t.TempDir())
	if err := m.Start(""); err == nil {
		t.Fatal("missing runtime accepted")
	}
	if m.Status().Running {
		t.Fatal("missing runtime left preview active")
	}
}

func TestMacEmbeddedWindow(t *testing.T) {
	resources := os.Getenv("WMPF_TEST_RESOURCES")
	if resources == "" {
		t.Skip("set WMPF_TEST_RESOURCES to run the signed native host")
	}
	m := New("/Applications/WeChat.app/Contents/MacOS", resources)
	if err := m.Start(os.Getenv("WMPF_TEST_PROJECT")); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	if err := m.Start(""); err == nil {
		t.Fatal("duplicate launch accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	for {
		s := m.Status()
		if s.Error != "" || !s.Running {
			t.Fatalf("premature exit %+v", s)
		}
		if s.Ready && s.WidgetID != "" && s.Width == 390 && s.Height == 540 {
			if (s.Engine != "webkit" && s.Engine != "wmpf") || s.AppletManagerV3 != (s.Engine == "wmpf") || s.Stage != "页面已就绪" {
				t.Fatalf("missing runtime interface or stage %+v", s)
			}
			t.Logf("ready %+v", s)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no embedded window %+v", s)
		case <-time.After(100 * time.Millisecond):
		}
	}
	m.Stop()
	if s := m.Status(); s.Running || s.Error != "" || s.Ready {
		t.Fatalf("stop %+v", s)
	}
}

func TestCompilePageFromFinder(t *testing.T) {
	resources := os.Getenv("WMPF_TEST_RESOURCES")
	if resources == "" {
		t.Skip("requires bundled compiler and built host resources")
	}
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	compiled, err := compileProject(context.Background(), resources, filepath.Join(resources, "sample"))
	if err != nil || len(compiled.html) < 1000 {
		t.Fatalf("Finder launch cannot compile page: %v", err)
	}
}

func TestWatchRequiresValidWidgetBeforeClose(t *testing.T) {
	for _, tt := range []struct {
		name, output string
		wantError    bool
	}{
		{"early close", "PREVIEW closed\n", true},
		{"zero id", "PREVIEW ready 0 390 540 0 0 1\nPREVIEW closed\n", true},
		{"normal close", "PREVIEW ready 2 390 540 0 0 1\nPREVIEW ready 2 424 569 1 1 2\nPREVIEW closed\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := New("", "")
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			err := m.watch(context.Background(), strings.NewReader(tt.output), w, []string{"home", "detail"})
			if (err != nil) != tt.wantError {
				t.Fatalf("unexpected result %v", err)
			}
			if !tt.wantError && (m.Status().Clicks != 1 || m.Status().Width != 424 || m.Status().Route != "detail" || m.Status().Depth != 2) {
				t.Fatalf("last update missing %+v", m.Status())
			}
		})
	}
}

func fakePreviewInstallation(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("WMPF_PREVIEW_ENGINE", "auto")
	base := t.TempDir()
	for _, file := range []string{"PreviewHost", "PreviewHost.plist", "TemplateCompiler", "encoding.js", "acorn.js", "template-compiler.js", "compile.js", "engine.js", "adapter.js", "page-runtime.js", "WeChatAppEx.app/Contents/Resources/WeChatAppEx Framework.framework/WeChatAppEx Framework"} {
		path := filepath.Join(base, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return New(base, base)
}

func TestRuntimeRequiresCompilerResources(t *testing.T) {
	for _, missing := range []string{"PreviewHost.plist", "TemplateCompiler", "encoding.js", "acorn.js", "template-compiler.js", "compile.js", "engine.js", "adapter.js", "page-runtime.js"} {
		t.Run(missing, func(t *testing.T) {
			m := fakePreviewInstallation(t)
			if err := m.CheckRuntime(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(m.resources, missing)); err != nil {
				t.Fatal(err)
			}
			if err := m.CheckRuntime(); err == nil || !strings.Contains(err.Error(), missing) {
				t.Fatalf("missing %s: %v", missing, err)
			}
		})
	}
}

// Desktop and stdio processes may point at different copies of the app.
// Busy must be reported synchronously, before compilation or signing.
func TestPreviewLockIsSharedAndReleased(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "WMPFWorkbench")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "preview.lock"), os.O_CREATE|os.O_RDWR|syscall.O_EXLOCK|syscall.O_NONBLOCK, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	m := fakePreviewInstallation(t)
	defer m.Stop()
	if err := m.Start(""); err == nil || m.Status().Running {
		t.Fatal("concurrent launch accepted")
	}
	lock.Close()
	for i := 0; i < 2; i++ {
		if err := m.Start(""); err != nil {
			t.Fatal(err)
		}
		m.Stop()
	}
}

func TestHostFailureIdentifiesStage(t *testing.T) {
	for _, tt := range []struct{ phase, message string }{
		{"shim", "IAppShimManager"},
		{"context", "OnContextInitialized"},
		{"widget", "OnWebViewCreated"},
		{"renderer", "页面脚本"},
		{"frame", "视口尺寸"},
	} {
		t.Run(tt.phase, func(t *testing.T) {
			m := New("", "")
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			events := "PREVIEW stage " + tt.phase + "\nPREVIEW stage unknown-private-payload\n"
			err := m.watch(context.Background(), strings.NewReader(events), w, []string{"index"})
			if err == nil || !strings.Contains(err.Error(), tt.message) || strings.Contains(err.Error(), "private-payload") {
				t.Fatalf("missing diagnostic %v", err)
			}
		})
	}
}

func TestEarlyScriptFailureOverridesWindowStage(t *testing.T) {
	m := New("", "")
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	events := "PREVIEW stage widget\nPREVIEW failure script\n"
	err := m.watch(context.Background(), strings.NewReader(events), w, []string{"home"})
	if err == nil || m.Status().Stage != "加载页面脚本" {
		t.Fatalf("wrong stage: %+v %v", m.Status(), err)
	}
}
