// Package macpreview owns one sandboxed, out-of-process AppKit preview per desktop.
package macpreview

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Status struct {
	Engine, Fallback       string
	HostArchitecture       string
	BuiltIn                bool
	SampleLaunchCode       string
	HostPID                int
	SessionID, AppID       string
	Hidden                 bool
	Running, Ready         bool
	WidgetID, Error, Stage string
	AppletManagerV3        bool
	Route                  string
	Depth                  int
	Width, Height, Clicks  int
}
type Manager struct {
	preference         string
	report             Report
	startTime          time.Time
	login              string
	control            *control
	runtime, resources string
	mu                 sync.Mutex
	state              Status
	trace              []TraceEntry
	traceSeq           int
	cancel             context.CancelFunc
	done               chan struct{}
	onChange           func(Status)
	warmMu             sync.Mutex
	warm               *warmReleaseHost
}

func New(runtime, resources string) *Manager {
	return &Manager{runtime: runtime, resources: resources, preference: os.Getenv("WMPF_PREVIEW_ENGINE")}
}
func (m *Manager) SetOnChange(fn func(Status)) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}
func (m *Manager) emitStatusLocked() {
	fn := m.onChange
	if fn == nil {
		return
	}
	s := m.state
	go fn(s)
}
func (m *Manager) RuntimeDir() string { return m.runtime }
func (m *Manager) Status() Status     { m.mu.Lock(); defer m.mu.Unlock(); return m.state }

// LoginState is the SDK's GetUserInfo snapshot for this sandbox only.
// An absent host or callback is unknown, never assumed to be logged out.
func (m *Manager) LoginState() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.Running || m.login == "" {
		return "unknown"
	}
	return m.login
}

func (m *Manager) Start(dir string) error {
	_, err := m.Begin(dir, "", "")
	return err
}

func (m *Manager) Begin(dir, appid, path string) (string, error) {
	// Release any idle warm release host before acquiring the shared preview lock.
	m.CloseWarmRelease()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Running {
		return "", errors.New("请先关闭当前预览")
	}
	m.beginReport()
	m.login = ""
	m.trace = nil
	m.traceSeq = 0
	m.state = Status{}
	m.recordStage("components")
	successful := false
	defer func() {
		if !successful {
			m.finishReport(true)
		}
	}()
	if err := m.checkRuntime(); err != nil {
		return "", err
	}
	m.recordStage("lock")
	app, lib := m.runtimePaths()
	lock, err := acquireHostLock()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.recordStage("compile")
	m.cancel = cancel
	done := make(chan struct{})
	m.done = done
	m.state = Status{BuiltIn: dir == "", SessionID: "mac-" + rand.Text(), Running: true, Stage: "编译本地项目"}
	m.emitStatusLocked()
	go func() {
		defer close(done)
		err := m.run(ctx, dir, app, lib, appid, path)
		m.mu.Lock()
		defer m.mu.Unlock()
		lock.Close()
		m.control = nil
		m.finishReport(err != nil && ctx.Err() == nil)
		if err != nil && ctx.Err() == nil {
			m.state = Status{Engine: m.state.Engine, Fallback: m.state.Fallback, SessionID: m.state.SessionID, AppID: m.state.AppID, Stage: m.state.Stage, AppletManagerV3: m.state.AppletManagerV3, Error: err.Error()}
		} else {
			m.state = Status{}
		}
		m.emitStatusLocked()
		cancel()
	}()
	successful = true
	return m.state.SessionID, nil
}
func acquireHostLock() (*os.File, error) {
	// The sandbox container is shared by all desktop and stdio instances,
	// including different workspace roots. Hold one per-user lock until cleanup.
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	dirLock := filepath.Join(cache, "WMPFWorkbench")
	if err := os.MkdirAll(dirLock, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dirLock, "preview.lock"), os.O_CREATE|os.O_RDWR|syscall.O_EXLOCK|syscall.O_NONBLOCK, 0600)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, errors.New("已有其他工作台或 MCP 进程在预览，请先停止该预览")
	}
	if err != nil {
		return nil, err
	}
	return lock, nil
}

func (m *Manager) Stop() {
	_ = m.CloseSession("")
	m.CloseWarmRelease()
}

func (m *Manager) CloseSession(session string) error {
	m.mu.Lock()
	if session != "" && session != m.state.SessionID {
		m.mu.Unlock()
		return errors.New("指定的会话已结束")
	}
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return nil
}

func (m *Manager) run(ctx context.Context, dir, app, lib, appid, path string) error {
	project, err := compileLaunch(ctx, m.resources, dir, appid, path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.state.AppID = project.appid
	m.recordStage("host")
	m.state.Stage = "准备预览宿主"
	m.mu.Unlock()
	engine, reason, err := m.selectHost(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.state.Engine, m.state.Fallback = engine, reason
	m.recordStage(engine)
	m.mu.Unlock()
	if engine == "webkit" {
		return m.runWebKit(ctx, project)
	}
	err = m.runWMPF(ctx, project, app, lib)
	if err == nil || ctx.Err() != nil || !m.prepareFallback() {
		return err
	}
	return m.runWebKit(ctx, project)
}

// Only retry initialization before the SDK receives the document. Never
// replay user code after CreateWebView2, a script failure or a window close.
func (m *Manager) prepareFallback() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.preference == "wmpf" || m.state.Ready || m.report.Failure != "" || m.require(webkitHost) != nil {
		return false
	}
	switch m.state.Stage {
	case "准备预览宿主", stages["framework"], stages["shim"], stages["bundle"], stages["core"], stages["context"], stages["applet"]:
	default:
		return false
	}
	m.state = Status{Engine: "webkit", Fallback: "bootstrap", Running: true, AppID: m.state.AppID, BuiltIn: m.state.BuiltIn, SessionID: m.state.SessionID, Stage: "切换到 WebKit"}
	m.control = nil
	m.login = ""
	m.report.XWeb, m.report.PublicLib = 0, 0
	m.recordStage("webkit")
	return true
}

func (m *Manager) runWMPF(ctx context.Context, project compiledProject, app, lib string) error {
	return m.runHost(ctx, project, app, lib, nil)
}

func (m *Manager) runHost(ctx context.Context, project compiledProject, app, lib string, release *releaseSession) error {
	tmp, err := os.MkdirTemp("", "wmpf-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	bundle := filepath.Join(tmp, "PreviewHost.app")
	contents := filepath.Join(bundle, "Contents")
	bin := filepath.Join(contents, "MacOS")
	res := filepath.Join(contents, "Resources")
	for _, p := range []string{bin, res} {
		if err := os.MkdirAll(p, 0700); err != nil {
			return err
		}
	}
	// Clone the signed nested bundle only for AppShim resource discovery.
	if err := verifyRuntimeBundles(ctx, app, lib, release != nil); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "/bin/cp", "-cR", app, bin).Run(); err != nil {
		return fmt.Errorf("无法克隆运行资源，请检查 APFS 卷 · %w", err)
	}
	exe := filepath.Join(bin, "PreviewHost")
	for name, path := range map[string]string{"PreviewHost": exe, "PreviewHost.plist": filepath.Join(contents, "Info.plist")} {
		data, err := os.ReadFile(filepath.Join(m.resources, name))
		if err != nil {
			return err
		}
		if err = os.WriteFile(path, data, 0700); err != nil {
			return err
		}
	}
	if release == nil {
		if err = os.WriteFile(filepath.Join(res, "page.html"), project.html, 0600); err != nil {
			return err
		}
	}
	// Reserve the host PID before signing. No command or project data goes through the shell.
	cmd := exec.Command("/bin/sh", "-c", `read -r ok && [ "$ok" = start ] && exec "$@"`, "gate", exe, lib, m.runtime)
	if release != nil && release.loginOnly {
		cmd.Args = append(cmd.Args, "login-check")
	} else if release != nil {
		cmd.Args = append(cmd.Args, "release")
	}
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	m.mu.Lock()
	m.state.HostPID = pid
	m.mu.Unlock()
	defer func() {
		stopHostProcess(input, pid, waitCh)
		if home, e := os.UserHomeDir(); e == nil {
			root := filepath.Join(home, "Library/Containers/local.workbench.PreviewHost/Data/tmp")
			os.RemoveAll(filepath.Join(root, fmt.Sprintf("preview-%d", pid)))
		}
	}()
	if err = sign(ctx, bundle, tmp, pid, release != nil); err != nil {
		return err
	}
	if _, err = io.WriteString(input, "start\n"); err != nil {
		return err
	}
	if release != nil {
		return release.watch(ctx, pid, output, input)
	}
	m.mu.Lock()
	m.control = &control{input: input, routes: project.routes, tabs: project.tabs}
	m.mu.Unlock()
	return m.watch(ctx, output, input, project.routes)
}

func sign(ctx context.Context, bundle, tmp string, pid int, online bool) error {
	const ns = "local.workbench.PreviewHost.MachPortRendezvousServer."
	var ent strings.Builder
	ent.WriteString(`<plist version="1.0"><dict>
 <key>com.apple.security.app-sandbox</key><true/>
 <key>com.apple.security.cs.allow-jit</key><true/>
 <key>com.apple.security.temporary-exception.mach-register.global-name</key>
 <array><string>` + ns + `*</string></array>
 <key>com.apple.security.temporary-exception.mach-lookup.global-name</key><array>`)
	// Cover late-spawned WeChatAppEx / GPU / NetworkService / WeApp child PIDs
	// (observed up to pid+75 under warm host reuse).
	for i := pid; i <= pid+128; i++ {
		fmt.Fprintf(&ent, "<string>%s%d</string>", ns, i)
	}
	ent.WriteString("</array>")
	if online {
		ent.WriteString("<key>com.apple.security.network.client</key><true/>")
	}
	ent.WriteString("</dict></plist>")
	path := filepath.Join(tmp, "entitlements.plist")
	if err := os.WriteFile(path, []byte(ent.String()), 0600); err != nil {
		return err
	}
	for _, args := range [][]string{{"-s", "-", "--force", "--timestamp=none", "--entitlements", path, bundle}, {"--verify", "--strict", bundle}} {
		if err := exec.CommandContext(ctx, "/usr/bin/codesign", args...).Run(); err != nil {
			return fmt.Errorf("预览宿主签名失败 · %w", err)
		}
	}
	return nil
}

// Restrict host diagnostics to known codes. Never echo arbitrary SDK output.
var stages = map[string]string{
	"framework": "加载 WeChatAppEx",
	"shim":      "初始化 IAppShimManager",
	"bundle":    "准备 AppShim 资源",
	"core":      "初始化 WMPF 内核",
	"context":   "等待 OnContextInitialized",
	"applet":    "查询 IAppletManagerV3",
	"widget":    "等待 OnWebViewCreated",
	"attach":    "挂载原生内容视图",
	"renderer":  "加载页面脚本",
	"frame":     "等待页面就绪和视口尺寸",
}
var failures = map[string]struct{ stage, reason string }{
	"rules":        {"加载页面", "无法启用 WebKit 本地资源限制"},
	"load":         {"加载页面", "本地页面加载失败"},
	"script":       {stages["renderer"], "页面脚本执行出错，请检查 App、Page 和所用的 wx API"},
	"crash":        {"渲染页面", "页面渲染进程退出"},
	"disconnected": {"运行时通信", "WMPF 内核连接中断"},
	"webview":      {"查询 IWebViewManager2", "无法获取 IWebViewManager2"},
	"detached":     {stages["attach"], "原生内容视图已脱离窗口"},
}

func (m *Manager) watch(ctx context.Context, out io.Reader, in io.WriteCloser, routes []string) error {
	// Only the watcher may publish state. Late output after a timeout or stop
	// cannot overwrite the next preview's status.
	lines := make(chan string)
	stopReader := make(chan struct{})
	defer close(stopReader)
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(out)
		scan.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scan.Scan() {
			select {
			case lines <- scan.Text():
			case <-stopReader:
				return
			}
		}
	}()
	budget := 25 * time.Second
	if m.Status().Engine == "wmpf" && m.EnginePreference() == "auto" && m.require(webkitHost) == nil {
		budget = 12 * time.Second
	}
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	ready := false
	for {
		select {
		case <-ctx.Done():
			in.Close()
			grace := time.NewTimer(2 * time.Second)
			defer grace.Stop()
			for {
				select {
				case line, ok := <-lines:
					if !ok || line == "PREVIEW closed" {
						return nil
					}
				case <-grace.C:
					return nil
				}
			}
		case <-deadline.C:
			return fmt.Errorf("预览启动超时 · %s", m.Status().Stage)
		case line, ok := <-lines:
			if !ok {
				return fmt.Errorf("预览宿主异常退出 · %s", m.Status().Stage)
			}
			var xweb, publicLib int32
			if n, _ := fmt.Sscanf(line, "PREVIEW versions %d %d", &xweb, &publicLib); n == 2 && !ready && xweb > 0 && publicLib > 0 {
				m.mu.Lock()
				m.report.XWeb, m.report.PublicLib = xweb, publicLib
				m.mu.Unlock()
				continue
			}
			if arch, ok := strings.CutPrefix(line, "PREVIEW arch "); ok && !ready && (arch == "arm64" || arch == "x86_64") {
				m.mu.Lock()
				m.state.HostArchitecture = arch
				m.mu.Unlock()
				continue
			}
			if code, ok := strings.CutPrefix(line, "PREVIEW stage "); ok && !ready {
				if stage, valid := stages[code]; valid {
					if code == "widget" {
						deadline.Reset(25 * time.Second)
					}
					m.mu.Lock()
					m.state.Stage = stage
					m.recordStage(code)
					m.emitStatusLocked()
					m.mu.Unlock()
				}
				continue
			}
			if code, ok := strings.CutPrefix(line, "PREVIEW login "); ok {
				m.mu.Lock()
				switch code {
				case "0":
					m.login = "logged_in"
				case "1":
					m.login = "manual"
				case "2":
					m.login = "auto_required"
				default:
					m.login = "unknown"
				}
				m.mu.Unlock()
				continue
			}
			if line == "PREVIEW applet 1" && !ready {
				m.mu.Lock()
				m.state.AppletManagerV3 = true
				m.mu.Unlock()
				continue
			}
			if code, ok := strings.CutPrefix(line, "PREVIEW failure "); ok {
				if failure, valid := failures[code]; valid {
					// A renderer can report failure before AppKit has mounted its view.
					m.mu.Lock()
					m.report.Failure = code
					m.recordStage(code)
					m.state.Stage = failure.stage
					m.mu.Unlock()
					return errors.New(failure.reason)
				}
				continue
			}
			if line == "PREVIEW closed" {
				if !ready {
					return errors.New("原生视图就绪前预览已关闭")
				}
				return nil
			}
			var seq, hidden int
			if ready && strings.HasPrefix(line, "PREVIEW observation ") {
				var payload string
				if n, _ := fmt.Sscanf(line, "PREVIEW observation %d %s", &seq, &payload); n == 2 {
					m.automationReply(seq, payload)
				}
				continue
			}
			if ready && strings.HasPrefix(line, "PREVIEW screenshot ") {
				var payload string
				if n, _ := fmt.Sscanf(line, "PREVIEW screenshot %d %s", &seq, &payload); n == 2 {
					m.screenshotReply(seq, payload)
				}
				continue
			}
			var code int32
			if n, _ := fmt.Sscanf(line, "PREVIEW sample %d %d", &seq, &code); n == 2 && ready && seq > 0 {
				m.mu.Lock()
				if m.control != nil && m.control.probeSeq == seq && m.state.SampleLaunchCode == "" {
					m.recordStage("sample_callback")
					m.state.SampleLaunchCode = fmt.Sprint(code)
					m.acknowledge(seq, nil)
				}
				m.mu.Unlock()
				continue
			}
			if n, _ := fmt.Sscanf(line, "PREVIEW visibility %d %d", &seq, &hidden); n == 2 && ready {
				m.mu.Lock()
				m.state.Hidden = hidden != 0
				m.acknowledge(seq, nil)
				m.mu.Unlock()
				continue
			}
			if n, _ := fmt.Sscanf(line, "PREVIEW rejected %d", &seq); n == 1 && ready {
				m.mu.Lock()
				m.acknowledge(seq, errors.New("原生窗口拒绝了请求"))
				m.mu.Unlock()
				continue
			}
			var id uint64
			var w, h, clicks, index, depth int
			n, _ := fmt.Sscanf(line, "PREVIEW ready %d %d %d %d %d %d %d", &id, &w, &h, &clicks, &index, &depth, &seq)
			if n < 6 || id == 0 || w <= 0 || h <= 0 || clicks < 0 ||
				index < 0 || index >= len(routes) || depth < 1 || depth > 10 {
				continue
			}
			if !ready {
				deadline.Stop()
				ready = true
			}
			m.mu.Lock()
			firstReady := m.report.State == "starting"
			if firstReady {
				m.report.State = "ready"
				m.recordStage("ready")
			}
			m.state = Status{
				Engine: m.state.Engine, Fallback: m.state.Fallback, HostArchitecture: m.state.HostArchitecture, BuiltIn: m.state.BuiltIn, SampleLaunchCode: m.state.SampleLaunchCode,
				HostPID: m.state.HostPID, SessionID: m.state.SessionID, AppID: m.state.AppID, Hidden: m.state.Hidden,
				Running: true, Ready: true, WidgetID: fmt.Sprint(id),
				Stage: "页面已就绪", AppletManagerV3: m.state.AppletManagerV3,
				Width: w, Height: h, Clicks: clicks, Route: routes[index], Depth: depth,
			}
			if firstReady {
				m.recordTrace(TraceEntry{Action: "launch", RouteAfter: m.state.Route, DepthAfter: m.state.Depth, OK: true})
			}
			if seq < 0 {
				m.acknowledge(-seq, errors.New("页面跳转失败，请检查页面栈或标签页类型。切换标签页请使用 switchTab 并清空参数"))
			} else if seq > 0 {
				m.acknowledge(seq, nil)
			}
			m.emitStatusLocked()
			m.mu.Unlock()
		}
	}
}

func (m *Manager) runtimePaths() (string, string) {
	app := filepath.Join(m.runtime, "WeChatAppEx.app")
	lib := filepath.Join(app, "Contents/Resources/WeChatAppEx Framework.framework/WeChatAppEx Framework")
	return app, lib
}
