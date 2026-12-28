package macpreview

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngineSelection(t *testing.T) {
	m := fakePreviewInstallation(t)
	if err := m.SetEngine("webkit"); err != nil {
		t.Fatal(err)
	}
	if m.CheckRuntime() == nil {
		t.Fatal("missing WebKit host should fail in strict mode")
	}
	file := filepath.Join(m.resources, webkitHost)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEngine("auto"); err != nil {
		t.Fatal(err)
	}
	if engine, err := m.renderer(); engine != "wmpf" || err != nil {
		t.Fatal(engine, err)
	}
	for _, program := range []string{"/Applications/WeChat.app/Contents/MacOS/WeChat", "WeChatAppEx", "/private/tmp/PreviewHost.app/Contents/MacOS/PreviewHost"} {
		if !wechatBusy(program) {
			t.Fatal("missed conflicting host", program)
		}
	}
	if wechatBusy("/Applications/WMPFWorkbench.app/Contents/MacOS/WMPFWorkbench") {
		t.Fatal("main process conflicts with itself")
	}
	m.state = Status{Stage: stages["context"], SessionID: "current", AppID: "example", Running: true, Engine: "wmpf", HostPID: 77, AppletManagerV3: true}
	m.login = "manual"
	if !m.prepareFallback() || m.Status().HostPID != 0 || m.LoginState() != "unknown" || m.Status().SessionID != "current" || m.Status().Fallback != "bootstrap" {
		t.Fatal(m.Status())
	}
	for _, stage := range []string{"widget", "attach", "renderer", "frame"} {
		m.state = Status{Engine: "wmpf", Stage: stages[stage]}
		if m.prepareFallback() {
			t.Fatal("replayed project after", stage)
		}
	}
	m.state = Status{}
	if err := os.Remove(filepath.Join(m.resources, "PreviewHost")); err != nil {
		t.Fatal(err)
	}
	if engine, reason, err := m.selectHost(context.Background()); engine != "webkit" || reason != "missing" || err != nil {
		t.Fatal(engine, reason, err)
	}
	if err := m.SetEngine("wmpf"); err != nil || m.CheckRuntime() == nil {
		t.Fatal("strict mode selected another engine", err)
	}
	if m.SetEngine("unknown") == nil || m.EnginePreference() != "wmpf" {
		t.Fatal("invalid preference accepted")
	}
}

// Use a loopback fixture only. The preview must remain usable, report
// blocked fetch/image attempts and never navigate away from the document.
func TestWebKitOfflineWithoutWeChat(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires packaged WebKit host")
	}
	var reached atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Store(true); w.WriteHeader(204) }))
	defer server.Close()
	dir := writeTestProject(t, map[string]string{
		"app.json":  `{"pages":["home"]}`,
		"home.wxml": `<view>{{blocked}}</view>`,
		"home.js": fmt.Sprintf(`Page({
 data:{blocked:0},
 onLoad(){
  const url=%q
  const mark=()=>this.setData({blocked:this.data.blocked+1})
  fetch(url).catch(mark)
  const img=new Image()
  img.onerror=mark
  img.src=url
  setTimeout(()=>location.assign(url),10)
 }
 })`, server.URL),
	})
	m := New(t.TempDir(), res)
	if err := m.SetEngine("auto"); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	if m.SetEngine("wmpf") == nil {
		t.Fatal("changed engine mid-session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	for {
		s := m.Status()
		if !s.Running || ctx.Err() != nil || reached.Load() {
			t.Fatalf("offline preview failed %+v reached=%v", s, reached.Load())
		}
		if s.Ready {
			if s.Engine != "webkit" || s.Fallback != "missing" || s.AppletManagerV3 || m.Diagnostics().Engine != "webkit" {
				t.Fatal(s)
			}
			out, err := m.Automate(ctx, s.SessionID, Automation{Depth: "light"})
			if err != nil {
				t.Fatal(err)
			}
			if out["active_page"].(map[string]any)["data_preview"].(map[string]any)["blocked"] == float64(2) {
				if reached.Load() {
					t.Fatal("external request reached the local test endpoint")
				}
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
}
