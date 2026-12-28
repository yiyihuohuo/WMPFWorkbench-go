package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/macpreview"
)

func analysisDesktopFixture(t *testing.T, name, appid string) string {
	t.Helper()
	dir := localFixture(t, name, appid)
	js := strings.Join([]string{
		`const u = "https://service.local.test/api/v2/profile";`,
		`const key = "AKIA1111222233334444";`,
		`Page({ onTap() { wx.request({ url: "https://service.local.test/api/v2/profile" }); wx.cloud.callFunction({ name: "getProfile" }); } });`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "src", "home.js"), []byte(js), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "home.wxml"), []byte(`<button bindtap="onTap">查看</button>`), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func analysisClient(t *testing.T, d *MacDesktop, forbiddenPaths ...string) (*mcp.ClientSession, func(string, map[string]any, bool) map[string]any) {
	t.Helper()
	ctx := context.Background()
	server, err := d.previewServer()
	if err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	sc, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sc.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "analysis-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, func(tool string, args map[string]any, fail bool) map[string]any {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if fail && err != nil && (strings.Contains(err.Error(), "invalid params") || strings.Contains(err.Error(), "unknown tool")) {
			return nil
		}
		if err != nil || r.IsError != fail {
			t.Fatalf("%s %+v %v", tool, r, err)
		}
		raw, _ := json.Marshal(r.StructuredContent)
		text := string(raw)
		for _, p := range append([]string{"/var/", "/Users/", "/private/"}, forbiddenPaths...) {
			if p != "" && strings.Contains(text, p) {
				t.Fatalf("host path %q leaked in %s: %s", p, tool, text)
			}
		}
		var out map[string]any
		if !fail {
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
}

func TestMacAnalysisAndScanMCPTools(t *testing.T) {
	root := t.TempDir()
	proj := analysisDesktopFixture(t, "分析项目", "wx2222333344445555")
	d := &MacDesktop{
		preview: macpreview.New(root, root),
		cfg:     config.New(filepath.Join(root, "config.json")),
		dataDir: root,
		project: proj,
	}
	_, call := analysisClient(t, d, root, proj)

	// extract_api_surface with page_map
	api := call("extract_api_surface", map[string]any{"include_page_map": true}, false)
	if api["appid"] != "wx2222333344445555" || api["request_urls_total"] != float64(1) || api["cloud_functions_total"] != float64(1) || api["page_map_count"] != float64(2) {
		t.Fatalf("unexpected api surface: %+v", api)
	}
	// Reject unknown/arbitrary path param
	call("extract_api_surface", map[string]any{"path": "/etc/passwd"}, true)

	// scan.rules list + add + update + remove
	rulesResp := call("scan.rules", map[string]any{"action": "list"}, false)
	if rules, ok := rulesResp["rules"].([]any); !ok || len(rules) < 20 {
		t.Fatalf("unexpected default rules: %+v", rulesResp)
	}
	added := call("scan.rules", map[string]any{"action": "add", "name": "mac-custom", "pattern": `MAC_SECRET_[0-9]+`, "severity": "high"}, false)
	ruleID := added["rule"].(map[string]any)["id"].(string)
	if ruleID == "" {
		t.Fatal(added)
	}

	// scan.report before scan
	rep := call("scan.report", map[string]any{}, false)
	if rep["exists"] != false {
		t.Fatalf("unexpected report before scan: %+v", rep)
	}

	// scan.run (reject arbitrary path param)
	call("scan.run", map[string]any{"path": proj}, true)
	scan := call("scan.run", map[string]any{}, false)
	if scan["ok"] != true || scan["count"].(float64) < 1 || scan["report_available"] != true {
		t.Fatalf("unexpected scan.run: %+v", scan)
	}
	rep = call("scan.report", map[string]any{}, false)
	if rep["exists"] != true || rep["size"].(float64) <= 0 {
		t.Fatalf("unexpected scan.report after scan: %+v", rep)
	}
	if !d.HasScanReport() {
		t.Fatal("desktop HasScanReport returned false")
	}

	// Desktop bindings
	if summary, err := d.ScanRulesSummary(); err != nil || summary["total"] < 20 || summary["enabled"] < 20 {
		t.Fatalf("unexpected rules summary: %+v %v", summary, err)
	}
	if deskAPI, err := d.AnalyzeCurrentProject(); err != nil || deskAPI["request_urls_total"] != 1 {
		t.Fatalf("unexpected desktop AnalyzeCurrentProject: %+v %v", deskAPI, err)
	}
	if deskScan, err := d.ScanCurrentProject(); err != nil || deskScan.Count < 1 {
		t.Fatalf("unexpected desktop ScanCurrentProject: %+v %v", deskScan, err)
	}

	// Update and remove custom rule
	call("scan.rules", map[string]any{"action": "update", "id": ruleID, "enabled": false}, false)
	call("scan.rules", map[string]any{"action": "remove", "id": ruleID}, false)

	// applet.trace on idle session
	tr := call("applet.trace", map[string]any{"action": "list"}, false)
	if tr["ok"] != true || tr["count"] != float64(0) {
		t.Fatalf("unexpected trace: %+v", tr)
	}
	call("applet.trace", map[string]any{"action": "invalid"}, true)

	// applet.recon requires ready session
	call("applet.recon", map[string]any{}, true)

	// console.list / wxapi.list validate inputs and require active session
	call("console.list", map[string]any{"level": "bogus"}, true)
	call("console.list", map[string]any{}, true)
	call("wxapi.list", map[string]any{}, true)
}

func TestMacAnalysisDisabledToolsRespected(t *testing.T) {
	root := t.TempDir()
	proj := analysisDesktopFixture(t, "禁用测试", "wx3333444455556666")
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcp_enabled":true,"disabled_tools":["scan.run","extract_api_surface"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	d := &MacDesktop{preview: macpreview.New(root, root), cfg: config.New(cfgPath), dataDir: root, project: proj}
	cs, call := analysisClient(t, d, root, proj)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "scan.run" || tool.Name == "extract_api_surface" {
			t.Fatalf("disabled tool still registered: %s", tool.Name)
		}
	}
	rep := call("scan.report", map[string]any{}, false)
	if rep["ok"] != true {
		t.Fatal(rep)
	}
}

func makeMiniWxapkg(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	type item struct {
		name string
		data []byte
	}
	var list []item
	for k, v := range files {
		list = append(list, item{name: k, data: v})
	}
	var idx bytes.Buffer
	_ = binary.Write(&idx, binary.BigEndian, uint32(len(list)))
	var namesSize uint32
	for _, it := range list {
		namesSize += 4 + uint32(len(it.name)) + 8
	}
	indexLen := 4 + namesSize
	bodyOffset := 14 + indexLen
	var body bytes.Buffer
	for _, it := range list {
		_ = binary.Write(&idx, binary.BigEndian, uint32(len(it.name)))
		idx.WriteString(it.name)
		_ = binary.Write(&idx, binary.BigEndian, bodyOffset+uint32(body.Len()))
		_ = binary.Write(&idx, binary.BigEndian, uint32(len(it.data)))
		body.Write(it.data)
	}
	var out bytes.Buffer
	out.WriteByte(0xBE)
	_ = binary.Write(&out, binary.BigEndian, uint32(0))
	_ = binary.Write(&out, binary.BigEndian, indexLen)
	_ = binary.Write(&out, binary.BigEndian, uint32(body.Len()))
	out.WriteByte(0xED)
	out.Write(idx.Bytes())
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestMacMCPControlledUnpackAndAuditChain(t *testing.T) {
	root := t.TempDir()
	appid := "wx4444555566667777"
	dlDir := filepath.Join(root, "mac-login", "workspace", "downloads", appid)
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pkg := makeMiniWxapkg(t, map[string][]byte{
		"app-config.json": []byte(`{"pages":["pages/index/index.html"]}`),
		"app-service.js":  []byte(`wx.request({url:"https://audit.example.test/v1/orders"});const k="AKIA1111222233334444";`),
	})
	if err := os.WriteFile(filepath.Join(dlDir, "__APP__.wxapkg"), pkg, 0o600); err != nil {
		t.Fatal(err)
	}
	proj := analysisDesktopFixture(t, "基础项目", "wx3333444455556666")
	d := &MacDesktop{
		preview: macpreview.New(root, root),
		cfg:     config.New(filepath.Join(root, "config.json")),
		dataDir: root,
		project: proj,
	}
	d.accounts.home = filepath.Join(root, "mac-login")
	_, call := analysisClient(t, d, root, proj)

	// Path traversal and invalid appid must be rejected.
	call("unpack_wxapkg", map[string]any{"appid": appid, "relative_path": "../escape.wxapkg"}, true)
	call("unpack_wxapkg", map[string]any{"appid": "../../etc"}, true)

	// Controlled unpack from downloads/<appid> returns a session-scoped project_id.
	unpacked := call("unpack_wxapkg", map[string]any{"appid": appid}, false)
	if unpacked["ok"] != true || unpacked["file_count"] != float64(2) {
		t.Fatalf("unexpected unpack result: %+v", unpacked)
	}
	unpackedID, _ := unpacked["project_id"].(string)
	if !strings.HasPrefix(unpackedID, "unpacked-") {
		t.Fatalf("unexpected unpacked project_id: %q", unpackedID)
	}

	// Chain extract_api_surface and scan.run directly on unpacked project_id!
	apiRes := call("extract_api_surface", map[string]any{"project_id": unpackedID}, false)
	if apiRes["wx_api_urls_total"] != float64(1) {
		t.Fatalf("expected 1 wx_api_url in unpacked pkg: %+v", apiRes)
	}
	scanRes := call("scan.run", map[string]any{"project_id": unpackedID}, false)
	if scanRes["count"].(float64) < 1 {
		t.Fatalf("expected >=1 finding in unpacked pkg: %+v", scanRes)
	}

	// Also verify release-*/original_wxapkg/<appid>/wxapkg auto-discovery takes precedence.
	relAppID := "wx9988776655443322"
	relDir := filepath.Join(root, "mac-login", "workspace", "release-test123", "original_wxapkg", relAppID, "wxapkg")
	if err := os.MkdirAll(relDir, 0o700); err != nil {
		t.Fatal(err)
	}
	relPkg := makeMiniWxapkg(t, map[string][]byte{
		"app-config.json": []byte(`{"pages":["pages/home/index.html"]}`),
		"app-service.js":  []byte(`define("pages/home/index.js", function(require, module, exports){ wx.request({url:"https://release-link.example.test/v1"}); });`),
	})
	if err := os.WriteFile(filepath.Join(relDir, "__APP__.wxapkg"), relPkg, 0o600); err != nil {
		t.Fatal(err)
	}
	unpackedRel := call("unpack_wxapkg", map[string]any{"appid": relAppID}, false)
	if unpackedRel["ok"] != true || unpackedRel["split_modules"] != float64(1) {
		t.Fatalf("expected release dir auto-discovery + 1 split module: %+v", unpackedRel)
	}
}

func TestHARPanelPreview(t *testing.T) {
	res := macpreview.HARCorrelationResult{TotalHAREntries: 222, ConfirmedCount: 100, LiveOnlyCount: 61,
		ConfirmedStaticAndLive: make([]macpreview.HAREndpoint, 100), LiveOnly: make([]macpreview.HAREndpoint, 61)}
	res.ConfirmedStaticAndLive[59].Count = 7
	res.LiveOnly[59].Count = 4
	p := harPanelPreview(res)
	if p.TotalHAREntries != 222 || p.ConfirmedCount != 100 || p.LiveOnlyCount != 61 || len(p.ConfirmedStaticAndLive) != 60 || len(p.LiveOnly) != 60 || p.ConfirmedStaticAndLive[59].Count != 7 || p.LiveOnly[59].Count != 4 {
		t.Fatal("panel must preserve totals and the first 60 entries of each sorted group")
	}
	if len(res.ConfirmedStaticAndLive) != 100 || len(res.LiveOnly) != 61 {
		t.Fatal("full result changed")
	}
}

func BenchmarkHARPanelJSON(b *testing.B) {
	ep := macpreview.HAREndpoint{Method: "GET", URL: "https://api.example.test/dynamic/resource/00000", Host: "api.example.test", Path: "/dynamic/resource/00000", Statuses: []int{200}, Count: 1, Grade: "confirmed"}
	full := macpreview.HARCorrelationResult{TotalHAREntries: 10000, UniqueLiveEndpoints: 10000, LiveOnlyCount: 10000, LiveOnly: make([]macpreview.HAREndpoint, 10000)}
	for i := range full.LiveOnly {
		full.LiveOnly[i] = ep
	}
	for _, tc := range []struct {
		name string
		res  macpreview.HARCorrelationResult
	}{{"full", full}, {"panel", harPanelPreview(full)}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var data []byte
			for b.Loop() {
				var err error
				if data, err = json.Marshal(tc.res); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(data)), "bytes/response")
		})
	}
}
