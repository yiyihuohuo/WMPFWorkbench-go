package macpreview

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLocalRouteTargets(t *testing.T) {
	routes := []string{"home", "pages/view"}
	for _, p := range []string{"", "https://example.com", "//home", "../home", "home#foo", "home?x=%zz", "missing", "home\n"} {
		if _, _, err := resolveRoute(routes, p); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	index, query, err := resolveRoute(routes, "/pages/view?name=测试&value=%27")
	if err != nil || index != 1 || query["name"] != "测试" || query["value"] != "'" {
		t.Fatalf("%v %v %v", index, query, err)
	}
}

func TestLiveWindowControl(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires native window")
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":  `{"pages":["home","detail"]}`,
		"home.wxml": "<view>home</view>", "home.js": "Page({})",
		"detail.wxml": "<view>detail</view>", "detail.js": `Page({onLoad(query){if(query.name!=="测试"||query.key!=="a'b")throw Error("bad query")}})`,
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for !m.Status().Ready {
		if s := m.Status(); !s.Running || ctx.Err() != nil {
			t.Fatalf("not ready %+v", s)
		}
		time.Sleep(100 * time.Millisecond)
	}
	start := m.Status()
	if start.SessionID == "" {
		t.Fatal("missing session")
	}
	if _, err := m.SetHidden(ctx, "old", true); err == nil {
		t.Fatal("stale session accepted")
	}
	if _, err := m.Navigate(ctx, start.SessionID, "unknown", "navigateTo"); err == nil {
		t.Fatal("unknown route accepted")
	}
	for _, hide := range []bool{true, false} {
		s, err := m.SetHidden(ctx, start.SessionID, hide)
		if err != nil || s.Hidden != hide || s.WidgetID != start.WidgetID || !s.Ready {
			t.Fatalf("visibility=%v %+v %v", hide, s, err)
		}
	}
	for _, tc := range []struct {
		path, method, route string
		depth               int
	}{
		{"/detail?name=测试&key=a%27b", "navigateTo", "detail", 2},
		{"home", "redirectTo", "home", 2}, {"home", "reLaunch", "home", 1},
	} {
		got, err := m.Navigate(ctx, start.SessionID, tc.path, tc.method)
		if err != nil || got.Route != tc.route || got.Depth != tc.depth || got.WidgetID != start.WidgetID {
			t.Fatalf("navigation %s %+v %v, status %+v", tc.method, got, err, m.Status())
		}
		t.Log(tc.method, got.Route, got.Depth)
	}
	if err := m.CloseSession("old"); err == nil || !m.Status().Running {
		t.Fatal("closed wrong session")
	}
	if err := m.CloseSession(start.SessionID); err != nil || m.Status().Running {
		t.Fatal("close failed")
	}
}

func TestTabBarManifest(t *testing.T) {
	for _, tabs := range []string{`[{"pagePath":"home"},{"pagePath":"unknown"}]`, `[{"pagePath":"home"},{"pagePath":"home"}]`} {
		dir := writeTestProject(t, map[string]string{
			"app.json": `{"pages":["home"],"tabBar":{"list":` + tabs + `}}`,
			"home.js":  "Page({})", "home.wxml": "<view/>",
		})
		if _, err := readProject(dir); err == nil {
			t.Fatalf("accepted invalid tabs %s", tabs)
		}
	}
}

func TestNativeTabStateAndLaunchQuery(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires bundled resources")
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":     `{"pages":["other","home","details"],"tabBar":{"list":[{"pagePath":"home","text":"首页"},{"pagePath":"other","text":"其他"}]}}`,
		"app.js":       `App({visits:0,onLaunch(o){if(o.path!=="home"||o.query.q!=="启动")throw Error("bad entry")}})`,
		"home.wxml":    "<view>home</view>",
		"home.js":      `Page({onLoad(q){if(q.q!=="启动"||++getApp().visits!==1)throw Error("tab lost");this.stored=73},onShow(){if(this.stored!==73)throw Error("state lost")}})`,
		"other.wxml":   "<view>other</view>",
		"other.js":     `Page({onLoad(){if(getCurrentPages().length!==1||!getApp().closed)throw Error("uncleared pages")}})`,
		"details.wxml": "<view>details</view>",
		"details.js":   `Page({onUnload(){getApp().closed=true}})`,
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	id, err := m.Begin(dir, "touristappid", "/home?q=启动")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	for !m.Status().Ready {
		if s := m.Status(); !s.Running || ctx.Err() != nil {
			t.Fatalf("not ready %+v", s)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if s := m.Status(); s.Route != "home" {
		t.Fatal(s)
	}
	for _, tc := range []struct {
		path, method string
		depth        int
	}{
		{"other", "navigateTo", 0}, {"details", "switchTab", 0}, {"details", "navigateTo", 2}, {"other", "switchTab", 1}, {"home", "switchTab", 1}, {"home", "switchTab", 1},
	} {
		s, err := m.Navigate(ctx, id, tc.path, tc.method)
		if tc.depth == 0 && err != nil {
			continue
		}
		if err != nil || s.Route != tc.path || s.Depth != tc.depth {
			t.Fatalf("%+v, status=%+v err=%v", tc, m.Status(), err)
		}
	}
}
