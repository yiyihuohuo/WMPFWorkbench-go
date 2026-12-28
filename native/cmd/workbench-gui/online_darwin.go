package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"wmpfworkbench/internal/account"
	"wmpfworkbench/internal/app"
	"wmpfworkbench/internal/dumpclient"
	"wmpfworkbench/internal/launch"
	"wmpfworkbench/internal/macpreview"
)

type OnlinePanel struct {
	Busy, SelfCheck               bool
	temporaryGrant                bool
	AppID, Stage, Folder, Capture string
	FlowRev                       uint64
	Connections                   []ConnectionSample
	PacketStatus                  string
	PacketCount                   uint64
	Packets                       []PacketSample
}

type OnlineDelta struct {
	Busy, SelfCheck               bool
	AppID, Stage, Folder, Capture string
	FlowRev                       uint64
	FlowsUpdated                  bool
	Connections                   []ConnectionSample
	PacketStatus                  string
	PacketCount                   uint64
	PacketsReset                  bool
	Packets                       []PacketSample
}

type onlineJob struct {
	mu          sync.Mutex
	panel       OnlinePanel
	cancel      context.CancelFunc
	done        chan struct{}
	ready       chan struct{}
	launchReady chan struct{}
	notifyFn    func()
	lastNotify  time.Time
}

func (j *onlineJob) setNotifier(fn func()) {
	j.mu.Lock()
	j.notifyFn = fn
	j.mu.Unlock()
}

func (j *onlineJob) emitDirtyLocked(immediate bool) {
	fn := j.notifyFn
	if fn == nil {
		return
	}
	now := time.Now()
	if !immediate && now.Sub(j.lastNotify) < 250*time.Millisecond {
		return
	}
	j.lastNotify = now
	go fn()
}

func (j *onlineJob) signalLaunchReady() {
	j.mu.Lock()
	ch := j.launchReady
	j.launchReady = nil
	j.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// Only the packet observer sends this signal; callers can wait for startup
// without counting time spent in the administrator dialog as capture time.
func (j *onlineJob) signalCapture() {
	if j.ready == nil {
		return
	}
	select {
	case <-j.ready:
	default:
		close(j.ready)
	}
}

func (d *MacDesktop) OnlineStatus() OnlinePanel {
	j := &d.online
	j.mu.Lock()
	defer j.mu.Unlock()
	p := j.panel
	p.Connections = append([]ConnectionSample(nil), p.Connections...)
	p.Packets = append([]PacketSample(nil), p.Packets...)
	return p
}

func (d *MacDesktop) OnlineStatusDelta(afterPacketSeq, afterFlowRev uint64) OnlineDelta {
	j := &d.online
	j.mu.Lock()
	defer j.mu.Unlock()
	p := j.panel
	out := OnlineDelta{
		Busy:         p.Busy,
		SelfCheck:    p.SelfCheck,
		AppID:        p.AppID,
		Stage:        p.Stage,
		Folder:       p.Folder,
		Capture:      p.Capture,
		FlowRev:      p.FlowRev,
		PacketStatus: p.PacketStatus,
		PacketCount:  p.PacketCount,
	}
	if p.FlowRev != afterFlowRev {
		out.FlowsUpdated = true
		out.Connections = append([]ConnectionSample(nil), p.Connections...)
	}
	if afterPacketSeq == 0 || afterPacketSeq > p.PacketCount || p.PacketCount == 0 {
		out.PacketsReset = true
		out.Packets = append([]PacketSample(nil), p.Packets...)
	} else if p.PacketCount > afterPacketSeq {
		// If more than the ring buffer capacity arrived since afterPacketSeq, send full window with reset.
		if len(p.Packets) > 0 && p.Packets[0].Seq > afterPacketSeq+1 {
			out.PacketsReset = true
			out.Packets = append([]PacketSample(nil), p.Packets...)
		} else {
			for _, pkt := range p.Packets {
				if pkt.Seq > afterPacketSeq {
					out.Packets = append(out.Packets, pkt)
				}
			}
		}
	}
	return out
}

func (j *onlineJob) stage(s string) {
	j.mu.Lock()
	j.panel.Stage = s
	j.emitDirtyLocked(true)
	j.mu.Unlock()
	if s == "SDK 已接受，等待窗口显示" || s == "正式版窗口已显示" {
		j.signalLaunchReady()
	}
}

func (d *MacDesktop) StopOnline() {
	j := &d.online
	j.mu.Lock()
	cancel, done := j.cancel, j.done
	j.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (d *MacDesktop) ShowPackages() error {
	dir := d.OnlineStatus().Folder
	if dir == "" || exec.Command("/usr/bin/open", "-R", dir).Run() != nil {
		return errors.New("无法定位下载目录")
	}
	return nil
}

func (d *MacDesktop) WarmHostInfo() macpreview.WarmHostStatus {
	if d.preview == nil {
		return macpreview.WarmHostStatus{CacheHuman: "0 B"}
	}
	return d.preview.WarmStatus()
}

func (d *MacDesktop) ReleaseWarmHost() error {
	if d.OnlineStatus().Busy {
		return errors.New("请先停止正在运行的线上任务")
	}
	if d.preview != nil {
		d.preview.CloseWarmRelease()
		d.backend.logf("已释放 WMPF 热宿主")
	}
	return nil
}

func (d *MacDesktop) ClearReleaseCache() (string, error) {
	if d.OnlineStatus().Busy {
		return "", errors.New("请先停止正在运行的线上任务")
	}
	if d.preview == nil {
		return "0 B", nil
	}
	freed, err := d.preview.ClearReleaseCache()
	if err != nil {
		return "", err
	}
	human := fmt.Sprintf("%.1f MB", float64(freed)/(1<<20))
	if freed < 1<<20 {
		human = fmt.Sprintf("%.1f KB", float64(freed)/(1<<10))
	}
	d.backend.logf("已清理正式版缓存 · 释放 %s", human)
	return human, nil
}

type RecentOnlineItem struct {
	AppID     string `json:"appid"`
	Name      string `json:"name"`
	Entry     string `json:"entry,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

func (d *MacDesktop) recentOnlinePath() string {
	if strings.TrimSpace(d.dataDir) == "" {
		return ""
	}
	return filepath.Join(d.dataDir, "desktop", "recent_online.json")
}

func (d *MacDesktop) RecentOnlineAppIDs() []RecentOnlineItem {
	path := d.recentOnlinePath()
	if path == "" {
		return []RecentOnlineItem{}
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 256*1024 {
		return []RecentOnlineItem{}
	}
	var list []RecentOnlineItem
	if json.Unmarshal(raw, &list) != nil {
		return []RecentOnlineItem{}
	}
	out := make([]RecentOnlineItem, 0, min(10, len(list)))
	for _, it := range list {
		if app.AppID.MatchString(it.AppID) {
			out = append(out, it)
			if len(out) == 10 {
				break
			}
		}
	}
	return out
}

func (d *MacDesktop) RecordRecentOnlineAppID(id, name, entry string) {
	id = strings.TrimSpace(id)
	if !app.AppID.MatchString(id) {
		return
	}
	name = strings.TrimSpace(name)
	entry = strings.TrimSpace(entry)
	if len(name) > 120 {
		name = string([]rune(name)[:120])
	}
	if len(entry) > 512 {
		entry = entry[:512]
	}
	path := d.recentOnlinePath()
	if path == "" {
		return
	}
	existing := d.RecentOnlineAppIDs()
	next := make([]RecentOnlineItem, 0, 10)
	if name == "" {
		for _, it := range existing {
			if it.AppID == id && it.Name != "" {
				name = it.Name
				break
			}
		}
	}
	next = append(next, RecentOnlineItem{AppID: id, Name: name, Entry: entry, UpdatedAt: time.Now().Unix()})
	for _, it := range existing {
		if it.AppID == id {
			continue
		}
		next = append(next, it)
		if len(next) == 10 {
			break
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "recent_online-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_ = tmp.Chmod(0o600)
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmpName, path) != nil {
		_ = os.Remove(tmpName)
	}
}

// Desktop only. No arbitrary output paths, background account selection, or
// automatic requests triggered by imported project files.
func (d *MacDesktop) StartOnline(id, entry, action string, authorized, capture, temporary bool) error {
	id = strings.TrimSpace(id)
	entry = strings.TrimSpace(entry)
	if !authorized {
		return errors.New("请确认你有此小程序的开发或测试授权")
	}
	if !app.AppID.MatchString(id) {
		return errors.New("请输入 wx 开头的 18 位 AppID")
	}
	if action != "download" && action != "launch" {
		return errors.New("未知操作")
	}
	if len(entry) > 4096 || strings.IndexFunc(entry, unicode.IsControl) >= 0 || strings.Contains(entry, "://") || strings.HasPrefix(entry, "//") {
		return errors.New("入口页应为小程序内路径")
	}
	d.RecordRecentOnlineAppID(id, "", entry)
	return d.startAccountJob(id, entry, action, capture, temporary && action == "launch")
}

// CheckHostLogin cannot accept a target or acquire packages. Sampling starts only after SDK verification.
func (d *MacDesktop) CheckHostLogin(capture, temporary bool) error {
	return d.startAccountJob("", "", "login-check", capture, temporary)
}

func (d *MacDesktop) startAccountJob(id, entry, action string, capture, temporary bool) error {
	a := &d.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil || a.session != "" {
		return errors.New("请先启动账号服务并完成扫码")
	}
	client := a.client
	return d.startJob(OnlinePanel{AppID: id, temporaryGrant: temporary && capture, Stage: "正在确认登录状态"}, func(ctx context.Context) (string, string, error) {
		return d.runOnline(ctx, client, id, entry, action, capture)
	})
}

func (d *MacDesktop) startJob(panel OnlinePanel, run func(context.Context) (string, string, error)) error {
	j := &d.online
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.panel.Busy {
		return errors.New("已有线上任务正在运行")
	}
	ctx, cancel := context.WithCancel(d.backend.ctx)
	done := make(chan struct{})
	j.cancel, j.done = cancel, done
	panel.Busy = true
	panel.FlowRev = 1
	j.panel = panel
	j.ready = nil
	j.launchReady = nil
	if panel.temporaryGrant {
		j.ready = make(chan struct{})
		if !panel.SelfCheck && panel.AppID != "" {
			j.launchReady = make(chan struct{})
		}
	}
	j.emitDirtyLocked(true)
	go func() {
		dir, msg, err := run(ctx)
		j.signalLaunchReady()
		j.mu.Lock()
		defer j.mu.Unlock()
		defer close(done)
		if ctx.Err() != nil {
			msg = "任务已停止"
		} else if err != nil {
			msg = err.Error()
		}
		cancel()
		j.panel.Folder, j.panel.Stage, j.panel.Busy = dir, msg, false
		j.cancel, j.done = nil, nil
		j.emitDirtyLocked(true)
		if msg != "" {
			d.backend.logf("线上联调 · %s", msg)
		}
	}()
	return nil
}

// The bundled service supports one-use leases. Never fall back to a legacy
// context endpoint after a denial, and reject a changed selection.
type macLease struct {
	*dumpclient.Client
	identity, revision, provider string
}

func (s macLease) LeaseAccount(ctx context.Context) (map[string]any, string, error) {
	denied := errors.New("账号选择已变化或启动授权失败")
	if !macLaunchProvider(s.provider) || s.identity == "" || s.revision == "" {
		return nil, "", denied
	}
	lease, err := s.RequestLaunchLease(ctx)
	if err != nil || lease.Lease == "" || lease.Identity != s.identity ||
		lease.SelectionRevision != s.revision || lease.Provider != s.provider || lease.ExpiresAt <= time.Now().Unix() {
		return nil, "", denied
	}
	result, err := s.RedeemLaunchLease(ctx, lease.Lease)
	if err != nil || result.Identity != s.identity || result.SelectionRevision != s.revision || result.Provider != lease.Provider ||
		result.Account["provider"] != s.provider || result.Account["identity"] != s.identity {
		return nil, "", denied
	}
	return result.Account, s.revision, nil
}

func macLaunchProvider(provider string) bool {
	return provider == "appstore" || provider == "pcmgr"
}

func (d *MacDesktop) runOnline(ctx context.Context, c *dumpclient.Client, id, entry, action string, capture bool) (string, string, error) {
	j := &d.online
	status, err := c.Status(ctx)
	if err != nil || status.Account == nil || !status.Account.Online {
		return "", "", errors.New("尚未登录或登录已过期，请重新扫码")
	}
	if action == "download" {
		j.stage("正在下载正式版主包和分包")
		return downloadRelease(ctx, c, filepath.Join(d.accounts.home, "workspace"), id)
	}
	if !macLaunchProvider(status.Account.Provider) {
		return "", "", errors.New("请通过应用宝或电脑管家渠道扫码后再启动正式版")
	}
	if d.preview.Status().Running {
		return "", "", errors.New("请先关闭本地预览")
	}
	lease := macLease{c, status.Account.Ref(), status.SelectionRevision, status.Account.Provider}
	client := launch.New(&account.Client{Leases: lease})
	var observe func(context.Context, int)
	if capture {
		observe = j.observeNetwork
	}
	if action == "login-check" {
		if status.Account.Provider != "pcmgr" {
			return "", "", errors.New("宿主登录自检需要电脑管家账号")
		}
		err := d.preview.CheckLogin(ctx, func(ctx context.Context) (string, error) {
			authCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			ticket, err := client.LoginCheckTicket(authCtx)
			if err != nil {
				msg, retry := safeOnlineAuthError(err, true)
				if retry && d.tryKeepAliveRenew(authCtx, c, status.Account) {
					ticket, err = client.LoginCheckTicket(authCtx)
					if err == nil {
						return ticket, nil
					}
					msg, _ = safeOnlineAuthError(err, true)
				}
				return "", errors.New(msg)
			}
			return ticket, nil
		}, j.stage, observe, j.ready)
		msg := "WMPF 登录自检成功 · 已关闭宿主，未启动小程序"
		if err == nil && capture {
			s := d.OnlineStatus()
			msg += fmt.Sprintf(" · %d 条连接样本", len(s.Connections))
			if s.PacketCount > 0 {
				msg += fmt.Sprintf(" · %d 个包", s.PacketCount)
			}
		}
		return "", msg, err
	}
	grant := func(ctx context.Context) ([]byte, string, error) {
		cfg, ticket, retry, err := authorizeReleaseWithRetryFlag(ctx, client, id, entry)
		if err != nil && retry && d.tryKeepAliveRenew(ctx, c, status.Account) {
			cfg, ticket, _, err = authorizeReleaseWithRetryFlag(ctx, client, id, entry)
		}
		return cfg, ticket, err
	}
	accountKey := status.Account.Provider + ":" + status.Account.Ref()
	err = d.preview.RunWarmRelease(ctx, accountKey, id, grant, j.stage, observe)
	return "", "正式版已关闭", err
}

var pcmgrRejectCode = regexp.MustCompile(`^电脑管家(取票|启动参数)被拒绝 \(code (-?[0-9]{1,8})\)$`)

func safeOnlineAuthError(err error, loginCheck bool) (string, bool) {
	if err == nil {
		return "", false
	}
	raw := err.Error()
	if m := pcmgrRejectCode.FindStringSubmatch(raw); m != nil {
		kind, code := m[1], m[2]
		if kind == "取票" {
			if code == "1" {
				return "电脑管家取票被拒绝 (code 1)，当前登录凭据已在服务端失效，请在「扫码与账号」重新扫码", true
			}
			return fmt.Sprintf("电脑管家取票被拒绝 (code %s)，请检查账号登录状态或重新扫码后重试", code), true
		}
		return fmt.Sprintf("电脑管家启动参数被拒绝 (code %s)，请检查小程序状态或重试", code), false
	}
	for _, safe := range []string{"服务端详情中没有请求的小程序", "小程序当前未上架", "需要实际 PCSDK 授权", "登录票据格式无效", "账号选择已变化或启动授权失败", "电脑管家网络请求失败"} {
		if raw == safe {
			return safe, false
		}
	}
	for _, prefix := range []string{"电脑管家取票被拒绝", "电脑管家启动参数被拒绝", "电脑管家凭据缺少"} {
		if strings.HasPrefix(raw, prefix) {
			return prefix + "，请检查账号登录状态后重试", prefix == "电脑管家取票被拒绝"
		}
	}
	retry := strings.HasPrefix(raw, "启动服务拒绝请求")
	if loginCheck {
		return "未取得电脑管家登录授权，请确认当前账号在线且渠道可用", retry
	}
	return "未取得启动授权，请检查渠道上架状态、账号权限与网络", retry
}

// tryKeepAliveRenew runs one sidecar keepalive after an upstream ticket/auth
// rejection and reports whether credentials actually rotated so the caller
// only retries when fresh material exists.
func (d *MacDesktop) tryKeepAliveRenew(ctx context.Context, c *dumpclient.Client, before *dumpclient.AccountView) bool {
	if c == nil || before == nil {
		return false
	}
	keepCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := c.KeepAlive(keepCtx)
	if err != nil || res.Account == nil || !res.Account.Online {
		if d.preview != nil {
			d.preview.CloseWarmRelease()
		}
		return false
	}
	return res.Account.LastRefresh > before.LastRefresh || res.Account.UpdatedAt > before.UpdatedAt
}

func authorizeRelease(ctx context.Context, client *launch.Client, id, entry string) ([]byte, string, error) {
	cfg, ticket, _, err := authorizeReleaseWithRetryFlag(ctx, client, id, entry)
	return cfg, ticket, err
}

func authorizeReleaseWithRetryFlag(ctx context.Context, client *launch.Client, id, entry string) ([]byte, string, bool, error) {
	authCtx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	var config []byte
	var ticket string
	err := client.WithLaunch(authCtx, id, entry, func(cfg []byte, t string) error {
		config, ticket = cfg, t
		return nil
	})
	if err != nil {
		msg, retry := safeOnlineAuthError(err, false)
		return nil, "", retry, errors.New(msg)
	}
	return config, ticket, false, nil
}

func downloadRelease(ctx context.Context, c *dumpclient.Client, workspace, id string) (string, string, error) {
	base, err := os.MkdirTemp(workspace, "release-")
	if err != nil {
		return "", "", errors.New("无法创建独立的下载目录")
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(base)
		}
	}()
	r, err := c.Download(ctx, dumpclient.DownloadOptions{AppID: id, Out: base, AllPackages: true, Concurrency: 2})
	if err != nil {
		return "", "", errors.New("下载失败，请检查账号授权、AppID、版本和网络")
	}
	dir := filepath.Join(base, "original_wxapkg", id, "wxapkg")
	invalid := errors.New("下载结果不完整，或返回的 AppID、路径与文件大小不匹配")
	if r.AppID != id || r.OutDir != dir || len(r.Packages) == 0 {
		return "", "", invalid
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", "", invalid
	}
	defer root.Close()
	for p := dir; p != base; p = filepath.Dir(p) {
		rel, _ := filepath.Rel(base, p)
		if fi, e := root.Lstat(rel); e != nil || !fi.IsDir() {
			return "", "", invalid
		}
	}
	// The sidecar lists every attempt, including failures it later recovered
	// from. Its HTTP result omits the manifest's missing_sub_packages field.
	type key struct {
		module string
		kind   int
	}
	var total int64
	main := false
	files := map[string]bool{}
	good, failed := map[key]bool{}, map[key]bool{}
	for _, p := range r.Packages {
		if p.Skipped {
			continue
		}
		k := key{releaseModule(p.Module), p.Type}
		if p.Error != "" {
			failed[k] = true
			continue
		}
		if p.Size < 18 || filepath.Dir(p.Path) != dir || p.Path != filepath.Clean(p.Path) || filepath.Ext(p.Path) != ".wxapkg" || files[p.Path] {
			return "", "", invalid
		}
		rel, _ := filepath.Rel(base, p.Path)
		if !validReleaseFile(root, rel, p.Size) {
			return "", "", invalid
		}
		files[p.Path] = true
		good[k] = true
		total += p.Size
		if k.module == "" && (k.kind == 0 || k.kind == 4 || k.kind == 23) {
			main = true
		}
	}
	if !main {
		return "", "", invalid
	}
	missing, err := missingReleaseModules(root, id, dir)
	if err != nil {
		return "", "", invalid
	}
	for k := range failed {
		if !good[k] {
			missing[k.module] = true
		}
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	keep = true
	if len(missing) > 0 {
		return dir, fmt.Sprintf("部分下载 · 已保留 %d 个包，%d 个模块存在缺失或失败", len(files), len(missing)), nil
	}
	return dir, fmt.Sprintf("已下载并核对 %d 个包，共 %d 字节", len(files), total), nil
}

func releaseModule(name string) string {
	name = strings.Trim(strings.TrimSpace(name), "/")
	if strings.EqualFold(name, "__APP__") {
		return ""
	}
	return name
}

func validReleaseFile(root *os.Root, path string, size int64) bool {
	fi, err := root.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != size {
		return false
	}
	f, err := root.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var header [18]byte
	_, err = io.ReadFull(f, header[:])
	return err == nil && header[0] == 0xbe && header[13] == 0xed
}

func missingReleaseModules(root *os.Root, id, dir string) (map[string]bool, error) {
	missing := map[string]bool{}
	path := filepath.Join("original_wxapkg", id, "wxapkg", "manifest.json")
	fi, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return missing, nil
	}
	invalid := errors.New("下载清单无效")
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 16<<20 {
		return nil, invalid
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	var manifest struct {
		AppID   string   `json:"appid"`
		OutDir  string   `json:"out_dir"`
		Missing []string `json:"missing_sub_packages"`
	}
	dec := json.NewDecoder(io.LimitReader(f, 16<<20))
	if dec.Decode(&manifest) != nil || dec.Decode(new(any)) != io.EOF || manifest.AppID != id || manifest.OutDir != dir {
		return nil, invalid
	}
	for _, module := range manifest.Missing {
		missing[releaseModule(module)] = true
	}
	return missing, nil
}
