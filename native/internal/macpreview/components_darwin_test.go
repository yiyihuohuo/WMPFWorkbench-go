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

func TestNativeComponentProject(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires native host")
	}
	dir := writeTestProject(t, map[string]string{
		"app.json":        `{"pages":["pages/main","end"],"usingComponents":{"banner":"/parts/banner"}}`,
		"app.js":          `const state=require('./lib');state.value=21;App({state})`,
		"lib/index.js":    `exports.value=require("./seed.json").initial;exports.peer=require("./peer")`,
		"lib/peer.js":     `module.exports=require("./index")`,
		"lib/seed.json":   `{"initial":0}`,
		"pages/main.json": `{"usingComponents":{"box":"../parts/box"}}`,
		"pages/main.js": `const lib=require('../lib/index.js')
    // require('./not-real')
    Page({data:{n:lib.value},changed(e){this.setData({n:e.detail})},onReady(){
      if (getApp().state!==lib || lib.peer!==lib || this.data.n!==21)throw Error("shared state")
      const el=document.querySelector('box counter button')
      if (getComputedStyle(document.querySelector('page > text.step')).fontSize==='23px')throw Error("style leak")
      if (!el || getComputedStyle(el).fontSize!=='23px')throw Error("style")
    }})`,
		"pages/main.wxml":   `<banner/><box value="{{n}}" bind:changed="changed"><text>插槽内容</text></box><text class="step">当前值 {{n}}</text>`,
		"parts/banner.json": `{"component":true}`,
		"parts/banner.wxml": `<include src="./label.wxml"/>`, "parts/label.wxml": "<text>本地组件</text>",
		"parts/banner.js":       `Component({})`,
		"parts/box.json":        `{"component":true,"usingComponents":{"counter":"./counter"}}`,
		"parts/box.js":          `Component({properties:{value:Number},methods:{relay(e){this.triggerEvent("changed",e.detail)}}})`,
		"parts/box.wxml":        `<counter value="{{value}}" bind:increment="relay"/><slot/>`,
		"parts/counter.json":    `{"component":true}`,
		"parts/counter.wxml":    `<import src="/parts/label-data.wxml"/><template is="count" data="{{value}}"/><button class="step" bind:tap="add">组件加一</button>`,
		"parts/label-data.wxml": `<template name="count"><text>子组件 {{value}}</text></template>`,
		"parts/counter.wxss":    ".step {font-size:23px}",
		"parts/behavior.js":     `module.exports=Behavior({methods:{next(){return this.data.value+1}}})`,
		"parts/counter.js": `const lib=require('/lib')
     Component({behaviors:[require("./behavior")],properties:{value:Number},lifetimes:{attached(){lib.attached=true},detached(){lib.detached=true}},
        methods:{add(){this.triggerEvent('increment',this.next())}}})`,
		"end.js":   `Page({onReady(){const lib=getApp().state;if(!lib.attached||!lib.detached)throw Error("lifetime")}})`,
		"end.wxml": "<text>完成</text>",
	})
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(dir); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for !m.Status().Ready {
		if s := m.Status(); !s.Running || ctx.Err() != nil {
			t.Fatal(s)
		}
		time.Sleep(100 * time.Millisecond)
	}
	id := m.Status().SessionID
	paths, err := m.Routes(id)
	if err != nil || len(paths) != 2 {
		t.Fatal(paths, err)
	}
	out, err := m.Automate(ctx, id, Automation{Depth: "ui", Steps: []Step{{Action: "tap", Text: "组件加一"}}})
	b, _ := json.Marshal(out)
	if err != nil || !strings.Contains(string(b), "当前值 22") || !strings.Contains(string(b), "子组件 22") || !strings.Contains(string(b), "本地组件") || !strings.Contains(string(b), "插槽内容") {
		t.Fatal(err, string(b))
	}
	if s, err := m.Navigate(ctx, id, "end", "reLaunch"); err != nil || s.Route != "end" {
		t.Fatal(s, err)
	}
	t.Log("component tap updated both views to 22 and detached on reLaunch")
}

func TestCompiledDependenciesConfined(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires bundled compiler")
	}
	for _, tc := range []struct{ file, content string }{
		{"main.js", `const s=require("../outside");Page({})`},
		{"main.js", `const s=require("./outside");Page({})`},
		{"main.js", `const s=require("fs");Page({})`},
		{"main.js", `const s=require(getApp().lib);Page({})`},
		{"main.json", `{"usingComponents":{"x":"../outside"}}`},
		{"main.json", `{"usingComponents":{"x":"./outside"}}`},
		{"main.wxml", `<include src="./outside.wxml"/>`},
	} {
		dir := writeTestProject(t, map[string]string{
			"app.json": `{"pages":["main"]}`, "main.js": "Page({})", "main.wxml": "<view/>",
		})
		if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		for ext, data := range map[string]string{".json": `{"component":true}`, ".wxml": "<text>outside</text>", ".js": "module.exports={}"} {
			outside := filepath.Join(t.TempDir(), "outside"+ext)
			if err := os.WriteFile(outside, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(dir, "outside"+ext)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := compileProject(context.Background(), res, dir); err == nil {
			t.Errorf("accepted %s", tc.content)
		}
	}
}

func TestDependencyDiagnostics(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires bundled compiler")
	}
	for _, tc := range []struct{ script, helper, want string }{
		{"require('./missing')", "", "main.js · 找不到本地模块 ./missing"},
		{"require('./lib')", "const v = 1\nconst = 2", "lib.js:2:7"},
		{"require('./lib')", "require('./lib.json')", "lib.json · JSON 无效"},
		{"require(variable)", "", "main.js:1:1"},
	} {
		dir := writeTestProject(t, map[string]string{
			"app.json": "{\"pages\":[\"main\"]}", "main.js": tc.script, "main.wxml": "<view/>", "lib.js": tc.helper, "lib.json": "{",
		})
		if _, err := compileProject(context.Background(), res, dir); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

func TestLocalComponentManifest(t *testing.T) {
	files := map[string]string{
		"app.json": "{\"pages\":[\"home\"],\"usingComponents\":{\"box\":\"/parts/box\"}}",
		"home.js":  "Page({})", "home.wxml": "<box/>", "home.json": "{\"usingComponents\":{\"other\":\"./parts/box\"}}",
		"parts/box.js": "Component({})", "parts/box.json": "{\"component\":true}", "parts/box.wxml": "<view/>",
	}
	proj, err := readProject(writeTestProject(t, files))
	if err != nil || len(proj.Components) != 1 || len(proj.Pages) != 1 || proj.Pages[0].Config.Using["other"] != "/parts/box" {
		t.Fatal(proj, err)
	}
	for _, bad := range []string{"{}", "{\"component\":true,\"usingComponents\":{\"a\":\"/home\"}}", "{\"component\":true,\"usingComponents\":{\"b\":\"plugin://example/box\"}}"} {
		files["parts/box.json"] = bad
		if _, err := readProject(writeTestProject(t, files)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
