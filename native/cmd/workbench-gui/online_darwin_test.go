package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wmpfworkbench/internal/account"
	"wmpfworkbench/internal/dumpclient"
	"wmpfworkbench/internal/launch"
	"wmpfworkbench/internal/macpreview"
)

func packageBytes(mode string) []byte {
	b := make([]byte, 18)
	b[0] = 0xbe
	b[13] = 0xed
	if mode == "bad-header" {
		b[0] = 0
	}
	return b
}

func TestMacOnlinePackage(t *testing.T) {
	const id = "wx0123456789abcdef"
	for _, mode := range []string{"valid", "offline", "wrong-id", "empty", "failure", "symlink", "wrong-size", "outside", "no-main", "duplicate", "named-main", "retry", "partial", "missing", "bad-manifest", "wrong-manifest", "bad-header", "wrong-type"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			workspace := filepath.Join(home, "workspace")
			if err := os.Mkdir(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-admin-key") != "fixture" {
					t.Error("missing key")
				}
				switch r.URL.Path {
				case "/api/ilink/status":
					fmt.Fprintf(w, `{"ok":true,"data":{"account":{"online":%t,"provider":"appstore"}}}`, mode != "offline")
				case "/api/ilink/download":
					if mode == "offline" {
						t.Error("attempted download while offline")
					}
					var req dumpclient.DownloadOptions
					if json.NewDecoder(r.Body).Decode(&req) != nil || req.AppID != id || req.Unpack || !req.AllPackages || filepath.Dir(req.Out) != workspace {
						t.Error("request")
						w.WriteHeader(400)
						return
					}
					dir := filepath.Join(req.Out, "original_wxapkg", id, "wxapkg")
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Error(err)
						return
					}
					file := filepath.Join(dir, id+".wxapkg")
					if mode == "outside" {
						file = filepath.Join(home, "other.wxapkg")
					}
					if mode == "symlink" {
						os.Symlink("/dev/null", file)
					} else if err := os.WriteFile(file, packageBytes(mode), 0600); err != nil {
						t.Error(err)
						return
					}
					pkg := map[string]any{"saved_path": file, "size": len(packageBytes(mode)), "package_type": 0, "url": "private"}
					packages := []any{pkg, map[string]any{"skipped": true}}
					appid := id
					switch mode {
					case "wrong-id":
						appid = "other"
					case "failure":
						pkg["error"] = "private"
					case "empty":
						packages = nil
					case "wrong-size":
						pkg["size"] = 3
					case "no-main":
						pkg["module"] = "/sub/"
					case "wrong-type":
						pkg["package_type"] = 1
					case "named-main":
						pkg["module"] = "/__app__/"
						pkg["package_type"] = 4
					case "retry", "partial":
						packages = append(packages, map[string]any{"module": "/sub/", "package_type": 0, "error": "private"})
						if mode == "retry" {
							sub := filepath.Join(dir, id+"_sub.wxapkg")
							if e := os.WriteFile(sub, packageBytes(mode), 0600); e != nil {
								t.Error(e)
								return
							}
							packages = append(packages, map[string]any{"module": "sub", "package_type": 0, "size": len(packageBytes(mode)), "saved_path": sub})
						}
					case "duplicate":
						packages = append(packages, pkg)
					}
					if mode == "missing" || mode == "bad-manifest" || mode == "wrong-manifest" || mode == "named-main" {
						manifest := map[string]any{"appid": id, "out_dir": dir, "missing_sub_packages": []string{}, "fetch_log": []string{"private"}}
						if mode == "missing" {
							manifest["missing_sub_packages"] = []string{"/miss/"}
						}
						if mode == "wrong-manifest" {
							manifest["appid"] = "other"
						}
						raw, _ := json.Marshal(manifest)
						if mode == "bad-manifest" {
							raw = raw[:8]
						}
						if e := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600); e != nil {
							t.Error(e)
							return
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"appid": appid, "outDir": dir, "packages": packages}})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			d := &MacDesktop{}
			d.backend.ctx = context.Background()
			d.accounts.home = home
			d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: srv.URL, AdminKey: "fixture"})
			if d.StartOnline(id, "", "download", false, false, false) == nil || d.StartOnline("../../", "", "download", true, false, false) == nil {
				t.Fatal("request should have been denied")
			}
			if e := d.StartOnline(id, "", "download", true, false, false); e != nil {
				t.Fatal(e)
			}
			defer d.StopOnline()
			deadline := time.Now().Add(3 * time.Second)
			for d.OnlineStatus().Busy && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			s := d.OnlineStatus()
			want := map[string]string{"valid": "1 个包", "named-main": "1 个包", "retry": "2 个包", "partial": "部分下载", "missing": "部分下载"}[mode]
			if s.Busy || (s.Folder != "") != (want != "") || !strings.Contains(s.Stage, want) || strings.Contains(s.Stage, "private") {
				t.Fatal(s)
			}
			if f, _ := os.ReadDir(workspace); want == "" && len(f) > 0 {
				t.Fatal("incomplete result kept")
			}
		})
	}
}

func TestMacOnlineStop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	d := &MacDesktop{}
	d.backend.ctx = context.Background()
	d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: srv.URL})
	start := func() error { return d.StartOnline("wx0123456789abcdef", "", "download", true, false, false) }
	if start() != nil || start() == nil {
		t.Fatal("jobs not exclusive")
	}
	d.StopAccountService()
	if d.OnlineStatus().Busy || start() == nil {
		t.Fatal("shutdown failed")
	}
}

func TestMacOnlineSocketParsing(t *testing.T) {
	raw := ",state,bytes_in,bytes_out,\nother.22,,1,1,\ntcp4 127.0.0.1:591<->10.0.0.1:443,Established,2,4,\napp.23,,3,4,\ntcp4 127.0.0.1:80<->*:*,Listen,,,\nudp6 ::1.80<->::1.443,,3,4,\n"
	s, err := parseSockets(raw, map[int]bool{23: true})
	if err != nil || len(s) != 1 || s[0].Remote != "[::1]:443" || s[0].Received != 3 {
		t.Fatal(s, err)
	}
	if _, err := socketSnapshot(context.Background(), nil); err == nil {
		t.Fatal("unscoped sampling allowed")
	}
}

func TestMacOnlineLoopback(t *testing.T) {
	if os.Getenv("WMPF_TEST_FLOWS") != "1" {
		t.Skip("opt in to native network accounting")
	}
	if os.Getenv("WMPF_LOOP_CHILD") == "1" {
		c, err := net.DialTimeout("tcp4", os.Getenv("WMPF_LOOP_ADDR"), 3*time.Second)
		if err != nil {
			os.Exit(1)
		}
		defer c.Close()
		c.Write(make([]byte, 4096))
		io.Copy(io.Discard, c)
		return
	}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.SetDeadline(time.Now().Add(10 * time.Second))
	cmd := exec.Command(os.Args[0], "-test.run=^TestMacOnlineLoopback$")
	cmd.Env = append(os.Environ(), "WMPF_LOOP_CHILD=1", "WMPF_LOOP_ADDR="+l.Addr().String())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(6 * time.Second))
	if _, err = io.ReadFull(c, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	j := new(onlineJob)
	packetsDone := make(chan struct{})
	go func() { defer close(packetsDone); j.observePackets(ctx, cmd.Process.Pid) }()
	j.observe(ctx, cmd.Process.Pid)
	<-packetsDone
	if j.panel.PacketStatus == "" {
		t.Fatal("packet observer did not report status")
	}
	t.Log("packet observer", j.panel.PacketStatus)
	if len(j.panel.Connections) == 0 {
		t.Fatal("no data", j.panel.Capture)
	}
	for _, s := range j.panel.Connections {
		if s.PID != cmd.Process.Pid || s.Remote != l.Addr().String() || s.Sent < 4096 || s.Protocol != "tcp4" {
			t.Fatal("unexpected connection", s)
		}
	}
	t.Logf("verified %d samples of 4096 bytes sent by test child", len(j.panel.Connections))
}

func TestMacOnlineLaunchDenial(t *testing.T) {
	for _, tc := range []struct{ provider, want string }{
		{"qbbrowser", "应用宝"}, {"pcmgr", "正式启动需要 WMPF 组件"}, {"appstore", "正式启动需要 WMPF 组件"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ilink/status":
					fmt.Fprintf(w, `{"ok":true,"data":{"account":{"online":true,"provider":%q}}}`, tc.provider)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()
			d := &MacDesktop{preview: macpreview.New("", "")}
			c := dumpclient.New(dumpclient.Options{BaseURL: srv.URL})
			_, _, err := d.runOnline(context.Background(), c, "wx0123456789abcdef", "", "launch", true)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") || d.OnlineStatus().Capture != "" {
				t.Fatal("launch denial not handled safely")
			}
		})
	}
}

func TestMacOnlineLeaseBinding(t *testing.T) {
	for _, mode := range []string{"valid", "expired", "switched", "changed-at-redeem"} {
		t.Run(mode, func(t *testing.T) {
			redeemed := false
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rev, expiry := "r1", time.Now().Unix()+60
				switch r.URL.Path {
				case "/api/ilink/account/launch-lease":
					if mode == "expired" {
						expiry = 1
					}
					if mode == "switched" {
						rev = "r2"
					}
				case "/api/ilink/account/launch-lease/redeem":
					redeemed = true
					if mode == "changed-at-redeem" {
						rev = "r2"
					}
				default:
					t.Error("legacy request")
				}
				fmt.Fprintf(w, `{"ok":true,"data":{"lease":"fixture","identity":"appstore:fixture","selectionRevision":%q,"provider":"appstore","expiresAt":%d,"account":{"provider":"appstore","identity":"appstore:fixture"}}}`, rev, expiry)
			}))
			defer h.Close()
			s := macLease{dumpclient.New(dumpclient.Options{BaseURL: h.URL}), "appstore:fixture", "r1", "appstore"}
			got, _, err := s.LeaseAccount(context.Background())
			if (err == nil && got != nil) != (mode == "valid") || redeemed != (mode == "valid" || mode == "changed-at-redeem") {
				t.Fatal("lease binding failed")
			}
		})
	}
}

func TestMacOnlineSelfCheck(t *testing.T) {
	if os.Getenv("WMPF_TEST_FLOWS") != "1" {
		t.Skip("opt in to native network accounting")
	}
	d := new(MacDesktop)
	d.backend.ctx = context.Background()
	if err := d.NetworkSelfCheck(false); err != nil {
		t.Fatal(err)
	}
	defer d.StopOnline()
	if d.NetworkSelfCheck(false) == nil {
		t.Fatal("concurrent probes accepted")
	}
	deadline := time.Now().Add(10 * time.Second)
	for d.OnlineStatus().Busy && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	panel := d.OnlineStatus()
	if panel.Busy || !panel.SelfCheck || !strings.Contains(panel.Stage, "连接统计正常") || panel.PacketStatus == "" {
		t.Fatal(panel)
	}
	for _, s := range panel.Connections {
		if !strings.HasPrefix(s.Remote, "127.0.0.1:") {
			t.Fatal("unexpected destination")
		}
	}
	t.Log(panel.Stage, panel.PacketStatus)
}

func TestMacOnlineGrantDenied(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ilink/account/launch-lease" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"ok":false,"error":{"code":"denied","message":"private"}}`)
	}))
	defer server.Close()
	lease := macLease{dumpclient.New(dumpclient.Options{BaseURL: server.URL}), "appstore:fixture", "r1", "appstore"}
	cfg, ticket, err := authorizeRelease(context.Background(), launch.New(&account.Client{Leases: lease}), "wx0123456789abcdef", "")
	if err == nil || !strings.Contains(err.Error(), "启动授权失败") || strings.Contains(err.Error(), "private") || cfg != nil || ticket != "" {
		t.Fatal("denial not handled safely")
	}
}

// Exercise the real desktop-to-host path until the local account service
// declines the grant. No login buffer is generated or sent to the runtime.
func TestMacOnlineNativePreflight(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" || os.Getenv("WMPF_PREVIEW_ENGINE") != "wmpf" {
		t.Skip("needs signed native host")
	}
	d := &MacDesktop{preview: macpreview.New("/Applications/WeChat.app/Contents/MacOS", res)}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	d.backend.ctx = ctx
	grant := make(chan bool, 1)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ilink/status":
			fmt.Fprint(w, `{"ok":true,"data":{"selectionRevision":"r1","account":{"identity":"appstore:fixture","provider":"appstore","online":true}}}`)
		case "/api/ilink/account/launch-lease":
			stage := d.OnlineStatus().Stage
			// Grant prefetch overlaps PreviewHost bootstrap only after runtime
			// components and strict bundle signatures have passed preflight.
			validStage := stage == "正在初始化可复用 WMPF 宿主" || stage == "正在初始化独立 WMPF 宿主" || stage == "正在申请正式版启动授权"
			select {
			case grant <- validStage:
			default:
				t.Error("duplicate grant")
			}
			fmt.Fprint(w, `{"ok":false,"error":{"code":"denied","message":"private"}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer h.Close()
	d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: h.URL})
	if err := d.StartOnline("wx0123456789abcdef", "", "launch", true, true, false); err != nil {
		t.Fatal(err)
	}
	defer d.StopOnline()
	for d.OnlineStatus().Busy && ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
	}
	s := d.OnlineStatus()
	if s.Busy || !strings.Contains(s.Stage, "启动授权失败") || strings.Contains(s.Stage, "private") || s.Capture != "" || s.PacketStatus != "" {
		t.Fatal(s.Stage)
	}
	select {
	case ready := <-grant:
		if !ready {
			t.Fatal("grant requested before SDK ready")
		}
	default:
		t.Fatal("missing grant request")
	}
}

func TestManagerLeaseChannel(t *testing.T) {
	for _, tc := range []struct {
		issued, provider, identity string
		ok                         bool
	}{
		{"pcmgr", "pcmgr", "pcmgr:fixture", true}, {"appstore", "pcmgr", "pcmgr:fixture", false},
		{"pcmgr", "appstore", "pcmgr:fixture", false}, {"pcmgr", "pcmgr", "pcmgr:other", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ilink/account/launch-lease":
				fmt.Fprintf(w, `{"ok":true,"data":{"lease":"fixture","identity":"pcmgr:fixture","selectionRevision":"r1","provider":%q,"expiresAt":%d}}`, tc.issued, time.Now().Unix()+60)
			case "/api/ilink/account/launch-lease/redeem":
				if tc.issued != "pcmgr" {
					t.Error("redeemed wrong channel")
				}
				fmt.Fprintf(w, `{"ok":true,"data":{"identity":"pcmgr:fixture","selectionRevision":"r1","provider":"pcmgr","account":{"provider":%q,"identity":%q}}}`, tc.provider, tc.identity)
			default:
				t.Error("unexpected call")
			}
		}))
		s := macLease{dumpclient.New(dumpclient.Options{BaseURL: srv.URL}), "pcmgr:fixture", "r1", "pcmgr"}
		_, _, err := s.LeaseAccount(context.Background())
		srv.Close()
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}

func TestSafeOnlineAuthError(t *testing.T) {
	for _, tc := range []struct {
		raw        string
		loginCheck bool
		wantSub    string
		noLeak     string
		wantRetry  bool
	}{
		{"电脑管家取票被拒绝 (code 1)", false, "电脑管家取票被拒绝 (code 1)，当前登录凭据已在服务端失效", "", true},
		{"电脑管家取票被拒绝 (code 1)", true, "电脑管家取票被拒绝 (code 1)，当前登录凭据已在服务端失效", "", true},
		{"电脑管家取票被拒绝 (code 42)", false, "电脑管家取票被拒绝 (code 42)", "", true},
		{"电脑管家启动参数被拒绝 (code 7)", false, "电脑管家启动参数被拒绝 (code 7)", "", false},
		{"电脑管家启动参数被拒绝 (private upstream text)", false, "电脑管家启动参数被拒绝，请检查账号登录状态后重试", "private", false},
		{"启动服务拒绝请求 (code=100, path=/v3/x, msg=private)", false, "未取得启动授权", "private", true},
		{"账号选择已变化或启动授权失败", false, "账号选择已变化或启动授权失败", "", false},
	} {
		got, retry := safeOnlineAuthError(errors.New(tc.raw), tc.loginCheck)
		if !strings.Contains(got, tc.wantSub) || (tc.noLeak != "" && strings.Contains(got, tc.noLeak)) || retry != tc.wantRetry {
			t.Fatalf("case %q: got=%q retry=%v (wantSub=%q wantRetry=%v)", tc.raw, got, retry, tc.wantSub, tc.wantRetry)
		}
	}
}

func TestTryKeepAliveRenew(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		status   int
		wantNext bool
	}{
		{"rotated", `{"ok":true,"data":{"account":{"online":true,"lastRefreshAt":200,"updatedAt":200}}}`, 200, true},
		{"unchanged", `{"ok":true,"data":{"account":{"online":true,"lastRefreshAt":100,"updatedAt":100}}}`, 200, false},
		{"offline", `{"ok":true,"data":{"account":{"online":false,"lastRefreshAt":200,"updatedAt":200}}}`, 200, false},
		{"error", `{"ok":false,"error":{"code":"session_expired","message":"private"}}`, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/ilink/account/keepalive" {
					t.Errorf("unexpected path: %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			d := &MacDesktop{}
			c := dumpclient.New(dumpclient.Options{BaseURL: srv.URL})
			before := &dumpclient.AccountView{Online: true, LastRefresh: 100, UpdatedAt: 100}
			if got := d.tryKeepAliveRenew(context.Background(), c, before); got != tc.wantNext {
				t.Fatalf("got=%v want=%v", got, tc.wantNext)
			}
		})
	}
}
