package macpreview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wmpfworkbench/internal/dynamic"
	"wmpfworkbench/internal/source"
)

func analysisFixture(t *testing.T) (projectDir, outsideSecret string) {
	t.Helper()
	outer := t.TempDir()
	outsideSecret = filepath.Join(outer, "outside.js")
	if err := os.WriteFile(outsideSecret, []byte(`const leaked = "AKIA1234567890ABCDEF"; const url = "https://escaped.invalid/secret";`), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(outer, "proj")
	if err := os.MkdirAll(filepath.Join(dir, "src", "pages", "home"), 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"project.config.json": `{"miniprogramRoot":"src/","appid":"wx1111222233334444","projectname":"审计<测试>"}`,
		"src/app.json":        `{"pages":["pages/home/home"],"window":{"navigationBarTitleText":"首页"}}`,
		"src/pages/home/home.wxml": `<view><button bindtap="doSubmit" open-type="getPhoneNumber">提交</button></view>`,
		"src/pages/home/home.js": strings.Join([]string{
			`const endpoint = "https://api.example.test/v1/orders?page=1";`,
			`const related = "wxaaaabbbbccccdddd";`,
			`const envCfg = { environment: "prod-env-01" };`,
			`const noiseToken = { token: "/1/wechatApp/getAccessToken" };`,
			`const awsKey = "AKIA9999888877776666";`,
			`const appSecret = "0123456789abcdef0123456789abcdef";`,
			`Page({`,
			`  doSubmit() {`,
			`    wx.request({ url: "https://api.example.test/v1/orders" });`,
			`    wx.cloud.callFunction({ name: "submitOrder", data: {} });`,
			`  }`,
			`});`,
		}, "\n"),
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink inside the project pointing outside must never be read.
	if err := os.Symlink(outsideSecret, filepath.Join(dir, "src", "escape.js")); err != nil {
		t.Fatal(err)
	}
	return dir, outsideSecret
}

func TestAnalyzeProjectConfinedAndPageMap(t *testing.T) {
	dir, _ := analysisFixture(t)
	res, err := AnalyzeProject(dir, 50, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if res["appid"] != "wx1111222233334444" || res["name"] != "审计<测试>" || res["grade"] != "candidate" {
		t.Fatal(res)
	}
	if res["request_urls_total"] != 1 || res["wx_api_urls_total"] != 1 || res["cloud_functions_total"] != 1 {
		t.Fatalf("unexpected totals: %+v", res)
	}
	// Verify symlinked external file was NOT scanned.
	urls := res["request_urls"].([]any)
	if len(urls) != 1 || urls[0].([]any)[0] != "https://api.example.test/v1/orders" {
		t.Fatalf("unexpected request_urls: %+v", urls)
	}
	envs := res["cloud_env"].([]string)
	if len(envs) != 1 || envs[0] != "prod-env-01" {
		t.Fatalf("unexpected cloud_env: %+v", envs)
	}
	related := res["related_appids"].([]string)
	if len(related) != 1 || related[0] != "wxaaaabbbbccccdddd" {
		t.Fatalf("unexpected related_appids: %+v", related)
	}
	pm := res["page_map"].([]source.PageEntry)
	if len(pm) != 1 || pm[0].Route != "pages/home/home" || len(pm[0].Handlers) != 1 || pm[0].Handlers[0] != "doSubmit" || len(pm[0].OpenTypes) != 1 || pm[0].OpenTypes[0] != "getPhoneNumber" || len(pm[0].CloudFuncs) != 1 || pm[0].CloudFuncs[0] != "submitOrder" {
		t.Fatalf("unexpected page_map: %+v", pm)
	}
	if _, err := AnalyzeProject(dir, 201, 0, false); err == nil {
		t.Fatal("accepted oversized limit")
	}
	if _, err := AnalyzeProject(dir, 10, -1, false); err == nil {
		t.Fatal("accepted negative offset")
	}
}

func TestScanProjectConfinedAndReportEscaping(t *testing.T) {
	dir, _ := analysisFixture(t)
	dyn := dynamic.New(t.TempDir(), nil)
	raw, err := dyn.ScanRules(map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	rules := raw.(map[string]any)["rules"].([]dynamic.ScanRule)
	res, err := ScanProject(dir, rules)
	if err != nil {
		t.Fatal(err)
	}
	if res.AppID != "wx1111222233334444" || res.FilesScanned < 3 || res.Summary.High < 2 {
		t.Fatalf("unexpected scan result: %+v", res)
	}
	for _, f := range res.Findings {
		if strings.Contains(f.Match, "AKIA1234567890ABCDEF") {
			t.Fatalf("symlink escape read external file: %+v", f)
		}
		if strings.Contains(f.Match, "getAccessToken") {
			t.Fatalf("noise filter failed: %+v", f)
		}
		if filepath.IsAbs(f.FileDisplay) || strings.Contains(f.FileDisplay, dir) {
			t.Fatalf("host path leaked into FileDisplay: %s", f.FileDisplay)
		}
	}
	report := filepath.Join(t.TempDir(), "scan-report.html")
	if err := WriteScanReport(report, res); err != nil {
		t.Fatal(err)
	}
	htmlBytes, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	if strings.Contains(html, dir) || strings.Contains(html, "审计<测试>") || !strings.Contains(html, "审计&lt;测试&gt;") {
		t.Fatalf("report leaked path or failed escaping: %s", html[:min(len(html), 600)])
	}
}

func TestManagerTraceBoundsAndClear(t *testing.T) {
	m := New(t.TempDir(), t.TempDir())
	m.mu.Lock()
	m.state = Status{Running: true, Ready: true, SessionID: "mac-trace-1", AppID: "touristappid", Route: "pages/index/index", Depth: 1}
	for i := 0; i < maxTraceEntries+15; i++ {
		m.recordTrace(TraceEntry{Action: "applet.act", Method: "tap", OK: true})
	}
	m.mu.Unlock()
	entries, s, err := m.Trace("mac-trace-1", 10)
	if err != nil || s.SessionID != "mac-trace-1" || len(entries) != 10 || entries[len(entries)-1].Seq != maxTraceEntries+15 {
		t.Fatalf("unexpected trace: %v %+v", err, entries)
	}
	if _, _, err := m.Trace("stale", 10); err == nil {
		t.Fatal("accepted stale session")
	}
	if err := m.ClearTrace("mac-trace-1"); err != nil {
		t.Fatal(err)
	}
	entries, _, err = m.Trace("mac-trace-1", 10)
	if err != nil || len(entries) != 0 {
		t.Fatalf("trace not cleared: %+v %v", entries, err)
	}
}
