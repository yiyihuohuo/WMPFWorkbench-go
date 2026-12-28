package macpreview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const webkitHost = "WebKitHost.app/Contents/MacOS/WebKitHost"

func (m *Manager) require(names ...string) error {
	for _, name := range names {
		if !filepath.IsAbs(name) {
			name = filepath.Join(m.resources, name)
		}
		if fi, err := os.Stat(name); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("找不到运行组件 · %s", name)
		}
	}
	return nil
}

func (m *Manager) EnginePreference() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.preference == "" {
		return "auto"
	}
	return m.preference
}

func (m *Manager) SetEngine(engine string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Running {
		return errors.New("切换引擎前请先停止预览")
	}
	if engine != "auto" && engine != "wmpf" && engine != "webkit" {
		return errors.New("未知预览引擎")
	}
	m.preference = engine
	return nil
}

func (m *Manager) CheckRuntime() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkRuntime()
}

func (m *Manager) checkRuntime() error {
	if err := m.require("TemplateCompiler", "encoding.js", "acorn.js", "template-compiler.js", "compile.js", "engine.js", "adapter.js", "page-runtime.js"); err != nil {
		return err
	}
	_, err := m.renderer()
	return err
}

// Called under m.mu or during an active session, when SetEngine is disabled.
func (m *Manager) renderer() (string, error) {
	_, lib := m.runtimePaths()
	switch m.preference {
	case "webkit":
		return "webkit", m.require(webkitHost)
	case "wmpf":
		return "wmpf", m.require("PreviewHost", "PreviewHost.plist", lib)
	case "auto", "":
		if err := m.require("PreviewHost", "PreviewHost.plist", lib); err != nil {
			if m.require(webkitHost) != nil {
				return "", err
			}
			return "webkit", nil
		}
		return "wmpf", nil
	default:
		return "", errors.New("WMPF_PREVIEW_ENGINE 仅支持 auto、wmpf 或 webkit")
	}
}

func wechatBusy(processes string) bool {
	for _, name := range []string{"/WeChat.app/", "WeChatAppEx", "/PreviewHost.app/", "/SDKCheck.app/"} {
		if strings.Contains(processes, name) {
			return true
		}
	}
	return false
}

func (m *Manager) selectHost(ctx context.Context) (string, string, error) {
	engine, err := m.renderer()
	if err != nil || m.preference == "webkit" {
		return engine, "", err
	}
	if engine == "webkit" {
		return engine, "missing", nil
	}
	procs, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "comm=").Output()
	if err == nil && !wechatBusy(string(procs)) {
		return engine, "", nil
	}
	if m.preference != "wmpf" && m.require(webkitHost) == nil {
		if err != nil {
			return "webkit", "process_check", nil
		}
		return "webkit", "busy", nil
	}
	if err != nil {
		return "", "", err
	}
	return "", "", errors.New("微信或其他预览正在运行，请选择 WebKit 或退出后再试")
}

// The pre-signed helper reads the compiled document once on fd 3. Its stdin
// remains dedicated to the same bounded commands used by the WMPF host.
func (m *Manager) runWebKit(ctx context.Context, project compiledProject) error {
	cmd := exec.Command(filepath.Join(m.resources, webkitHost))
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	cmd.ExtraFiles = []*os.File{reader}
	input, err := cmd.StdinPipe()
	if err != nil {
		writer.Close()
		return err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		writer.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		writer.Close()
		return fmt.Errorf("WebKit 预览启动失败 · %w", err)
	}
	reader.Close()
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	go func() {
		defer writer.Close()
		_, _ = writer.Write(project.html)
	}()
	m.mu.Lock()
	m.state.HostPID = cmd.Process.Pid
	m.control = &control{input: input, routes: project.routes, tabs: project.tabs}
	m.mu.Unlock()
	return m.watch(ctx, output, input, project.routes)
}
