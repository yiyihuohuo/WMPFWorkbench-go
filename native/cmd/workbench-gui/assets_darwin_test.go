package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"wmpfworkbench/internal/macpreview"
)

func TestMacDesktopAssets(t *testing.T) {
	d := &MacDesktop{preview: macpreview.New(t.TempDir(), t.TempDir())}
	serve := d.macDesktopAssets(http.NotFoundHandler())
	for _, path := range []string{"/", "/index.html?rev=1", "/js/mac-preview.js"} {
		rr := httptest.NewRecorder()
		serve.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
		if path == "/js/mac-preview.js" {
			if rr.Code != 404 {
				t.Fatal("middleware must forward asset requests")
			}
			continue
		}
		page := rr.Body.String()
		if rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("snapshot may be cached")
		}
		_, rest, ok := strings.Cut(page, `id="mac-startup">`)
		raw, _, end := strings.Cut(rest, "</script>")
		if !ok || !end {
			t.Fatal("missing startup slot")
		}
		if path == "/" {
			var data struct {
				Architecture      string
				PreferredEngine   string
				FirstProject      LocalProjectRow
				FirstStatus       *macpreview.Status
				HasAccountService *bool
			}
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				t.Fatal(err)
			}
			if data.Architecture != d.Architecture() || data.PreferredEngine != d.PreviewEngine() || data.FirstProject != d.DisplayProject() || data.FirstStatus == nil || *data.FirstStatus != d.PreviewStatus() || data.HasAccountService == nil || *data.HasAccountService {
				t.Fatal("snapshot disagrees with live IPC")
			}
		} else if raw != "" {
			t.Fatal("reload must fetch fresh data via IPC")
		}
		t.Logf("%s: %d B", path, len(page))
		if rr.Code != 200 || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/html") || strings.Contains(page, "./js/dynamic/") {
			t.Fatalf("%s: macOS loaded Windows scripts or lost HTML", path)
		}
		for _, gone := range []string{"windows-only:", "./css/dynamic.css", "sessionBody", "function renderAccounts(", "function tickQR(", "$('svcStart')", "const searchWaiters"} {
			if strings.Contains(page, gone) {
				t.Errorf("%s contains Windows-only %q", path, gone)
			}
		}
		for _, v := range []string{"./js/mac-preview.js", "page-overview", "page-dynamic", "page-search", "page-accounts", "page-tools", "function refreshLogs(", "function initTheme(", "api.ExportDiagnostics()", "function updateNavLabels(", "nav(button.dataset.page)", "./css/nav.css", "mac:desktop-ready", "</body>", "</html>"} {
			if !strings.Contains(page, v) {
				t.Fatalf("%s: missing %q", path, v)
			}
		}
	}
	shared, err := assets.ReadFile("frontend/dist/index.html")
	if err != nil || !strings.Contains(string(shared), "./js/dynamic/index.js") {
		t.Fatal("missing shared Windows entry")
	}
}

func TestMacDesktopConcurrentInitialRequests(t *testing.T) {
	t.Setenv("WMPF_PREVIEW_ENGINE", `</script><script>bad()</script>`)
	d := &MacDesktop{preview: macpreview.New(t.TempDir(), t.TempDir())}
	serve := d.macDesktopAssets(http.NotFoundHandler())
	var wg sync.WaitGroup
	results := make(chan string, 8)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			serve.ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
			results <- rr.Body.String()
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for page := range results {
		if strings.Contains(page, "<script>bad()") {
			t.Fatal("unsafe JSON in HTML")
		}
		if strings.Contains(page, `"firstProject":`) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("got %d snapshots, want 1", count)
	}
}

func TestMacDesktopNoLocalPathsInHTML(t *testing.T) {
	dir := t.TempDir()
	d := &MacDesktop{preview: macpreview.New(dir, dir), project: dir}
	if data := d.initialDesktopJSON(); len(data) > 0 {
		t.Fatal("local selection must use live IPC")
	}
}
