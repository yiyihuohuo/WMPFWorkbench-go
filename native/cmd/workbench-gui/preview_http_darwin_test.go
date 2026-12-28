package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/macpreview"
)

func previewPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type previewAuthTransport string

func (token previewAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}

func TestMacHTTPPreview(t *testing.T) {
	dir := t.TempDir()
	d := &MacDesktop{preview: macpreview.New(dir, dir), cfg: config.New(filepath.Join(dir, "config.json")), port: previewPort(t)}
	if _, err := os.Stat(d.cfg.Path); !os.IsNotExist(err) {
		t.Fatal("configuration created before opt-in")
	}
	endpoint, err := d.StartPreviewHTTP()
	if err != nil {
		t.Fatal(err)
	}
	defer d.StopPreviewHTTP()
	if endpoint != "http://127.0.0.1:"+strconv.Itoa(d.port)+"/mcp" {
		t.Fatal(endpoint)
	}
	values, err := d.cfg.Read()
	if err != nil {
		t.Fatal(err)
	}
	token := config.String(values, "mcp_token")
	if token == "" {
		t.Fatal("missing token")
	}
	for _, tt := range []struct {
		auth, origin string
		code         int
	}{
		{"", "", 401}, {"Bearer invalid", "", 401}, {"Bearer " + token, "https://example.invalid", 403},
	} {
		req, err := http.NewRequest(http.MethodPost, endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", tt.auth)
		if tt.origin != "" {
			req.Header.Set("Origin", tt.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.code {
			t.Fatalf("unexpected status %d", resp.StatusCode)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "preview-http-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: previewAuthTransport(token)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 25 {
		t.Fatalf("list %v %v", list, err)
	}
	call := func(name string) macpreview.Status {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if r.IsError {
			t.Fatalf("tool %s failed %v", name, r.Content)
		}
		data, err := json.Marshal(r.StructuredContent)
		var s macpreview.Status
		if err != nil || json.Unmarshal(data, &s) != nil {
			t.Fatal("invalid status")
		}
		return s
	}
	if s := call("preview_status"); s.Running || s.Ready {
		t.Fatal(s)
	}
	if s := call("preview_stop"); s.Running {
		t.Fatal(s)
	}
	cs.Close()
	d.StopPreviewHTTP()
	if _, err := http.Get(endpoint); err == nil {
		t.Fatal("HTTP still listening")
	}
}

func TestMacHTTPSharesDesktop(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("set WMPF_TEST_RESOURCES to test the shared desktop session")
	}
	d := &MacDesktop{preview: macpreview.New("/Applications/WeChat.app/Contents/MacOS", res), cfg: config.New(filepath.Join(t.TempDir(), "config.json")), port: previewPort(t)}
	defer d.preview.Stop()
	endpoint, err := d.StartPreviewHTTP()
	if err != nil {
		t.Fatal(err)
	}
	defer d.StopPreviewHTTP()
	values, err := d.cfg.Read()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "preview-shared-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: previewAuthTransport(config.String(values, "mcp_token"))}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "preview_start", Arguments: map[string]any{}})
	if err != nil || r.IsError {
		t.Fatalf("start %v %v", r, err)
	}
	s := d.PreviewStatus()
	if !s.Ready || s.Route != "pages/index/index" || s.Depth != 1 {
		t.Fatal(s)
	}
	r, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "route.navigate", Arguments: map[string]any{"session_id": s.SessionID, "path": "pages/detail/detail?count=42", "method": "navigateTo"}})
	if err != nil || r.IsError {
		t.Fatalf("navigate %v %v", r, err)
	}
	s = d.PreviewStatus()
	if s.Route != "pages/detail/detail" || s.Depth != 2 {
		t.Fatal(s)
	}
	t.Logf("shared desktop %+v", s)
	r, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "applet.inspect", Arguments: map[string]any{"depth": "ui", "session_id": s.SessionID}})
	if err != nil || r.IsError {
		t.Fatal(err, r)
	}
	snapshot, _ := json.Marshal(r.StructuredContent)
	if !strings.Contains(string(snapshot), "首页传入的计数 42") {
		t.Fatal("HTTP inspection did not match detail page")
	}
	r, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "applet.act", Arguments: map[string]any{"action": "tap", "text": "返回首页", "session_id": s.SessionID}})
	if err != nil || r.IsError {
		t.Fatal(err, r)
	}
	s = d.PreviewStatus()
	if s.Depth != 1 || s.Route != "pages/index/index" {
		t.Fatal(s)
	}
	d.StopPreview()
	d.library.load(filepath.Join(t.TempDir(), "mac-projects.json"))
	extra := localFixture(t, "HTTP 本地项目", "touristappid")
	if err := d.addBookmark(extra); err != nil {
		t.Fatal(err)
	}
	rows, err := d.LocalProjects()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	id := rows[0].ID
	search := func(want int) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search_mini_programs", Arguments: map[string]any{"keyword": "HTTP"}})
		if err != nil || res.IsError {
			t.Fatal(err, res)
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var result struct{ Hits int }
		if json.Unmarshal(raw, &result) != nil || result.Hits != want || strings.Contains(string(raw), extra) {
			t.Fatalf("unexpected search %s", raw)
		}
	}
	search(0)
	if err := d.ShareLocalProject(id, true); err != nil {
		t.Fatal(err)
	}
	search(1)
	r, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "launch", Arguments: map[string]any{"appid": "touristappid", "project_id": id, "path": "extra/more"}})
	if err != nil || r.IsError {
		t.Fatal(err, r)
	}
	s = d.PreviewStatus()
	if s.Route != "extra/more" || s.BuiltIn || !s.Ready || d.DisplayProject().Name != "HTTP 本地项目" {
		t.Fatal(s)
	}
	if d.ShareLocalProject(id, false) == nil || d.SelectLocalProject(id) == nil {
		t.Fatal("switched active shared project")
	}
	t.Log("HTTP project launch verified", s.Route)
	cs.Close()
	d.StopPreviewHTTP()
	if d.PreviewStatus() != s {
		t.Fatal("HTTP stop disturbed preview")
	}
	d.StopPreview()
	if d.PreviewStatus().Running {
		t.Fatal("desktop did not stop shared preview")
	}
	if d.DisplayProject().Dir != "" || d.ShareLocalProject(id, false) != nil {
		t.Fatal("did not restore desktop selection")
	}
}

func TestMacPreviewConfig(t *testing.T) {
	dir := t.TempDir()
	d := &MacDesktop{preview: macpreview.New(dir, dir), project: dir, cfg: config.New(filepath.Join(dir, "config.json")), port: previewPort(t)}
	if _, err := d.previewConfig("http"); err == nil {
		t.Fatal("advertised inactive endpoint")
	}
	raw, err := d.previewConfig("stdio")
	if err != nil {
		t.Fatal(err)
	}
	var entries struct {
		Servers map[string]struct {
			Command string
			Args    []string
			Env     map[string]string
			URL     string
			Headers map[string]string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	local := entries.Servers["wmpf-mac"]
	if local.Command == "" || len(local.Args) < 2 || local.Args[1] != "stdio" || local.Env["WMPF_PREVIEW_PROJECT"] != dir {
		t.Fatal("stdio project missing")
	}
	endpoint, err := d.StartPreviewHTTP()
	if err != nil {
		t.Fatal(err)
	}
	defer d.StopPreviewHTTP()
	raw, err = d.previewConfig("http")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	shared := entries.Servers["wmpf-mac"]
	values, err := d.cfg.Read()
	if err != nil {
		t.Fatal(err)
	}
	if shared.URL != endpoint || shared.Headers["Authorization"] != "Bearer "+config.String(values, "mcp_token") {
		t.Fatal("invalid desktop HTTP configuration")
	}
}
