package macpreview

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAllDeclaredRoutesConfined(t *testing.T) {
	for _, routes := range []string{`["home","../outside"]`, `["home","home"]`, `["home","/absolute"]`, `["home","other?key=val"]`} {
		dir := writeTestProject(t, map[string]string{
			"app.json": `{"pages":` + routes + `}`, "home.js": "Page({})", "home.wxml": "<view/>",
		})
		if _, err := readProject(dir); err == nil {
			t.Errorf("accepted invalid pages %s", routes)
		}
	}
}

// The fixture only reaches the final route after proving lifecycle order,
// preserved data, query decoding and stack replacement in the actual renderer.
func TestNativePageNavigation(t *testing.T) {
	resources := os.Getenv("WMPF_TEST_RESOURCES")
	if resources == "" {
		t.Skip("set WMPF_TEST_RESOURCES to run the native app fixture")
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":  `{"pages":["done","home","detail"],"entryPagePath":"home","subpackages":[{"root":"extras","pages":["next"]}]}`,
		"app.js":    `App({events:[],onLaunch(o){this.events.push(o.path)},onShow(){this.events.push("show")}})`,
		"home.wxml": `<view>{{count}}</view>`,
		"home.js": `Page({
			data:{count:0},
			onLoad(){getApp().events.push("load");this.setData({count:7})},
			onShow(){
				const app=getApp()
				if(app.events.length===3)app.events.push("first")
				else if(this.data.count===7 && app.events.join(",")==="home,show,load,first,ready,hide,detail,unload,next,back")
					wx.reLaunch({url:"/done"})
			},
			onReady(){
				getApp().events.push("ready")
				wx.navigateTo({url:"./detail?name=%E9%AA%8C%E8%AF%81"})
			},
			onHide(){getApp().events.push("hide")},
			onUnload(){getApp().events.push("exit")}
		})`,
		"detail.wxml": "<view>detail</view>",
		"detail.js": `Page({
			onLoad(q){if(q.name==="验证" && this.route==="detail" && getCurrentPages().length===2)getApp().events.push("detail")},
			onReady(){wx.redirectTo({url:"/extras/next"})},
			onUnload(){getApp().events.push("unload")}
		})`,
		"extras/next.wxml": "<view>next</view>",
		"extras/next.js": `Page({
			onShow(){getApp().events.push("next")},
			onReady(){wx.navigateTo({url:"/unknown",fail(){wx.navigateBack()}})},
			onUnload(){getApp().events.push("back")}
		})`,
		"done.wxml": "<view>done</view>",
		"done.js":   `Page({onLoad(){if(getApp().events.at(-1)!=="exit" || getCurrentPages().length!==1)throw Error("invalid stack")}})`,
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", resources)
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	until := time.Now().Add(35 * time.Second)
	for time.Now().Before(until) {
		s := m.Status()
		if !s.Running {
			t.Fatalf("navigation stopped %+v", s)
		}
		if s.Ready && s.Route == "done" && s.Depth == 1 {
			t.Logf("validated lifecycle and navigation %+v", s)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("navigation incomplete %+v", m.Status())
}

func TestBundledCompiler(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("set WMPF_TEST_RESOURCES for the packaged compiler")
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	dir := writeTestProject(t, map[string]string{
		"app.json":   `{"pages":["index"]}`,
		"index.js":   "throw Error('renderer only')",
		"index.wxml": "<view>你好 🚀 {{message}}</view>",
	})
	doc, err := compileProject(context.Background(), res, dir)
	if err != nil || !bytes.Contains(doc.html, []byte("renderer only")) || !bytes.Contains(doc.html, []byte("你好")) {
		t.Fatalf("Unicode page did not compile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.wxml"), []byte("<view>{{</view>"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := compileProject(context.Background(), res, dir); err == nil || !strings.Contains(err.Error(), "index.wxml:1:") {
		t.Fatalf("no WXML source location: %v", err)
	}
}

func TestDevToolsProjectAndSubpackages(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("project.config.json", `{"miniprogramRoot":"./miniprogram/"}`)
	write("miniprogram/app.json", `{"pages":["home"],"subPackages":[{"root":"extra/","pages":["view"]}]}`)
	for _, route := range []string{"home", "extra/view"} {
		write("miniprogram/"+route+".wxml", "<view/>")
		write("miniprogram/"+route+".js", "Page({})")
	}
	for _, dir := range []string{root, filepath.Join(root, "miniprogram")} {
		p, err := readProject(dir)
		if err != nil || p.Entry != "home" || len(p.Pages) != 2 || p.Pages[1].Route != "extra/view" {
			t.Fatalf("project routes %+v: %v", p, err)
		}
	}
	write("miniprogram/app.json", `{"pages":["home"],"subpackages":[{"root":"../","pages":["outside"]}]}`)
	if _, err := readProject(root); err == nil {
		t.Fatal("subpackage escaped source tree")
	}
	write("miniprogram/app.json", `{"pages":["home"]}`)
	write("project.config.json", `{"miniprogramRoot":"../miniprogram"}`)
	if _, err := readProject(root); err == nil {
		t.Fatal("invalid root accepted")
	}
	outside := writeTestProject(t, map[string]string{"app.json": `{"pages":["home"]}`, "home.wxml": "<view/>", "home.js": "Page({})"})
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	write("project.config.json", `{"miniprogramRoot":"linked/"}`)
	if _, err := readProject(root); err == nil {
		t.Fatal("source symlink escaped selection")
	}
}

func TestScriptFailureIsDistinctFromRuntimeFailure(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires signed native host")
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":   `{"pages":["index"]}`,
		"index.wxml": "<view/>",
		"index.js":   `Page({onLoad(){throw new Error("private-test-value")}})`,
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	until := time.Now().Add(35 * time.Second)
	for time.Now().Before(until) {
		s := m.Status()
		if s.Ready {
			t.Fatal("script failure reported as ready")
		}
		if !s.Running {
			if s.AppletManagerV3 != (s.Engine == "wmpf") || s.Stage != "加载页面脚本" || !strings.Contains(s.Error, "页面脚本") || strings.Contains(s.Error, "private-test-value") {
				t.Fatalf("wrong failure %+v", s)
			}
			t.Logf("script error reported %+v", s)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no error from broken page")
}

func TestOversizedSubpackageRouteIsRejectedBeforeExpansion(t *testing.T) {
	dir := writeTestProject(t, map[string]string{
		"app.json": `{"pages":["home"],"subPackages":[{"root":"` + strings.Repeat("x", 1024) + `","pages":["view"]}]}`,
	})
	if _, err := readProject(dir); err == nil || !strings.Contains(err.Error(), "分包目录") {
		t.Fatalf("not rejected at manifest validation: %v", err)
	}
}

// A background WebView can postpone frame callbacks. Reproduce that state
// without changing the visibility of the user's other windows.
func TestNativeDelayedFrame(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires signed native host")
	}
	// Simulate a missing first title update as the SDK reparents the view.
	dropInitial := ""
	if os.Getenv("WMPF_PREVIEW_ENGINE") == "wmpf" {
		dropInitial = `
         const title=Object.getOwnPropertyDescriptor(Document.prototype,'title')
         let dropped=false
         Object.defineProperty(document,'title',{get(){return title.get.call(this)},set(text){
           if (!dropped && text.startsWith('Workbench-')) {dropped=true;return}
           title.set.call(this,text)
         }})
        `
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":  `{"pages":["home"]}`,
		"home.wxml": "<view>ready</view>",
		"home.js": `Page({
    onLoad(){window.requestAnimationFrame = fn => setTimeout(fn, 5000); ` + dropInitial + `},
    onReady(){ if(this.called) throw Error("ready twice");this.called=true }
  })`,
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	deadline := time.Now().Add(35 * time.Second)
	var loaded time.Time
	for time.Now().Before(deadline) {
		s := m.Status()
		if !s.Running {
			t.Fatal(s)
		}
		if s.Stage == stages["frame"] && loaded.IsZero() {
			loaded = time.Now()
		}
		if !loaded.IsZero() && time.Since(loaded) > 3*time.Second {
			t.Fatal("page still waiting for animation callback", s)
		}
		if s.Ready && s.Route == "home" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(m.Status())
}
