package macpreview

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"wmpfworkbench/internal/app"
)

// ReleaseGrant is called once after the native host has confirmed both
// required SDK interfaces. It must return only user-safe errors.
type ReleaseGrant func(context.Context) (config []byte, ticket string, err error)

type prefetchedGrant struct {
	config []byte
	ticket string
	err    error
}

type releaseSession struct {
	id           string
	loginOnly    bool
	captureReady <-chan struct{}
	authorize    ReleaseGrant
	prefetched   <-chan prefetchedGrant
	stage        func(string)
	observe      func(context.Context, int)
}

// RunRelease owns an independent manager and never exposes the SDK process
// to preview control, evaluation, or MCP. It blocks until the host exits.
func (m *Manager) RunRelease(ctx context.Context, id string, authorize ReleaseGrant, stage func(string), observe func(context.Context, int)) error {
	if !app.AppID.MatchString(id) || authorize == nil || stage == nil {
		return errors.New("无效的启动参数")
	}
	r := &releaseSession{id: id, authorize: authorize, stage: stage, observe: observe}
	return m.startRelease(ctx, r)
}

// CheckLogin uses a separate host mode that never receives a target or launch config.
func (m *Manager) CheckLogin(ctx context.Context, ticket func(context.Context) (string, error), stage func(string), observe func(context.Context, int), captureReady <-chan struct{}) error {
	if ticket == nil || stage == nil {
		return errors.New("登录自检参数无效")
	}
	return m.startRelease(ctx, &releaseSession{loginOnly: true, captureReady: captureReady, stage: stage, observe: observe, authorize: func(ctx context.Context) ([]byte, string, error) {
		t, err := ticket(ctx)
		return nil, t, err
	}})
}

func (m *Manager) startRelease(ctx context.Context, r *releaseSession) error {
	// Tear down any idle warm host so single-shot login-check/release can acquire preview.lock cleanly.
	m.CloseWarmRelease()
	host := New(m.runtime, m.resources)
	host.preference = "wmpf"
	if _, err := host.renderer(); err != nil {
		return errors.New("正式启动需要 WMPF 组件，请确认已安装 Mac 微信且工作台包含 PreviewHost")
	}
	lock, err := acquireHostLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, _, err = host.selectHost(ctx); err != nil {
		return errors.New("请先退出微信和本地预览，并确认系统允许检查运行中的进程")
	}
	appDir, lib := host.runtimePaths()
	if err := verifyRuntimeBundles(ctx, appDir, lib, true); err != nil {
		return err
	}
	r.stage("正在初始化独立 WMPF 宿主")
	// Overlap channel ticket/config network round-trips with PreviewHost and
	// Chromium/XWeb bootstrap. Any early host error cancels the in-flight grant.
	authCtx, cancelAuth := context.WithCancel(ctx)
	defer cancelAuth()
	prefetched := make(chan prefetchedGrant, 1)
	go func() {
		cfg, ticket, err := r.authorize(authCtx)
		prefetched <- prefetchedGrant{config: cfg, ticket: ticket, err: err}
	}()
	r.prefetched = prefetched
	return host.runHost(ctx, compiledProject{}, appDir, lib, r)
}

func (r *releaseSession) watch(ctx context.Context, pid int, output io.Reader, input io.WriteCloser) error {
	ctx, cancel := context.WithCancel(ctx)
	// Closing the write end also interrupts an oversized frame if the child
	// stops consuming input. The parent retains ownership of teardown.
	stopClose := context.AfterFunc(ctx, func() { input.Close() })
	defer stopClose()
	var observerDone chan struct{}
	defer func() {
		cancel()
		if observerDone != nil {
			<-observerDone
		}
	}()
	lines := make(chan string)
	go func() {
		defer close(lines)
		s := bufio.NewScanner(output)
		for s.Scan() {
			if !strings.HasPrefix(s.Text(), "RELEASE ") {
				continue
			}
			select {
			case lines <- strings.TrimPrefix(s.Text(), "RELEASE "):
			case <-ctx.Done():
				return
			}
		}
	}()
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	sent, loggedIn, accepted, visible := false, false, false, false
	startObserver := func() {
		observerDone = make(chan struct{})
		go func() { defer close(observerDone); r.observe(ctx, pid) }()
	}
	sentResult := make(chan error, 1)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-timer.C:
			if r.loginOnly && observerDone != nil {
				return nil
			}
			if accepted {
				return errors.New("SDK 已接受启动，但未检测到小程序窗口")
			}
			return errors.New("等待 WMPF 回调超时")
		case line, ok := <-lines:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err
				}
				return errors.New("WMPF 宿主意外退出")
			}
			switch line {
			case "waiting":
				if sent {
					return errors.New("重复的 SDK 登录请求")
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if r.loginOnly {
					r.stage("正在申请电脑管家登录授权")
				} else {
					r.stage("正在申请正式版启动授权")
				}
				var (
					config []byte
					ticket string
					err    error
				)
				if r.prefetched != nil {
					select {
					case res := <-r.prefetched:
						config, ticket, err = res.config, res.ticket, res.err
					case <-ctx.Done():
						return ctx.Err()
					}
				} else {
					config, ticket, err = r.authorize(ctx)
				}
				if err != nil {
					return err
				}
				if len(ticket) == 0 || len(ticket) > 1<<20 || (len(config) == 0) != r.loginOnly || len(config) > 16<<20 || strings.ContainsRune(ticket, 0) {
					return errors.New("无效的启动参数")
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				sent = true
				r.stage("正在验证扫码授权")
				timer.Reset(60 * time.Second)
				frames := [][]byte{[]byte(r.id), []byte(ticket), config}
				if r.loginOnly {
					frames = frames[1:2]
				}
				go func(frames [][]byte) {
					for _, v := range frames {
						if err := binary.Write(input, binary.BigEndian, uint32(len(v))); err != nil {
							sentResult <- err
							return
						}
						if _, err := input.Write(v); err != nil {
							sentResult <- err
							return
						}
					}
					sentResult <- nil
				}(frames)
				select {
				case err := <-sentResult:
					if err != nil {
						return errors.New("启动管道已断开")
					}
				case <-timer.C:
					return errors.New("启动管道写入超时")
				case <-ctx.Done():
					return ctx.Err()
				}
			case "visible":
				if !loggedIn || r.loginOnly {
					return errors.New("登录前收到异常窗口通知")
				}
				visible = true
			case "closed":
				if !accepted || !visible {
					return errors.New("小程序在窗口确认前已关闭")
				}
				return nil
			case "unavailable":
				return errors.New("当前运行时缺少 WMPF 登录或启动接口")
			case "mismatch", "disconnected":
				return errors.New("小程序回调不匹配或运行时断开")
			default:
				name, raw, ok := strings.Cut(line, " ")
				code, err := strconv.ParseInt(raw, 10, 32)
				if !ok || err != nil || !sent {
					continue
				}
				switch name {
				case "login":
					if code != 0 {
						return releaseError("登录", code)
					}
					if loggedIn {
						return errors.New("重复的登录回调")
					}
					loggedIn = true
					if r.loginOnly {
						r.stage("正在核对 WMPF 登录状态")
						timer.Reset(15 * time.Second)
						continue
					}
					// Start only once the login exchange has completed.
					if r.observe != nil {
						startObserver()
					}
					timer.Reset(90 * time.Second)
					r.stage("WMPF 登录成功，正在启动正式版")
				case "verified":
					if !r.loginOnly || !loggedIn || observerDone != nil || code != 0 {
						return errors.New("WMPF 未确认已登录状态")
					}
					if r.observe == nil {
						return nil
					}
					startObserver()
					if r.captureReady != nil {
						timer.Stop()
						r.stage("WMPF 已确认登录，正在等待逐包记录权限")
						select {
						case <-r.captureReady:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					r.stage("WMPF 已确认登录，正在采样宿主连接（5 秒）")
					timer.Reset(5 * time.Second)
				case "launch":
					if r.loginOnly {
						return errors.New("登录自检收到意外启动回调")
					}
					if !loggedIn {
						return errors.New("未收到登录成功回调")
					}
					if code != 0 {
						return releaseError("启动", code)
					}
					accepted = true
					timer.Reset(30 * time.Second)
					r.stage("SDK 已接受，等待窗口显示")
				}
			}
			if accepted && visible {
				timer.Stop()
				r.stage("正式版窗口已显示")
			}
		}
	}
}

// Match the documented AuthManagerErrCode and LaunchAppletResult enums.
// Do not propagate raw error_desc or account data to the desktop.
func releaseError(step string, code int64) error {
	var hint string
	if step == "登录" {
		switch code {
		case 13, 22:
			hint = "登录会话已过期，请重新扫码"
		case 33, 34, 35, 36, 37, 38, 39, 41:
			hint = "网络不可用、连接超时或域名解析失败"
		case 0x40000003:
			hint = "运行时不支持当前第三方 SDK 模式"
		}
	} else {
		switch code {
		case 101:
			hint = "WMPF 未登录"
		case 102, 103:
			hint = "启动授权或参数格式无效"
		case 105:
			hint = "无法读取小程序信息"
		case 106:
			hint = "启动授权校验未通过"
		case 200:
			hint = "运行时连接意外中断"
		case 300:
			hint = "该小程序服务类型不支持在第三方宿主打开"
		case 301:
			hint = "该小程序禁止在当前第三方宿主直接打开（kForbiddenWithOpenUrl），需在微信内打开或换用支持 PC 宿主直启的小程序"
		case 302:
			hint = "微信服务端拒绝打开该小程序"
		case 303:
			hint = "目标小程序不存在"
		case 304:
			hint = "当前账号或渠道没有启动权限"
		}
	}
	if hint != "" {
		hint = " · " + hint
	}
	return fmt.Errorf("WMPF %s失败（%d）%s", step, code, hint)
}
