package macpreview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNativeLocalAutomation(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires signed native window")
	}
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(""); err != nil {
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
	run := func(req Automation) map[string]any {
		t.Helper()
		out, err := m.Automate(ctx, id, req)
		if err != nil {
			t.Fatal(err, m.Status())
		}
		return out
	}
	ui := run(Automation{Depth: "ui"})
	b, _ := json.Marshal(ui)
	if !strings.Contains(string(b), "计数加一") || !strings.Contains(string(b), "点击次数 0") {
		t.Fatalf("no visible count: %.1400s", b)
	}
	var ref string
	for _, r := range ui["ui"].(map[string]any)["elements"].([]any) {
		el := r.(map[string]any)
		if el["text"] == "计数加一" {
			ref = el["ref"].(string)
		}
	}
	if !strings.HasPrefix(ref, "@e") {
		t.Fatal("no live ref")
	}
	act := func(step Step) map[string]any { return run(Automation{Steps: []Step{step}, Depth: "ui"}) }
	got := act(Step{Action: "tap", Ref: ref})
	b, _ = json.Marshal(got)
	if got["ok"] != true || !strings.Contains(string(b), "点击次数 1") {
		t.Fatalf("tap failed: %.1500s", b)
	}
	got = act(Step{Action: "tap", Text: "查看详情"})
	if got["ok"] != true || m.Status().Route != "pages/detail/detail" || m.Status().Depth != 2 {
		t.Fatal(got, m.Status())
	}
	if got = act(Step{Action: "tap", Ref: ref}); got["ok"] != false || got["code"] != "stale_ref" {
		t.Fatal(got)
	}
	got = run(Automation{Batch: true, Depth: "ui", Steps: []Step{{Action: "back"}, {Action: "tap", Text: "计数加一"}, {Action: "tap", Text: "统计"}}})
	b, _ = json.Marshal(got)
	if got["ok"] != true || !strings.Contains(string(b), "首页计数 2") || m.Status().Route != "pages/stats/stats" {
		t.Fatal(got, m.Status())
	}
	t.Log("verified", ref, "count=2, stack and tab", m.Status().Route)
	if _, err := m.Automate(ctx, "wrong", Automation{}); err == nil {
		t.Fatal("stale session")
	}
	if _, err := m.SetHidden(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Automate(ctx, id, Automation{}); err == nil {
		t.Fatal("hidden preview")
	}
}

func TestAutomationValidation(t *testing.T) {
	for i, req := range []Automation{
		{Depth: "script"}, {MaxElements: 301}, {Steps: []Step{{Action: "tap"}}},
		{Steps: []Step{{Action: "tap", Ref: "@e1", Text: "button"}}}, {Steps: []Step{{Action: "invoke_handler"}}},
		{Steps: []Step{{Action: "navigate", Path: "https://example.invalid"}}}, {Steps: []Step{{Action: "navigate", Path: "../other"}}},
		{Batch: true, Steps: make([]Step, 21)}, {Batch: true}, {Steps: []Step{{Action: "back", Delta: -1}}},
	} {
		if _, err := req.prepare([]string{"home"}); err == nil {
			t.Error(fmt.Sprint("invalid request ", i))
		}
	}
}

func TestNativeAutomationLongPage(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires native window")
	}
	var page strings.Builder
	for i := 0; i < 44; i++ {
		fmt.Fprintf(&page, "<text>第%d项测试文字</text>", i)
	}
	page.WriteString("<view style=\"height:900px\"></view><button bind:tap=\"add\">页尾</button>")
	dir := writeTestProject(t, map[string]string{
		"app.json":  `{"pages":["home","other"]}`,
		"home.wxml": page.String(), "home.wxss": "text {display:block;font-size:10px;line-height:11px}",
		"home.js":    `Page({data:{token:654321,hidden:"private-data",count:0},add(){this.setData({count:1})}})`,
		"other.wxml": "<text>下一页</text>", "other.js": `Page({})`,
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
	run := func(a Automation) map[string]any {
		t.Helper()
		out, err := m.Automate(ctx, m.Status().SessionID, a)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := run(Automation{Depth: "full"})
	b, _ := json.Marshal(got)
	if len(b) < 4000 || strings.Contains(string(b), "private-data") || strings.Contains(string(b), "654321") || strings.Contains(string(b), "页尾") || !strings.Contains(string(b), "第43项测试文字") {
		t.Fatalf("unexpected long page len %d: %.550s", len(b), b)
	}
	t.Log("received", len(b), "bytes via multi-part reply")
	got = run(Automation{Depth: "ui", MaxElements: 2})
	ui := got["ui"].(map[string]any)
	if ui["truncated"] != true || len(ui["elements"].([]any)) != 2 {
		t.Fatal(ui)
	}
	got = run(Automation{Batch: true, Continue: true, Depth: "light", Steps: []Step{
		{Action: "tap", Text: "页尾"}, {Action: "scroll", Direction: "down", Distance: 1500}, {Action: "tap", Text: "页尾", MatchMode: "exact"},
	}})
	if got["ok"] != false || got["steps_succeeded"] != float64(2) || got["after_inspect"].(map[string]any)["active_page"].(map[string]any)["data_preview"].(map[string]any)["count"] != float64(1) {
		t.Fatal(got)
	}
	got = run(Automation{Steps: []Step{{Action: "navigate", Path: "other", Method: "navigateTo"}}})
	if got["ok"] != true || m.Status().Route != "other" || m.Status().Depth != 2 {
		t.Fatal(got, m.Status())
	}
}

func TestCancelLocalAutomation(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	m := New("", "")
	m.state = Status{Running: true, Ready: true, SessionID: "one"}
	m.control = &control{input: w, routes: []string{"home"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := m.Automate(ctx, "one", Automation{Batch: true, Steps: []Step{{Action: "tap", Text: "计数"}}})
		done <- err
	}()
	dec := json.NewDecoder(r)
	var start command
	if err := dec.Decode(&start); err != nil || start.Op != "automation" {
		t.Fatal(err, start)
	}
	cancel()
	ack := make(chan command, 1)
	go func() { var stop command; _ = dec.Decode(&stop); ack <- stop }()
	select {
	case stop := <-ack:
		if stop.Op != "abortAutomation" || stop.Seq != start.Seq || stop.Task != nil {
			t.Fatal(stop)
		}
	case <-time.After(time.Second):
		t.Fatal("missing batch cancellation")
	}
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
}
