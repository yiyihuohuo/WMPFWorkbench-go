package main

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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"wmpfworkbench/internal/dumpclient"
)

// Account login is opt-in and independent of the transient WMPF preview.
// Keep the admin key, raw account identifiers and QR session inside Go.
type macAccounts struct {
	mu        sync.Mutex
	exe, home string
	adminKey  string
	client    *dumpclient.Client
	stop      context.CancelFunc
	done      chan struct{}
	session   string
	expires   time.Time
	retries   int
}

type AccountPanel struct {
	Running  bool
	Nickname string
	Provider string
	Online   bool
	Note     string `json:"Note,omitempty"`
	Channels []dumpclient.ChannelOption
}

func (a *macAccounts) closeLocked() {
	if a.stop != nil {
		a.stop()
		<-a.done
	}
	a.client, a.stop, a.done, a.session, a.adminKey = nil, nil, nil, "", ""
}

func (d *MacDesktop) StopAccountService() {
	a := &d.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	d.StopOnline()
	if d.preview != nil {
		d.preview.CloseWarmRelease()
	}
	a.closeLocked()
}

func (d *MacDesktop) HasAccountService() bool {
	f, err := os.Stat(d.accounts.exe)
	return err == nil && f.Mode().IsRegular() && f.Mode().Perm()&0111 != 0
}

// HasSavedAccount reports whether a local account store already exists on disk
// so the desktop UI can automatically restore the online session on startup.
func (d *MacDesktop) HasSavedAccount() bool {
	if d.accounts.home == "" {
		return false
	}
	for _, rel := range []string{"accounts/account.json", "workspace/accounts/account.json"} {
		if fi, err := os.Stat(filepath.Join(d.accounts.home, rel)); err == nil && fi.Mode().IsRegular() && fi.Size() > 2 {
			return true
		}
	}
	return false
}

// Ask the OS to allocate the loopback port. Never attach to an existing
// service, print the child output or place the admin key in command arguments.
func (a *macAccounts) start(ctx context.Context) error {
	if a.client != nil {
		select {
		case <-a.done:
			a.closeLocked()
		default:
			return nil
		}
	}
	if !filepath.IsAbs(a.exe) {
		return errors.New("缺少 macOS 账号组件")
	}
	workspace := filepath.Join(a.home, "workspace")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return errors.New("无法建立账号工作目录")
	}
	key := rand.Text()
	life, stop := context.WithCancel(context.Background())
	cmd := exec.CommandContext(life, a.exe, "serve", "--bind", "127.0.0.1:0", "--workspace", workspace)
	cmd.Dir = workspace
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + a.home, "WXAPKG_REMOTE_HOME=" + filepath.Join(a.home, "accounts"), "WXAPKG_ADMIN_KEY=" + key}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return err
	}
	if err := cmd.Start(); err != nil {
		stop()
		return errors.New("无法运行 macOS 账号组件，请检查架构与签名")
	}
	done := make(chan struct{})
	a.stop, a.done = stop, done
	port := make(chan int, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			_, value, ok := strings.Cut(scanner.Text(), " listening on http://127.0.0.1:")
			if n, err := strconv.Atoi(value); ok && err == nil && n > 0 && n <= 65535 {
				port <- n
				break
			}
		}
		_, _ = io.Copy(io.Discard, stdout)
		cmd.Wait()
		close(done)
	}()
	defer func() {
		if a.client == nil {
			a.closeLocked()
		}
	}()
	select {
	case n := <-port:
		base := fmt.Sprintf("http://127.0.0.1:%d", n)
		options := dumpclient.Options{BaseURL: base, ExePath: a.exe, AdminKey: key}
		client := dumpclient.New(options)
		health, err := client.Health(ctx)
		if err != nil || health.PID != cmd.Process.Pid {
			return errors.New("未能确认本机账号进程")
		}
		options.AdminKey = ""
		if _, err := dumpclient.New(options).Health(ctx); err == nil {
			return errors.New("账号组件未启用访问令牌")
		}
		caps, err := client.Capabilities(ctx)
		if err != nil || caps.AccountOwner != "wx-dump" || caps.APIVersion != "v1" || !caps.Capabilities.Login || !caps.Capabilities.Accounts {
			return errors.New("账号组件版本不兼容")
		}
		a.client = client
		a.adminKey = key
		return nil
	case <-ctx.Done():
		return errors.New("账号组件启动超时")
	case <-done:
		return errors.New("账号组件提前退出")
	}
}

func (a *macAccounts) transferTarget(ctx context.Context) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != nil && a.done != nil {
		select {
		case <-a.done:
			a.closeLocked()
		default:
			return a.client.BaseURL(), a.adminKey, nil
		}
	}
	if a.client == nil {
		if !filepath.IsAbs(a.exe) {
			return "", "", nil
		}
		startCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		if err := a.start(startCtx); err != nil {
			return "", "", err
		}
	}
	return a.client.BaseURL(), a.adminKey, nil
}

func (d *MacDesktop) StartAccountService() (AccountPanel, error) {
	a := &d.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx, cancel := context.WithTimeout(d.backend.ctx, 12*time.Second)
	defer cancel()
	if err := a.start(ctx); err != nil {
		return AccountPanel{}, err
	}
	var (
		channels []dumpclient.ChannelOption
		status   dumpclient.Status
		chErr    error
		stErr    error
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		channels, chErr = a.client.Channels(ctx)
	}()
	go func() {
		defer wg.Done()
		status, stErr = a.client.Status(ctx)
	}()
	wg.Wait()
	if chErr != nil {
		a.closeLocked()
		return AccountPanel{}, errors.New("无法读取登录渠道")
	}
	if stErr != nil {
		a.closeLocked()
		return AccountPanel{}, errors.New("无法读取账号状态")
	}
	panel := AccountPanel{Running: true, Channels: channels}
	if row := status.Account; row != nil {
		panel.Nickname, panel.Online, panel.Provider = row.NickName, row.Online, row.Provider
	}
	return panel, nil
}

// CheckAccount invokes the sidecar keepalive flow (credential renewal and
// session verification) and returns the refreshed account panel with a safe
// user-facing status note.
func (d *MacDesktop) CheckAccount() (AccountPanel, error) {
	if d.OnlineStatus().Busy {
		return AccountPanel{}, errors.New("请先停止正在运行的线上任务")
	}
	a := &d.accounts
	a.mu.Lock()
	ctx, cancel := context.WithTimeout(d.backend.ctx, 30*time.Second)
	defer cancel()
	if err := a.start(ctx); err != nil {
		a.mu.Unlock()
		return AccountPanel{}, err
	}
	client := a.client
	a.mu.Unlock()

	note := "已完成账号保活检查"
	if _, err := client.KeepAlive(ctx); err != nil {
		note = macKeepAliveFailure(err)
	}
	var (
		channels []dumpclient.ChannelOption
		status   dumpclient.Status
		chErr    error
		stErr    error
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		channels, chErr = client.Channels(ctx)
	}()
	go func() {
		defer wg.Done()
		status, stErr = client.Status(ctx)
	}()
	wg.Wait()
	if chErr != nil {
		return AccountPanel{}, errors.New("无法读取登录渠道")
	}
	if stErr != nil {
		return AccountPanel{}, errors.New("无法读取账号状态")
	}
	panel := AccountPanel{Running: true, Channels: channels, Note: note}
	if row := status.Account; row != nil {
		panel.Nickname, panel.Online, panel.Provider = row.NickName, row.Online, row.Provider
		if !panel.Online && d.preview != nil {
			d.preview.CloseWarmRelease()
		}
	} else {
		panel.Note = "未选择账号，请先扫码登录"
	}
	d.backend.logf("账号保活检查 · %s", panel.Note)
	return panel, nil
}

func macKeepAliveFailure(err error) string {
	var api *dumpclient.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case "session_expired":
			return "登录已失效，请重新扫码"
		case "invalid_argument":
			return "当前没有可保活的已登录账号"
		case "network":
			return "保活网络中断，请稍后重试"
		case "upstream_rejected":
			return "上游拒绝续期，请重新扫码登录"
		}
	}
	return "保活检查失败，如取票异常请重新扫码"
}

func (d *MacDesktop) CreateAccountQR(product string) (string, error) {
	a := &d.accounts
	a.mu.Lock()
	if d.OnlineStatus().Busy {
		a.mu.Unlock()
		return "", errors.New("请先停止线上任务")
	}
	if d.preview != nil {
		d.preview.CloseWarmRelease()
	}
	client := a.client
	a.session = ""
	a.mu.Unlock()
	if client == nil {
		return "", errors.New("请先启动账号服务")
	}
	q, err := client.LoginQR(d.backend.ctx, product)
	if err != nil {
		return "", errors.New("无法获取授权二维码，请检查网络和所选渠道")
	}
	if q.SessionID == "" || len(q.QRImage) > 2<<20 || !(strings.HasPrefix(q.QRImage, "data:image/png;base64,") || strings.HasPrefix(q.QRImage, "data:image/jpeg;base64,")) {
		return "", errors.New("账号服务未提供可显示的二维码")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != client {
		return "", errors.New("账号服务已关闭")
	}
	a.session = q.SessionID
	a.retries = 0
	a.expires = time.Time{}
	if q.ExpiresIn > 0 && q.ExpiresIn <= 86400 {
		a.expires = time.Now().Add(time.Duration(q.ExpiresIn) * time.Second)
	}
	return q.QRImage, nil
}

func (d *MacDesktop) PollAccountQR() (string, error) {
	a := &d.accounts
	a.mu.Lock()
	client, session, expires := a.client, a.session, a.expires
	if session != "" && !expires.IsZero() && !time.Now().Before(expires) {
		a.session = ""
		a.mu.Unlock()
		return "expired", nil
	}
	a.mu.Unlock()
	if client == nil || session == "" {
		return "", errors.New("请重新生成二维码")
	}
	ctx := d.backend.ctx
	if !expires.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, expires)
		defer cancel()
	}
	r, err := client.CheckQR(ctx, session)
	a.mu.Lock()
	defer a.mu.Unlock()
	if client != a.client || session != a.session {
		return "", errors.New("扫码会话已结束")
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && r.Status != "confirmed" {
		a.session = ""
		return "expired", nil
	}
	if err != nil {
		msg, retry := macLoginFailure(err)
		if retry && a.retries < 2 && ctx.Err() == nil {
			a.retries++
			return "retrying", nil
		}
		a.session = ""
		return "", errors.New(msg)
	}
	a.retries = 0
	switch r.Status {
	case "waiting", "scanned":
	case "confirmed", "cancelled", "expired":
		a.session = ""
	default:
		a.session = ""
		return "", errors.New("未知扫码状态")
	}
	return r.Status, nil
}

var oauthStatus = regexp.MustCompile(`oauth callback ([45][0-9]{2})(?: [(](-?[0-9]{1,7})[)])?(?:[: ]|$)`)

// Never forward OAuth responses, request URLs or account identifiers to Wails.
// Retry only failed network polls, never a rejected one-time authorization.
func macLoginFailure(err error) (string, bool) {
	var api *dumpclient.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case "network":
			return "扫码查询网络中断，请检查网络后重新扫码", true
		case "invalid_argument", "session_expired":
			return "扫码会话已失效，请重新生成二维码", false
		case "storage_corrupt", "io_error", "no_data_directory":
			return "无法读写本机账号数据，请检查工作目录", false
		case "protocol":
			return "登录渠道返回了无法识别的扫码状态", false
		case "upstream_rejected":
			if !strings.Contains(api.Message, "login confirmed, but exchanging it failed") {
				return "登录渠道拒绝了请求", false
			}
			const confirmed = "手机已确认，"
			switch {
			case strings.Contains(api.Message, "did not set the required cookies"):
				return confirmed + "渠道未返回登录凭据", false
			case strings.Contains(api.Message, "network error:"):
				return confirmed + "授权时网络中断，请检查网络并刷新账号状态", false
			case strings.Contains(api.Message, "login_buffer failed"):
				return confirmed + "渠道未签发登录票据", false
			case strings.Contains(api.Message, "service rejected the login"):
				return confirmed + "iLink 拒绝登录", false
			}
			if m := oauthStatus.FindStringSubmatch(api.Message); m != nil {
				msg := confirmed + "渠道授权回调失败（HTTP " + m[1]
				if m[2] != "" {
					msg += "，错误码 " + m[2]
				}
				return msg + "）", false
			}
			return confirmed + "渠道授权未完成，请刷新账号状态", false
		}
	}
	return "查询扫码状态失败，请刷新账号状态", false
}
