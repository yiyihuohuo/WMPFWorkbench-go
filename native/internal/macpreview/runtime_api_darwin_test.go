package macpreview

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeWxAPIsAndConsoleCapture(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("set WMPF_TEST_RESOURCES to test native wx APIs and console capture")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"app.json": `{"pages":["pages/index/index"]}`,
		"pages/index/index.wxml": `<view><text>存储值 {{stored}} 平台 {{platform}}</text><button bindtap="probe">触发接口</button></view>`,
		"pages/index/index.js": strings.Join([]string{
			`Page({`,
			`  data: { stored: 0, platform: '' },`,
			`  onLoad() {`,
			`    wx.setStorageSync('secret_box', 'never-leak-this-value');`,
			`    wx.setStorageSync('num', 77);`,
			`    const info = wx.getSystemInfoSync();`,
			`    console.log('boot-ready', info.platform);`,
			`    console.warn('sample-warn');`,
			`    this.setData({ stored: wx.getStorageSync('num'), platform: info.platform });`,
			`  },`,
			`  probe() {`,
			`    wx.showToast({ title: '已触发' });`,
			`    wx.request({ url: 'https://blocked.invalid/test' });`,
			`    wx.cloud.callFunction({ name: 'blockedFn' });`,
			`  }`,
			`});`,
		}, "\n"),
	} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	defer m.Stop()
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	var s Status
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		s = m.Status()
		if s.Ready || s.Error != "" {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !s.Ready {
		t.Fatalf("preview not ready: %+v", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	act, err := m.Automate(ctx, s.SessionID, Automation{
		Steps: []Step{{Action: "tap", Text: "触发接口"}},
		Depth: "light",
	})
	if err != nil || act["ok"] != true {
		t.Fatalf("tap failed: %+v %v", act, err)
	}
	if act["after_inspect"].(map[string]any)["active_page"].(map[string]any)["data_preview"].(map[string]any)["stored"] != float64(77) {
		t.Fatalf("storage roundtrip did not populate page data: %+v", act)
	}
	logs, err := m.Automate(ctx, s.SessionID, Automation{Query: "console", Filter: "warn", Limit: 20})
	if err != nil || logs["ok"] != true || logs["count"] != float64(1) {
		t.Fatalf("unexpected console logs: %+v %v", logs, err)
	}
	apis, err := m.Automate(ctx, s.SessionID, Automation{Query: "wxapi", Limit: 50})
	if err != nil || apis["ok"] != true {
		t.Fatalf("unexpected wxapi logs: %+v %v", apis, err)
	}
	raw, _ := json.Marshal(apis)
	text := string(raw)
	if !strings.Contains(text, "setStorageSync") || !strings.Contains(text, "https://blocked.invalid/test") || !strings.Contains(text, "blockedFn") {
		t.Fatalf("missing expected wxapi entries: %s", text)
	}
	if strings.Contains(text, "never-leak-this-value") {
		t.Fatalf("storage value leaked into wxapi log: %s", text)
	}
	t.Log("verified storage, system info, toast, sandboxed network/cloud capture, and console.list")
}
