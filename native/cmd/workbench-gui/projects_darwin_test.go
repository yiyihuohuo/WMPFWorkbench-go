package main

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/macpreview"
)

func localFixture(t *testing.T, name, appid string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", "extra"), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{
		"project.config.json": `{"miniprogramRoot":"src/","appid":"` + appid + `","projectname":"` + name + `"}`,
		"src/app.json":        `{"pages":["home"],"subPackages":[{"root":"extra","pages":["more"]}],"window":{"navigationBarTitleText":"示例标题"}}`,
		"src/home.wxml":       "<text>本地项目已就绪</text>", "src/home.js": "Page({})",
		"src/extra/more.wxml": "<text>已打开分包</text>", "src/extra/more.js": "Page({})",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func projectClient(t *testing.T, d *MacDesktop) func(string, map[string]any, bool) map[string]any {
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
	client := mcp.NewClient(&mcp.Implementation{Name: "project-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return func(tool string, args map[string]any, fail bool) map[string]any {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if fail && err != nil && strings.Contains(err.Error(), "invalid params") {
			return nil
		}
		if err != nil || r.IsError != fail {
			t.Fatalf("%s %+v %v", tool, r, err)
		}
		raw, _ := json.Marshal(r.StructuredContent)
		if strings.Contains(string(raw), "/var/") || strings.Contains(string(raw), ".js") {
			t.Fatalf("private data in %s", raw)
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
func TestMacPreviewProjectSearch(t *testing.T) {
	dir := t.TempDir()
	d := &MacDesktop{preview: macpreview.New(dir, dir), cfg: config.New(filepath.Join(dir, "config.json")), project: localFixture(t, "北京Demo", "wx1234567890abcdef")}
	call := projectClient(t, d)
	query := map[string]any{"keyword": "京demo", "source": "offline", "limit": 1}
	got := call("search_mini_programs", query, false)
	if got["hits"] != float64(1) || got["source"] != "offline" {
		t.Fatal(got)
	}
	item := got["items"].([]any)[0].(map[string]any)
	if item["appid"] != "wx1234567890abcdef" || item["name"] != "北京Demo" || item["project_id"] == "" {
		t.Fatal(item)
	}
	detail := call("get_app_detail", map[string]any{"project_id": item["project_id"]}, false)
	if detail["page_count"] != float64(2) || detail["entry_page"] != "home" || detail["app_name"] != "北京Demo" {
		t.Fatal(detail)
	}
	for _, args := range []map[string]any{{"keyword": "a", "source": "wechat"}, {"keyword": "x", "limit": 101}, {"keyword": "x", "limit": 0}, {"keyword": "a", "dir": dir}} {
		call("search_mini_programs", args, true)
	}
	call("get_app_detail", map[string]any{"project_id": dir}, true)
}

func TestMacPreviewLibrary(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "mac-projects.json")
	d := &MacDesktop{preview: macpreview.New(root, root), cfg: config.New(filepath.Join(root, "config.json")), project: localFixture(t, "默认", "touristappid")}
	d.library.load(file)
	first := localFixture(t, "项目甲", "wx0000000000000001")
	second := localFixture(t, "项目乙", "wx0000000000000001")
	for _, dir := range []string{first, second, first} {
		if err := d.addBookmark(dir); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.LocalProjects()
	if err != nil || len(rows) != 2 || rows[0].Shared || rows[0].PageCount != 2 {
		t.Fatal(rows, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	call := projectClient(t, d)
	search := func(want int) {
		out := call("search_mini_programs", map[string]any{"keyword": "WX0000", "source": "local"}, false)
		if out["hits"] != float64(want) {
			t.Fatal(out)
		}
	}
	search(0)
	id := rows[0].ID
	args := map[string]any{"appid": rows[0].AppID, "project_id": id}
	call("get_app_detail", args, true)
	for _, r := range rows {
		if err := d.ShareLocalProject(r.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	search(2)
	call("get_app_detail", map[string]any{"appid": rows[0].AppID}, true)
	if out := call("get_app_detail", args, false); out["name"] != "项目甲" {
		t.Fatal(out)
	}
	if err := d.ShareLocalProject(id, false); err != nil {
		t.Fatal(err)
	}
	call("get_app_detail", args, true)
	search(1)
	var reopened projectLibrary
	reopened.load(file)
	if reopened.loadErr != nil || len(reopened.entries) != 2 || reopened.entries[1].shared || reopened.entries[0].id == id {
		t.Fatal(reopened)
	}
	if err := d.SelectLocalProject(id); err != nil || d.DisplayProject().Dir != first || d.DisplayProject().Name != "项目甲" {
		t.Fatal(err)
	}
	if err := d.ForgetLocalProject(id); err == nil {
		t.Fatal("forgot current selection")
	}
	if err := d.UseSample(); err != nil {
		t.Fatal(err)
	}
	if err := d.ForgetLocalProject(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(first, "src", "home.js")); err != nil {
		t.Fatal("deleted source")
	}
	if err := os.Rename(second, second+".old"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(second+".old", second) })
	rows, err = d.LocalProjects()
	if err != nil || len(rows) != 1 || rows[0].Available {
		t.Fatal(rows, err)
	}
	search(0)
	if err := d.SelectLocalProject(rows[0].ID); err == nil {
		t.Fatal("missing folder selected")
	}
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	d.library = projectLibrary{}
	d.library.load(file)
	if d.library.loadErr == nil || d.addBookmark(first) == nil {
		t.Fatal("overwrote corrupt project list")
	}
}

func TestMacForgetReleasesMetadata(t *testing.T) {
	root := t.TempDir()
	dir := localFixture(t, "  example  ", "wx0000000000000001")
	d := &MacDesktop{preview: macpreview.New(root, root)}
	d.library.load(filepath.Join(root, "mac-projects.json"))
	if err := d.addBookmark(dir); err != nil {
		t.Fatal(err)
	}
	rows, err := d.LocalProjects()
	if err != nil || len(rows) != 1 || rows[0].Name != "example" {
		t.Fatal(rows, err)
	}
	if _, ok := d.metaCache[dir]; !ok {
		t.Fatal("missing cached metadata")
	}
	if err := d.ForgetLocalProject(rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.metaCache[dir]; ok {
		t.Fatal("removed project is still cached")
	}
}
