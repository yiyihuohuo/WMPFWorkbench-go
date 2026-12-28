package macpreview

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"wmpfworkbench/internal/app"
)

const (
	warmOpLaunch   byte = 1
	warmOpClose    byte = 2
	warmOpShutdown byte = 3
	warmIdleTTL         = 15 * time.Minute
)

type WarmHostStatus struct {
	Active        bool   `json:"active"`
	InUse         bool   `json:"in_use"`
	HostPID       int    `json:"host_pid"`
	IdleRemainSec int    `json:"idle_remain_sec"`
	CacheBytes    int64  `json:"cache_bytes"`
	CacheHuman    string `json:"cache_human"`
}

type warmReleaseHost struct {
	mu         sync.Mutex
	accountKey string
	pid        int
	tmpDir     string
	lock       *os.File
	input      io.WriteCloser
	lines      <-chan string
	waitCh     <-chan error
	idleTimer  *time.Timer
	idleSince  time.Time
	inUse      bool
	closed     bool
}

func (w *warmReleaseHost) isAlive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	select {
	case <-w.waitCh:
		return false
	default:
		return true
	}
}

func (w *warmReleaseHost) close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	input := w.input
	pid := w.pid
	waitCh := w.waitCh
	tmpDir := w.tmpDir
	lock := w.lock
	w.mu.Unlock()

	if input != nil {
		_, _ = input.Write([]byte{warmOpShutdown})
	}
	stopHostProcess(input, pid, waitCh)
	if home, e := os.UserHomeDir(); e == nil {
		root := filepath.Join(home, "Library/Containers/local.workbench.PreviewHost/Data/tmp")
		_ = os.RemoveAll(filepath.Join(root, fmt.Sprintf("preview-%d", pid)))
	}
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	if lock != nil {
		_ = lock.Close()
	}
}

func writeWarmFrame(w io.Writer, data []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(data))); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func writeWarmLaunch(w io.Writer, id string, config []byte) error {
	if _, err := w.Write([]byte{warmOpLaunch}); err != nil {
		return err
	}
	if err := writeWarmFrame(w, []byte(id)); err != nil {
		return err
	}
	return writeWarmFrame(w, config)
}

// CloseWarmRelease cleanly tears down any idle or active warm WMPF host,
// freeing the shared preview lock (e.g. before local preview, login-check,
// account switch, or application shutdown).
func (m *Manager) CloseWarmRelease() {
	m.warmMu.Lock()
	w := m.warm
	m.warm = nil
	m.warmMu.Unlock()
	if w != nil {
		w.close()
	}
}

func releaseCacheDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library/Containers/local.workbench.PreviewHost/Data/tmp/release-profile")
}

func dirSizeBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, e := d.Info(); e == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func formatByteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// All managers in this process use the same sandbox profile. Serialize its
// size scans with deletion, never with the host lifecycle or session locks.
// Only the displayed disk usage is cached; host state is always read live.
var releaseUsage struct {
	mu      sync.Mutex
	dir     string
	expires time.Time
	bytes   int64
	human   string
}

func releaseCacheSize(dir string) (int64, string) {
	if dir == "" {
		return 0, "0 B"
	}
	releaseUsage.mu.Lock()
	defer releaseUsage.mu.Unlock()
	if releaseUsage.dir != dir || !time.Now().Before(releaseUsage.expires) {
		releaseUsage.dir = dir
		releaseUsage.bytes = dirSizeBytes(dir)
		releaseUsage.human = formatByteSize(releaseUsage.bytes)
		releaseUsage.expires = time.Now().Add(2 * time.Second)
	}
	return releaseUsage.bytes, releaseUsage.human
}

func (m *Manager) WarmStatus() WarmHostStatus {
	var st WarmHostStatus
	st.CacheBytes, st.CacheHuman = releaseCacheSize(releaseCacheDir())
	m.warmMu.Lock()
	w := m.warm
	m.warmMu.Unlock()
	if w == nil || !w.isAlive() {
		return st
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return st
	}
	st.Active = true
	st.InUse = w.inUse
	st.HostPID = w.pid
	if !w.inUse && !w.idleSince.IsZero() {
		rem := warmIdleTTL - time.Since(w.idleSince)
		if rem > 0 {
			st.IdleRemainSec = int(rem.Seconds())
		}
	}
	return st
}

func (m *Manager) ClearReleaseCache() (int64, error) {
	m.CloseWarmRelease()
	dir := releaseCacheDir()
	if dir == "" {
		return 0, errors.New("无法定位正式版缓存目录")
	}
	releaseUsage.mu.Lock()
	defer releaseUsage.mu.Unlock()
	// Even a failed removal can change the directory. Invalidate the snapshot
	// and measure the actual bytes just before removal.
	releaseUsage.dir = ""
	before := dirSizeBytes(dir)
	if err := os.RemoveAll(dir); err != nil {
		return 0, fmt.Errorf("清理正式版缓存失败 · %w", err)
	}
	return before, nil
}

// RunWarmRelease reuses an authenticated WMPF PreviewHost across consecutive
// formal mini-program launches for the same account (cutting repeat launch time
// from ~10.6s to ~1.5-2.0s), transparently falling back to cold start if the
// warm host disconnects or expires.
func (m *Manager) RunWarmRelease(ctx context.Context, accountKey, id string, authorize ReleaseGrant, stage func(string), observe func(context.Context, int)) error {
	if !app.AppID.MatchString(id) || authorize == nil || stage == nil {
		return errors.New("无效的启动参数")
	}
	if os.Getenv("WMPF_MAC_WARM_HOST") == "0" || strings.TrimSpace(accountKey) == "" {
		m.CloseWarmRelease()
		return m.RunRelease(ctx, id, authorize, stage, observe)
	}

	// Fast path: reuse an existing healthy warm host for the same account.
	m.warmMu.Lock()
	w := m.warm
	if w != nil && (w.accountKey != accountKey || !w.isAlive()) {
		m.warm = nil
		m.warmMu.Unlock()
		w.close()
		w = nil
	} else if w != nil {
		w.mu.Lock()
		if w.inUse || w.closed {
			w.mu.Unlock()
			m.warmMu.Unlock()
			return errors.New("已有正式版宿主会话正在运行")
		}
		if w.idleTimer != nil {
			w.idleTimer.Stop()
			w.idleTimer = nil
		}
		w.inUse = true
		w.mu.Unlock()
		m.warmMu.Unlock()
	} else {
		m.warmMu.Unlock()
	}

	if w != nil {
		stage("复用已登录 WMPF 宿主，正在申请启动参数")
		config, _, err := authorize(ctx)
		if err != nil {
			m.releaseWarmHost(w, false)
			return err
		}
		if len(config) == 0 || len(config) > 16<<20 {
			m.releaseWarmHost(w, false)
			return errors.New("无效的启动参数")
		}
		err, retryCold := w.runApplet(ctx, id, config, stage, observe)
		if !retryCold {
			m.releaseWarmHost(w, err == nil || ctx.Err() != nil)
			return err
		}
		// Warm host disconnected or session expired; discard and cold-boot cleanly.
		m.discardWarmHost(w)
	}

	// Cold start a new warm host (with parallel grant prefetch).
	w, config, err := m.startWarmHost(ctx, accountKey, authorize, stage)
	if err != nil {
		return err
	}
	m.warmMu.Lock()
	old := m.warm
	m.warm = w
	m.warmMu.Unlock()
	if old != nil && old != w {
		old.close()
	}
	err, retryCold := w.runApplet(ctx, id, config, stage, observe)
	if retryCold {
		m.discardWarmHost(w)
		return err
	}
	m.releaseWarmHost(w, err == nil || ctx.Err() != nil)
	return err
}

func (m *Manager) discardWarmHost(w *warmReleaseHost) {
	m.warmMu.Lock()
	if m.warm == w {
		m.warm = nil
	}
	m.warmMu.Unlock()
	w.close()
}

func (m *Manager) releaseWarmHost(w *warmReleaseHost, keepWarm bool) {
	if !keepWarm || !w.isAlive() {
		m.discardWarmHost(w)
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.inUse = false
	w.idleSince = time.Now()
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	w.idleTimer = time.AfterFunc(warmIdleTTL, func() {
		m.warmMu.Lock()
		if m.warm == w {
			w.mu.Lock()
			busy := w.inUse
			w.mu.Unlock()
			if !busy {
				m.warm = nil
				m.warmMu.Unlock()
				w.close()
				return
			}
		}
		m.warmMu.Unlock()
	})
	w.mu.Unlock()
}

func (m *Manager) startWarmHost(ctx context.Context, accountKey string, authorize ReleaseGrant, stage func(string)) (*warmReleaseHost, []byte, error) {
	host := New(m.runtime, m.resources)
	host.preference = "wmpf"
	if _, err := host.renderer(); err != nil {
		return nil, nil, errors.New("正式启动需要 WMPF 组件，请确认已安装 Mac 微信且工作台包含 PreviewHost")
	}
	lock, err := acquireHostLock()
	if err != nil {
		return nil, nil, err
	}
	cleanupLock := true
	defer func() {
		if cleanupLock {
			_ = lock.Close()
		}
	}()
	if _, _, err = host.selectHost(ctx); err != nil {
		return nil, nil, errors.New("请先退出微信和本地预览，并确认系统允许检查运行中的进程")
	}
	appDir, lib := host.runtimePaths()
	if err := verifyRuntimeBundles(ctx, appDir, lib, true); err != nil {
		return nil, nil, err
	}

	stage("正在初始化可复用 WMPF 宿主")
	// Parallelize channel ticket/config fetch with PreviewHost bootstrap.
	authCtx, cancelAuth := context.WithCancel(ctx)
	defer cancelAuth()
	prefetched := make(chan prefetchedGrant, 1)
	go func() {
		cfg, ticket, err := authorize(authCtx)
		prefetched <- prefetchedGrant{config: cfg, ticket: ticket, err: err}
	}()

	tmp, err := os.MkdirTemp("", "wmpf-preview-")
	if err != nil {
		return nil, nil, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmp)
		}
	}()
	bundle := filepath.Join(tmp, "PreviewHost.app")
	contents := filepath.Join(bundle, "Contents")
	bin := filepath.Join(contents, "MacOS")
	res := filepath.Join(contents, "Resources")
	for _, p := range []string{bin, res} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return nil, nil, err
		}
	}
	if err := exec.CommandContext(ctx, "/bin/cp", "-cR", appDir, bin).Run(); err != nil {
		return nil, nil, fmt.Errorf("无法克隆运行资源，请检查 APFS 卷 · %w", err)
	}
	exe := filepath.Join(bin, "PreviewHost")
	for name, path := range map[string]string{"PreviewHost": exe, "PreviewHost.plist": filepath.Join(contents, "Info.plist")} {
		data, err := os.ReadFile(filepath.Join(m.resources, name))
		if err != nil {
			return nil, nil, err
		}
		if err = os.WriteFile(path, data, 0o700); err != nil {
			return nil, nil, err
		}
	}
	cmd := exec.Command("/bin/sh", "-c", `read -r ok && [ "$ok" = start ] && exec "$@"`, "gate", exe, lib, m.runtime, "release-warm")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, nil, err
	}
	pid := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	lines := make(chan string, 32)
	go func() {
		defer close(lines)
		s := bufio.NewScanner(output)
		for s.Scan() {
			if line, ok := strings.CutPrefix(s.Text(), "RELEASE "); ok {
				lines <- line
			}
		}
	}()

	w := &warmReleaseHost{
		accountKey: accountKey,
		pid:        pid,
		tmpDir:     tmp,
		lock:       lock,
		input:      input,
		lines:      lines,
		waitCh:     waitCh,
		inUse:      true,
	}
	cleanupLock = false
	cleanupTmp = false
	okHost := false
	defer func() {
		if !okHost {
			w.close()
		}
	}()

	if err = sign(ctx, bundle, tmp, pid, true); err != nil {
		return nil, nil, err
	}
	if _, err = io.WriteString(input, "start\n"); err != nil {
		return nil, nil, err
	}

	// Wait for "waiting", send ticket, wait for "login 0".
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	sentLogin := false
	var config []byte
	for {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-timer.C:
			return nil, nil, errors.New("等待 WMPF 宿主登录超时")
		case line, ok := <-lines:
			if !ok {
				if err := ctx.Err(); err != nil {
					return nil, nil, err
				}
				return nil, nil, errors.New("WMPF 宿主意外退出")
			}
			switch line {
			case "waiting":
				if sentLogin {
					return nil, nil, errors.New("重复的 SDK 登录请求")
				}
				stage("正在申请正式版启动授权")
				var ticket string
				select {
				case res := <-prefetched:
					config, ticket, err = res.config, res.ticket, res.err
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
				if err != nil {
					return nil, nil, err
				}
				if len(ticket) == 0 || len(ticket) > 1<<20 || len(config) == 0 || len(config) > 16<<20 || strings.ContainsRune(ticket, 0) {
					return nil, nil, errors.New("无效的启动参数")
				}
				sentLogin = true
				stage("正在验证扫码授权")
				timer.Reset(60 * time.Second)
				if err := writeWarmFrame(input, []byte(ticket)); err != nil {
					return nil, nil, errors.New("启动管道已断开")
				}
			case "unavailable":
				return nil, nil, errors.New("当前运行时缺少 WMPF 登录或启动接口")
			case "mismatch", "disconnected":
				return nil, nil, errors.New("小程序回调不匹配或运行时断开")
			default:
				name, raw, ok := strings.Cut(line, " ")
				code, perr := strconv.ParseInt(raw, 10, 32)
				if !ok || perr != nil || !sentLogin {
					continue
				}
				if name == "login" {
					if code != 0 {
						return nil, nil, releaseError("登录", code)
					}
					okHost = true
					return w, config, nil
				}
			}
		}
	}
}

// runApplet sends CMD_LAUNCH to an authenticated warm host and monitors the
// mini-program until it closes or ctx is canceled. Returns retryCold=true if
// the warm host died or its login session expired and a cold restart should try.
func (w *warmReleaseHost) runApplet(ctx context.Context, id string, config []byte, stage func(string), observe func(context.Context, int)) (error, bool) {
	obsCtx, obsCancel := context.WithCancel(ctx)
	var observerDone chan struct{}
	defer func() {
		obsCancel()
		if observerDone != nil {
			<-observerDone
		}
	}()

	if observe != nil {
		observerDone = make(chan struct{})
		go func() { defer close(observerDone); observe(obsCtx, w.pid) }()
	}

	stage("WMPF 已就绪，正在启动正式版")
	if err := writeWarmLaunch(w.input, id, config); err != nil {
		return errors.New("热宿主通信已断开"), true
	}

	timer := time.NewTimer(90 * time.Second)
	defer timer.Stop()
	accepted, visible := false, false
	for {
		select {
		case <-ctx.Done():
			// Ask warm host to close just the applet while keeping WMPF alive.
			_, _ = w.input.Write([]byte{warmOpClose})
			drain := time.NewTimer(2 * time.Second)
			defer drain.Stop()
			for {
				select {
				case line, ok := <-w.lines:
					if !ok || line == "closed" || line == "disconnected" {
						return ctx.Err(), false
					}
				case <-drain.C:
					return ctx.Err(), false
				}
			}
		case <-timer.C:
			if accepted {
				return errors.New("SDK 已接受启动，但未检测到小程序窗口"), false
			}
			return errors.New("等待 WMPF 回调超时"), false
		case line, ok := <-w.lines:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err, false
				}
				return errors.New("WMPF 宿主意外退出"), !accepted && !visible
			}
			switch line {
			case "visible":
				visible = true
			case "closed":
				if !accepted || !visible {
					return errors.New("小程序在窗口确认前已关闭"), false
				}
				return nil, false
			case "mismatch", "disconnected":
				return errors.New("小程序回调不匹配或运行时断开"), !accepted && !visible
			default:
				name, raw, ok := strings.Cut(line, " ")
				code, err := strconv.ParseInt(raw, 10, 32)
				if !ok || err != nil {
					continue
				}
				if name == "launch" {
					if code != 0 {
						// 101=not logged in, 200=disconnected -> retry with cold host.
						return releaseError("启动", code), code == 101 || code == 200
					}
					accepted = true
					timer.Reset(30 * time.Second)
					stage("SDK 已接受，等待窗口显示")
				}
			}
			if accepted && visible {
				timer.Stop()
				stage("正式版窗口已显示")
			}
		}
	}
}
