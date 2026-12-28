package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/macpreview"
)

func TestMacPreviewStdio(t *testing.T) {
	exe := os.Getenv("WMPF_TEST_APP")
	if exe == "" {
		t.Skip("set WMPF_TEST_APP to test the packaged stdio server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-mcp", "stdio", "-root", t.TempDir())
	cmd.Env = append(os.Environ(), "WMPF_PREVIEW_PROJECTS=", "WMPF_PREVIEW_PROJECT="+filepath.Join(filepath.Dir(exe), "..", "Resources", "sample"))
	client := mcp.NewClient(&mcp.Implementation{Name: "mac-preview-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string) macpreview.Status {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("%s: %+v", name, res.Content)
		}
		raw, err := json.Marshal(res.StructuredContent)
		var s macpreview.Status
		if err != nil || json.Unmarshal(raw, &s) != nil {
			t.Fatalf("invalid response %s", raw)
		}
		return s
	}
	if s := call("preview_status"); s.Running || s.Ready {
		t.Fatal(s)
	}
	started := call("preview_start")
	if !started.Running || !started.Ready || started.WidgetID == "" || started.Width != 390 || started.Height != 540 || started.Route != "pages/index/index" || started.Depth != 1 {
		t.Fatal(started)
	}
	if got := call("preview_status"); got != started {
		t.Fatal(got)
	}
	t.Logf("embedded %+v", started)
	desktop := &MacDesktop{preview: macpreview.New("/Applications/WeChat.app/Contents/MacOS", filepath.Join(filepath.Dir(exe), "..", "Resources"))}
	defer desktop.preview.Stop()
	if err := desktop.StartPreview(); err == nil || desktop.PreviewStatus().Running {
		t.Fatal("desktop started a competing preview")
	}
	if got := call("preview_status"); got != started {
		t.Fatal("desktop interfered with stdio preview", got)
	}
	if s := call("preview_stop"); s.Running || s.Ready || s.Error != "" {
		t.Fatal(s)
	}
}

func TestMacWorkbenchTools(t *testing.T) {
	exe := os.Getenv("WMPF_TEST_APP")
	if exe == "" {
		t.Skip("requires packaged stdio app")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	arch := os.Getenv("WMPF_TEST_ARCH")
	if arch == "" {
		arch = runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
	}
	app := exec.CommandContext(ctx, "/usr/bin/arch", "-"+arch, exe, "-transport", "stdio", "-root", t.TempDir())
	extra := localFixture(t, "共享测试项目", "touristappid")
	dirs, _ := json.Marshal([]string{extra})
	app.Env = append(os.Environ(), "WMPF_PREVIEW_PROJECT=", "WMPF_PREVIEW_PROJECTS="+string(dirs))
	client := mcp.NewClient(&mcp.Implementation{Name: "workbench-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: app}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, args map[string]any, fail bool) map[string]any {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError != fail {
			t.Fatalf("unexpected %s result %+v %v", name, r, err)
		}
		if fail {
			return nil
		}
		data, err := json.Marshal(r.StructuredContent)
		var out map[string]any
		if err != nil || json.Unmarshal(data, &out) != nil || out == nil {
			t.Fatalf("invalid %s result", name)
		}
		return out
	}
	if s := call("runtime_status", map[string]any{}, false); s["runtime_available"] != true || s["mode"] != "local_preview" || s["architecture"] != arch {
		t.Fatal(s)
	}
	if login := call("login_status", map[string]any{}, false); login["state"] != "unknown" || login["complete"] != false {
		t.Fatal(login)
	}
	results := call("search_mini_programs", map[string]any{"keyword": "共享测试", "source": "local"}, false)
	if results["hits"] != float64(1) {
		t.Fatal(results)
	}
	projectID := results["items"].([]any)[0].(map[string]any)["project_id"]
	call("launch", map[string]any{"appid": "touristappid", "project_id": "stale"}, true)
	call("launch", map[string]any{"appid": "not-current-project"}, true)
	if call("preview_status", map[string]any{}, false)["Running"] != false {
		t.Fatal("unselected project started")
	}
	s := call("launch", map[string]any{"appid": "touristappid", "path": "pages/detail/detail?count=12", "wait_ready": true}, false)
	id, ok := s["session_id"].(string)
	if !ok || id == "" || s["appid"] != "touristappid" || s["path"] != "pages/detail/detail" || s["state"] != "ready" {
		t.Fatal(s)
	}
	if s["host_architecture"] != arch {
		t.Fatal("unexpected native host architecture", s)
	}
	t.Log("local session started", arch, s["appid"], s["path"])
	login := call("login_status", map[string]any{}, false)
	if want := os.Getenv("WMPF_PREVIEW_ENGINE"); (want == "webkit" || want == "wmpf") && s["engine"] != want {
		t.Fatalf("expected %s, got %v", want, s["engine"])
	}
	if s["engine"] == "webkit" {
		if login["state"] != "unknown" || login["complete"] != false || login["online"] != false {
			t.Fatal(login)
		}
	} else if s["engine"] != "wmpf" || login["state"] != "none" || login["valid"] != false || login["sandbox_status"] != "manual" || login["online"] != false || login["complete"] != true {
		t.Fatal(login)
	}
	if info := call("runtime_status", map[string]any{"include_diagnostics": true}, false); info["active_session_id"] != id || info["diagnostics"] == nil {
		t.Fatal(info)
	}
	list := call("route.list", map[string]any{"session_id": id}, false)
	if rows, ok := list["routes"].([]any); !ok || len(rows) != 3 {
		t.Fatal(list)
	}
	tab := call("route.navigate", map[string]any{"path": "pages/stats/stats", "method": "switchTab"}, false)
	if tab["path"] != "pages/stats/stats" || tab["depth"] != float64(1) {
		t.Fatal(tab)
	}
	call("route.navigate", map[string]any{"path": "pages/not-found"}, true)
	call("set_window_visibility", map[string]any{"session_id": "stale", "hide": true}, true)
	for _, hide := range []bool{true, false} {
		got := call("set_window_visibility", map[string]any{"session_id": id, "hide": hide}, false)
		if got["visible"] != !hide || call("preview_status", map[string]any{}, false)["Hidden"] != hide {
			t.Fatal(got)
		}
	}
	got := call("route.navigate", map[string]any{"path": "pages/index/index", "method": "reLaunch"}, false)
	if got["path"] != "pages/index/index" || got["session_id"] != id || got["depth"] != float64(1) {
		t.Fatal(got)
	}
	call("applet.inspect", map[string]any{"session_id": "old"}, true)
	call("applet.act", map[string]any{"action": "invoke_handler"}, true)
	ui := call("applet.inspect", map[string]any{"depth": "ui", "session_id": id}, false)
	if ui["session_id"] != id || ui["depth"] != "ui" {
		t.Fatal(ui)
	}
	var ref string
	for _, r := range ui["ui"].(map[string]any)["elements"].([]any) {
		button := r.(map[string]any)
		if button["text"] == "计数加一" {
			ref = button["ref"].(string)
		}
	}
	tap := call("applet.act", map[string]any{"session_id": id, "action": "tap", "ref": ref, "after": "light"}, false)
	if tap["ok"] != true || tap["after_inspect"].(map[string]any)["active_page"].(map[string]any)["data_preview"].(map[string]any)["count"] != float64(1) {
		t.Fatal(tap)
	}
	steps := []map[string]any{{"action": "tap", "text": "查看详情"}, {"action": "back"}, {"action": "tap", "text": "计数加一"}, {"action": "tap", "text": "统计"}}
	batch := call("applet.batch", map[string]any{"session_id": id, "steps": steps, "after": "ui"}, false)
	result, _ := json.Marshal(batch)
	if batch["steps_succeeded"] != float64(4) || !strings.Contains(string(result), "首页计数 2") {
		t.Fatal(batch)
	}
	t.Log(arch, "applet.inspect + tap + batch verified", ref, "count=2")
	batch = call("applet.batch", map[string]any{"steps": []map[string]any{{"action": "tap", "ref": ref}, {"action": "tap", "text": "计数"}}}, false)
	if batch["ok"] != false || batch["steps_executed"] != float64(1) {
		t.Fatal(batch)
	}
	back := call("applet.act", map[string]any{"session_id": id, "action": "tap", "text": "返回计数页", "after": "ui"}, false)
	result, _ = json.Marshal(back)
	if back["ok"] != true || !strings.Contains(string(result), "点击次数 2") {
		t.Fatal(back)
	}
	t.Log(arch, "component event returned to cached counter page with count=2")
	recon := call("applet.recon", map[string]any{"session_id": id, "include_ui": true, "include_page_map": true}, false)
	if recon["ok"] != true || recon["route_count"] != float64(3) || recon["inspect"] == nil || recon["page_map_count"] != float64(3) {
		t.Fatalf("unexpected recon: %+v", recon)
	}
	trace := call("applet.trace", map[string]any{"session_id": id, "action": "export", "limit": 20}, false)
	if trace["ok"] != true || trace["format"] != "json" || trace["count"].(float64) < 5 {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	call("applet.trace", map[string]any{"session_id": id, "action": "clear"}, false)
	if cleared := call("applet.trace", map[string]any{"session_id": id, "action": "list"}, false); cleared["count"] != float64(0) {
		t.Fatalf("trace did not clear: %+v", cleared)
	}
	if cl := call("console.list", map[string]any{"session_id": id}, false); cl["ok"] != true {
		t.Fatalf("unexpected console.list: %+v", cl)
	}
	if wl := call("wxapi.list", map[string]any{"session_id": id}, false); wl["ok"] != true || wl["count"].(float64) < 1 {
		t.Fatalf("unexpected wxapi.list: %+v", wl)
	}
	t.Log(arch, "applet.recon, applet.trace, console.list and wxapi.list verified")
	call("close_runtime", map[string]any{"session_id": "stale"}, true)
	if call("preview_status", map[string]any{}, false)["Running"] != true {
		t.Fatal("closed wrong runtime")
	}
	call("close_runtime", map[string]any{"session_id": id}, false)
	if call("preview_status", map[string]any{}, false)["Running"] != false {
		t.Fatal("session leaked")
	}
	launched := call("launch", map[string]any{"appid": "touristappid", "project_id": projectID, "path": "extra/more"}, false)
	if launched["path"] != "extra/more" || call("get_app_detail", map[string]any{}, false)["project_id"] != projectID {
		t.Fatal(launched)
	}
	call("close_runtime", map[string]any{"session_id": launched["session_id"]}, false)
	if call("get_app_detail", map[string]any{}, false)["built_in"] != true {
		t.Fatal("shared launch changed default")
	}
	t.Log(arch, "offline search, project_id selection, subpackage launch and default restoration passed")
}
