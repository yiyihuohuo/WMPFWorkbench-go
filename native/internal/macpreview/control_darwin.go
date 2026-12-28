package macpreview

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Only the active view's declared route indices and fixed actions cross the
// control pipe. Project scripts, filenames and arbitrary URLs are not commands.
type command struct {
	Task  *Automation       `json:"task,omitempty"`
	Seq   int               `json:"seq"`
	Op    string            `json:"op"`
	Index int               `json:"index"`
	Query map[string]string `json:"query,omitempty"`
}
type response struct {
	data  map[string]any
	png   []byte
	state Status
	err   error
}
type control struct {
	tabs     map[string]bool
	input    io.Writer
	routes   []string
	seq      int
	probeSeq int
	taskSeq  int
	pending  chan response
}

func resolveRoute(routes []string, path string) (int, map[string]string, error) {
	target, raw, _ := strings.Cut(strings.TrimPrefix(path, "/"), "?")
	index := slices.Index(routes, target)
	if index < 0 || strings.Contains(path, "#") || len(raw) > 2048 {
		return -1, nil, errors.New("请指定项目内已声明的页面路径，查询参数最多 2048 字节")
	}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return -1, nil, errors.New("页面参数编码无效")
	}
	query := map[string]string{}
	for key, values := range params {
		query[key] = values[len(values)-1]
	}
	return index, query, nil
}

type Route struct {
	Path string `json:"path"`
	Tab  bool   `json:"tab"`
}

func (m *Manager) Routes(session string) ([]Route, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.Ready || m.control == nil || session != "" && session != m.state.SessionID {
		return nil, errors.New("当前预览会话不可用")
	}
	list := make([]Route, 0, len(m.control.routes))
	for _, path := range m.control.routes {
		list = append(list, Route{Path: path, Tab: m.control.tabs[path]})
	}
	return list, nil
}

func (m *Manager) Navigate(ctx context.Context, session, path, method string) (Status, error) {
	if method == "" {
		method = "reLaunch"
	}
	switch method {
	case "navigateTo", "redirectTo", "reLaunch", "switchTab":
	default:
		return Status{}, errors.New("当前仅支持 navigateTo、redirectTo、reLaunch 和 switchTab")
	}
	before := m.Status().Route
	s, err := m.send(ctx, session, method, path)
	m.mu.Lock()
	if m.state.Running {
		target, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "?")
		entry := TraceEntry{Action: "route.navigate", Method: method, Target: target, RouteBefore: before, RouteAfter: s.Route, DepthAfter: s.Depth, OK: err == nil}
		if err != nil {
			entry.Detail = "rejected"
		}
		m.recordTrace(entry)
	}
	m.mu.Unlock()
	return s, err
}

// CheckSampleLaunch requests one offline SDK callback per built-in preview.
// It never forwards the selected project, a user-provided AppID or a URL.
func (m *Manager) CheckSampleLaunch(ctx context.Context, session string) (Status, error) {
	if session == "" {
		return Status{}, errors.New("请指定内置示例会话")
	}
	return m.send(ctx, session, "sampleLaunch", "")
}

func (m *Manager) SetHidden(ctx context.Context, session string, hide bool) (Status, error) {
	op := "show"
	if hide {
		op = "hide"
	}
	before := m.Status().Route
	s, err := m.send(ctx, session, op, "")
	m.mu.Lock()
	if m.state.Running {
		m.recordTrace(TraceEntry{Action: "set_window_visibility", Method: op, RouteBefore: before, RouteAfter: s.Route, DepthAfter: s.Depth, OK: err == nil})
	}
	m.mu.Unlock()
	return s, err
}

func (m *Manager) Screenshot(ctx context.Context, session string) ([]byte, Status, error) {
	r, err := m.exchange(ctx, session, "screenshot", "", nil)
	if err != nil {
		return nil, Status{}, err
	}
	return r.png, r.state, nil
}

func (m *Manager) screenshotReply(seq int, payload string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.control
	if c == nil || c.pending == nil || seq != c.seq {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(raw) < 8 || !bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		c.pending <- response{err: errors.New("预览窗口截图解码失败")}
		c.pending = nil
		return
	}
	c.pending <- response{png: raw, state: m.state}
	c.pending = nil
}

func (m *Manager) send(ctx context.Context, session, op, path string) (Status, error) {
	r, err := m.exchange(ctx, session, op, path, nil)
	return r.state, err
}
func (m *Manager) exchange(ctx context.Context, session, op, path string, task *Automation) (response, error) {
	if err := ctx.Err(); err != nil {
		return response{}, err
	}
	m.mu.Lock()
	c, done := m.control, m.done
	if !m.state.Ready || c == nil || session != "" && session != m.state.SessionID {
		m.mu.Unlock()
		return response{}, errors.New("当前预览会话不可用")
	}
	if c.pending != nil {
		m.mu.Unlock()
		return response{}, errors.New("请等待上一个窗口操作完成")
	}
	cmd := command{Op: op, Seq: c.seq + 1}
	if op == "sampleLaunch" {
		if !m.state.BuiltIn || m.state.AppID != "touristappid" || !m.state.AppletManagerV3 || c.probeSeq != 0 {
			m.mu.Unlock()
			return response{}, errors.New("每次启动内置示例后仅可检测一次 LaunchApplet，且需要 IAppletManagerV3")
		}
		c.probeSeq = cmd.Seq
	} else if op == "screenshot" {
		if m.state.Hidden {
			m.mu.Unlock()
			return response{}, errors.New("请先显示预览窗口再截图")
		}
	} else if op != "hide" && op != "show" {
		if m.state.Hidden {
			m.mu.Unlock()
			return response{}, errors.New("请先显示预览窗口")
		}
		var err error
		if task != nil {
			cmd.Task, err = task.prepare(c.routes)
			if err == nil {
				c.taskSeq = cmd.Seq
			}
		} else {
			cmd.Index, cmd.Query, err = resolveRoute(c.routes, path)
		}
		if err != nil {
			m.mu.Unlock()
			return response{}, err
		}
	}
	reply := make(chan response, 1)
	c.seq, c.pending = cmd.Seq, reply
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if c.pending == reply {
			c.pending = nil
		}
		m.mu.Unlock()
	}()
	if err := json.NewEncoder(c.input).Encode(cmd); err != nil {
		return response{}, err
	}
	timeout := 6 * time.Second
	if task != nil {
		timeout = 18 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	abort := func() {
		if task != nil {
			// Send the cancellation before releasing our slot to another caller.
			_ = json.NewEncoder(c.input).Encode(command{Seq: cmd.Seq, Op: "abortAutomation"})
		}
	}
	select {
	case <-ctx.Done():
		abort()
		return response{}, ctx.Err()
	case <-done:
		return response{}, errors.New("预览会话已结束")
	case <-timer.C:
		abort()
		return response{}, errors.New("等待预览窗口确认超时")
	case r := <-reply:
		return r, r.err
	}
}

// Called under m.mu, after the native acknowledgement was applied to state.
func (m *Manager) acknowledge(seq int, err error) {
	c := m.control
	if c == nil || c.pending == nil || seq != c.seq {
		return
	}
	c.pending <- response{state: m.state, err: err}
	c.pending = nil
}
