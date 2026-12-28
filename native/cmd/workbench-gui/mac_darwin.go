package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"wmpfworkbench/internal/app"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/dynamic"
	"wmpfworkbench/internal/macpreview"
)

// Only bind supported operations. The Windows sidecars do not ship in the Mac app.
type MacDesktop struct {
	accounts    macAccounts
	online      onlineJob
	search      macSearchState
	backend     desktopBase
	preview     *macpreview.Manager
	mu          sync.Mutex
	project     string
	unpackedDir string
	library     projectLibrary
	metaMu      sync.Mutex
	metaCache   map[string]cachedProjectMeta
	cfg         *config.Store
	dataDir     string
	outDir      string
	dyn         *dynamic.Manager
	scanReport  string
	port        int
	http        *previewHTTP
}

func (d *MacDesktop) Architecture() string {
	if goruntime.GOARCH == "amd64" {
		return "x86_64"
	}
	return goruntime.GOARCH
}

func (d *MacDesktop) PickProject() (string, error) {
	dir, err := runtime.OpenDirectoryDialog(d.backend.ctx, runtime.OpenDialogOptions{Title: "选择小程序项目或源码目录"})
	if err != nil || dir == "" {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if err = macpreview.ValidateProject(dir); err != nil {
		return "", err
	}
	if err := d.setProject(dir); err != nil {
		return "", err
	}
	return dir, nil
}
func (d *MacDesktop) setProject(dir string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.preview.Status().Running {
		return errors.New("请先停止当前预览再切换项目")
	}
	d.project = dir
	d.unpackedDir = ""
	d.library.currentID = ""
	return nil
}
func (d *MacDesktop) UseSample() error { return d.setProject("") }
func (d *MacDesktop) beginPreview(appid, path, projectID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.permittedProjects()[0]
	if appid != "" || projectID != "" {
		var err error
		b, _, err = d.resolveProject(appid, projectID)
		if err != nil {
			return "", err
		}
	}
	if appid == "" && b.dir != "" {
		if _, err := d.metadata(b); err != nil {
			return "", err
		}
	}
	id, err := d.preview.Begin(b.dir, appid, path)
	if err != nil {
		d.backend.logf("未能启动预览 · %v", err)
		return "", err
	}
	d.library.runningDir, d.library.runningID = b.dir, b.id
	d.backend.logf("正在准备本地预览窗口")
	return id, nil
}
func (d *MacDesktop) PreviewEngine() string                { return d.preview.EnginePreference() }
func (d *MacDesktop) SetPreviewEngine(engine string) error { return d.preview.SetEngine(engine) }
func (d *MacDesktop) StartPreview() error                  { _, err := d.beginPreview("", "", ""); return err }
func (d *MacDesktop) PreviewRoutes(id string) ([]macpreview.Route, error) {
	return d.preview.Routes(id)
}
func (d *MacDesktop) NavigatePreview(id, path, method string) (macpreview.Status, error) {
	return d.preview.Navigate(d.backend.ctx, id, path, method)
}
func (d *MacDesktop) HidePreview(id string, hide bool) (macpreview.Status, error) {
	return d.preview.SetHidden(d.backend.ctx, id, hide)
}
func (d *MacDesktop) SandboxLogin() string { return d.preview.LoginState() }
func (d *MacDesktop) CheckSampleLaunch(id string) error {
	result, err := d.preview.CheckSampleLaunch(d.backend.ctx, id)
	if err == nil {
		d.backend.logf("内置示例 · LaunchApplet 返回 %s", result.SampleLaunchCode)
	}
	return err
}
func (d *MacDesktop) StopPreview()                     { d.preview.Stop(); d.backend.logf("已停止预览") }
func (d *MacDesktop) PreviewStatus() macpreview.Status { return d.preview.Status() }
func (d *MacDesktop) Logs() []string                   { return d.backend.Logs() }
func (d *MacDesktop) ClearLogs() []string              { return d.backend.ClearLogs() }
func (d *MacDesktop) Icon() string                     { return d.backend.Icon() }
func (d *MacDesktop) OpenURL(url string)               { d.backend.OpenURL(url) }
func (d *MacDesktop) Version() string                  { return appVersion }

func platformDesktop(root, mode string, selfCheck bool, port int, cfgPath string) (bool, error) {
	if mode != "" && mode != "stdio" && mode != "http" {
		return true, errors.New("请指定 -mcp stdio 或 -mcp http")
	}
	p, err := app.Resolve(root)
	if err != nil {
		return true, err
	}
	exe, err := os.Executable()
	if err != nil {
		return true, err
	}
	manager := macpreview.New(p.Runtime, filepath.Join(filepath.Dir(exe), "..", "Resources"))
	defer manager.Stop()
	d := &MacDesktop{preview: manager, cfg: config.New(resolveMCPConfigPath(p, cfgPath)), dataDir: p.Data, outDir: p.Out, port: port}
	d.accounts.exe = filepath.Join(filepath.Dir(exe), "..", "Resources", "wx-dump")
	d.accounts.home = filepath.Join(p.Data, "mac-login")
	defer d.StopAccountService()
	defer d.StopPreviewHTTP()
	if mode != "" {
		if dir := os.Getenv("WMPF_PREVIEW_PROJECT"); dir != "" {
			abs, err := filepath.Abs(dir)
			if err != nil {
				return true, err
			}
			d.project, err = filepath.EvalSymlinks(abs)
			if err != nil {
				return true, err
			}
		}
		if raw := os.Getenv("WMPF_PREVIEW_PROJECTS"); raw != "" {
			if err := d.library.parse([]byte(raw), true); err != nil {
				return true, err
			}
		}
		return true, d.servePreview(mode)
	}
	release, ok, err := tryAcquireOwnerLock(filepath.Join(p.Data, "desktop.lock"))
	if err != nil {
		return true, err
	}
	if !ok {
		return true, fmt.Errorf("该工作区已打开")
	}
	defer release()
	d.library.load(filepath.Join(p.Data, "mac-projects.json"))
	ready := make(chan struct{})
	err = wails.Run(&options.App{
		Title: "小程序工作台", Width: 920, Height: 620, MinWidth: 640, MinHeight: 480,
		AssetServer: &assetserver.Options{Assets: assets, Middleware: d.macDesktopAssets},
		OnStartup: func(ctx context.Context) {
			d.backend.ctx = ctx
			d.preview.SetOnChange(func(s macpreview.Status) {
				runtime.EventsEmit(ctx, "mac:preview-status", s)
			})
			d.online.setNotifier(func() {
				runtime.EventsEmit(ctx, "mac:online-dirty")
			})
			d.backend.logf("macOS 工作台已启动")
			if selfCheck {
				runtime.EventsOnce(ctx, "mac:desktop-ready", func(...interface{}) { close(ready) })
			}
		},
		OnShutdown: func(context.Context) { d.StopPreviewHTTP(); d.StopAccountService(); d.preview.Stop() },
		Bind:       []any{d},
		OnDomReady: func(ctx context.Context) {
			if selfCheck {
				go func() {
					select {
					case <-ready:
						fmt.Println("macOS desktop ready")
					case <-time.After(12 * time.Second):
					}
					runtime.Quit(ctx)
				}()
			}
		},
	})
	if selfCheck && err == nil {
		select {
		case <-ready:
		default:
			err = errors.New("macOS 界面未能完成初始化")
		}
	}
	return true, err
}
