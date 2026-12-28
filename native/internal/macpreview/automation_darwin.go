package macpreview

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Step is a closed set of local operations. No source code, shell input or
// arbitrary selectors are accepted by the renderer.
type Step struct {
	Action    string `json:"action"`
	Ref       string `json:"ref,omitempty"`
	Text      string `json:"text,omitempty"`
	MatchMode string `json:"match_mode,omitempty"`
	Index     int    `json:"index,omitempty"`
	Path      string `json:"path,omitempty"`
	Method    string `json:"method,omitempty"`
	Delta     int    `json:"delta,omitempty"`
	Direction string `json:"direction,omitempty"`
	Distance  int    `json:"distance,omitempty"`
}
type Automation struct {
	Query       string `json:"query,omitempty"`
	Filter      string `json:"filter,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	Depth       string `json:"depth"`
	MaxElements int    `json:"max_elements"`
	Batch       bool   `json:"batch"`
	Continue    bool   `json:"continue"`
	Steps       []Step `json:"steps"`
}

var elementRef = regexp.MustCompile(`^@e[1-9][0-9]{0,9}$`)

func (a Automation) prepare(routes []string) (*Automation, error) {
	if a.Query != "" {
		if a.Query != "console" && a.Query != "wxapi" {
			return nil, errors.New("不支持的观测查询类型")
		}
		if len(a.Steps) > 0 || len(a.Filter) > 64 {
			return nil, errors.New("观测查询参数无效")
		}
		if a.Limit <= 0 {
			a.Limit = 50
		}
		if a.Limit > 100 {
			a.Limit = 100
		}
		return &a, nil
	}
	if len(a.Steps) > 20 || a.Batch && len(a.Steps) == 0 || !a.Batch && len(a.Steps) > 1 {
		return nil, errors.New("批量操作需要 1 到 20 个步骤")
	}
	if a.Depth == "" {
		a.Depth = "light"
		if !a.Batch && len(a.Steps) > 0 {
			a.Depth = "none"
		}
	}
	if !slices.Contains([]string{"light", "ui", "full"}, a.Depth) && !(a.Depth == "none" && len(a.Steps) > 0) {
		return nil, errors.New("请指定 light、ui 或 full 观察层级")
	}
	if a.MaxElements == 0 {
		a.MaxElements = 60
	}
	if a.MaxElements < 1 || a.MaxElements > 150 {
		return nil, errors.New("max_elements 应在 1 到 150 之间")
	}
	a.Steps = slices.Clone(a.Steps)
	for i := range a.Steps {
		s := &a.Steps[i]
		switch s.Action {
		case "tap":
			if (s.Ref == "") == (strings.TrimSpace(s.Text) == "") || s.Ref != "" && !elementRef.MatchString(s.Ref) || len(s.Text) > 512 || s.Index < 0 ||
				(s.MatchMode != "" && s.MatchMode != "exact" && s.MatchMode != "contains") {
				return nil, errors.New("tap 需要有效的 @eN 引用或按钮文字，匹配方式为 contains 或 exact")
			}
		case "navigate":
			if _, _, err := resolveRoute(routes, s.Path); err != nil {
				return nil, err
			}
			if s.Method == "" {
				s.Method = "reLaunch"
			}
			if !slices.Contains([]string{"navigateTo", "redirectTo", "reLaunch", "switchTab"}, s.Method) {
				return nil, errors.New("跳转方式无效")
			}
			s.Path = "/" + strings.TrimPrefix(s.Path, "/")
		case "back":
			if s.Delta < 0 || s.Delta > 10 {
				return nil, errors.New("返回层数无效")
			}
		case "scroll":
			if s.Direction != "" && s.Direction != "up" && s.Direction != "down" || s.Distance < 0 || s.Distance > 10000 {
				return nil, errors.New("仅支持上下滚动，距离最多 10000 像素")
			}
		default:
			return nil, errors.New("仅支持 tap、navigate、back 和 scroll")
		}
	}
	raw, err := json.Marshal(a)
	if err != nil || len(raw) > 16000 {
		return nil, errors.New("操作参数过长")
	}
	return &a, nil
}

func (m *Manager) Automate(ctx context.Context, id string, a Automation) (map[string]any, error) {
	before := m.Status().Route
	r, err := m.exchange(ctx, id, "automation", "", &a)
	if len(a.Steps) > 0 {
		m.mu.Lock()
		if m.state.Running {
			action := "applet.act"
			method := a.Steps[0].Action
			target := a.Steps[0].Ref
			if target == "" {
				target = a.Steps[0].Path
			}
			if a.Batch {
				action = "applet.batch"
				method = "batch"
				target = ""
			}
			ok := err == nil
			if ok && r.data != nil {
				if v, present := r.data["ok"].(bool); present {
					ok = v
				}
			}
			m.recordTrace(TraceEntry{
				Action: action, Method: method, Target: target,
				RouteBefore: before, RouteAfter: r.state.Route, DepthAfter: r.state.Depth, OK: ok,
			})
		}
		m.mu.Unlock()
	}
	if err != nil {
		return nil, err
	}
	if r.data == nil {
		return nil, errors.New("未收到本地页面结果")
	}
	for _, obj := range []any{r.data, r.data["after_inspect"]} {
		if out, ok := obj.(map[string]any); ok {
			out["session_id"] = r.state.SessionID
			out["appid"] = r.state.AppID
			out["mode"] = "local_preview"
		}
	}
	return r.data, nil
}

// Only the current request may publish its final observation. Do not pass
// payloads through logs, session diagnostics or native error messages.
func (m *Manager) automationReply(seq int, payload string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.control
	if c == nil || c.pending == nil || seq != c.seq || seq != c.taskSeq || seq <= 0 {
		return
	}
	var packet struct {
		Index int            `json:"index"`
		Depth int            `json:"depth"`
		Data  map[string]any `json:"data"`
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(raw) > 32768 || json.Unmarshal(raw, &packet) != nil || packet.Index < 0 || packet.Index >= len(c.routes) || packet.Depth < 1 || packet.Depth > 10 || packet.Data == nil {
		m.acknowledge(seq, errors.New("无法读取本地页面结果"))
		return
	}
	m.state.Route = c.routes[packet.Index]
	m.state.Depth = packet.Depth
	c.pending <- response{state: m.state, data: packet.Data}
	c.pending = nil
}
