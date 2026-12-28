package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"wmpfworkbench/internal/app"
	"wmpfworkbench/internal/dynamic"
	"wmpfworkbench/internal/macpreview"
)

type localAPISurface struct {
	localSession
	AppID          string `json:"appid,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
	Limit          int    `json:"limit,omitempty" jsonschema:"返回数量上限（1-200，默认 100）。"`
	Offset         int    `json:"offset,omitempty" jsonschema:"读取偏移，不小于 0。"`
	IncludePageMap bool   `json:"include_page_map,omitempty" jsonschema:"true 时附带静态路由、事件处理函数与接口图谱。"`
}

type localScanRules struct {
	Action   string `json:"action,omitempty" jsonschema:"list（默认）、add、update 或 remove。"`
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Pattern  string `json:"pattern,omitempty"`
	Severity string `json:"severity,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
}

type localScanRun struct {
	localSession
	AppID     string `json:"appid,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

type localRecon struct {
	localSession
	IncludeUI      *bool `json:"include_ui,omitempty" jsonschema:"默认 true，同时返回当前页可见控件与 @eN 引用。"`
	IncludePageMap *bool `json:"include_page_map,omitempty" jsonschema:"默认 true，附带静态页面路由与事件图谱。"`
	MaxElements    int   `json:"max_elements,omitempty" jsonschema:"UI 元素上限（1-150，默认 60）。"`
	MaxEndpoints   int   `json:"max_endpoints,omitempty" jsonschema:"静态接口摘要上限（1-200，默认 40）。"`
}

type localTrace struct {
	localSession
	Action string `json:"action,omitempty" jsonschema:"list（默认）、export 或 clear。"`
	Limit  int    `json:"limit,omitempty" jsonschema:"返回的最大步数（1-200，默认 50）。"`
}

type localConsoleList struct {
	localSession
	Level string `json:"level,omitempty" jsonschema:"all（默认）、log、info、warn 或 error。"`
	Limit int    `json:"limit,omitempty" jsonschema:"返回条数上限（1-100，默认 50）。"`
}

type localWxAPIList struct {
	localSession
	API   string `json:"api,omitempty" jsonschema:"按 wx API 名称子串筛选，例如 Storage、request、navigate。"`
	Limit int    `json:"limit,omitempty" jsonschema:"返回条数上限（1-100，默认 50）。"`
}

type localUnpackWxapkg struct {
	AppID        string `json:"appid,omitempty" jsonschema:"工作台下载目录中已拉取的小程序 AppID（wx+16位小写十六进制）；不传 project_id 时仅在受控下载沙箱内查找该 AppID 的 .wxapkg 主包/分包。"`
	ProjectID    string `json:"project_id,omitempty" jsonschema:"已选择或显式共享的本地项目 ID，配合 relative_path 解包该项目目录内的 .wxapkg。"`
	RelativePath string `json:"relative_path,omitempty" jsonschema:"相对于受控目录的 .wxapkg 路径（如 __APP__.wxapkg），留空时自动合并解包下载目录下全部 .wxapkg。"`
	FormatCode   *bool  `json:"format_code,omitempty" jsonschema:"默认 true，对解包后的压缩 .js/.json 执行纯 Go 轻量换行格式化以提升静态扫描可读性（不执行任何目标代码）。"`
}

func (d *MacDesktop) dynamicStorage() (*dynamic.Manager, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dyn != nil {
		return d.dyn, d.scanReport, nil
	}
	base := d.dataDir
	if base == "" && d.cfg != nil && d.cfg.Path != "" {
		base = filepath.Dir(d.cfg.Path)
	}
	if base == "" {
		return nil, "", errors.New("未初始化静态分析数据目录")
	}
	dir := filepath.Join(base, "desktop", "dynamic")
	d.dyn = dynamic.New(dir, nil)
	d.scanReport = filepath.Join(dir, "scan-report.html")
	return d.dyn, d.scanReport, nil
}

func (d *MacDesktop) resolveAnalysisTarget(sessionID, appid, projectID string) (bookmark, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var b bookmark
	s := d.preview.Status()
	switch {
	case sessionID != "":
		if !s.Running || s.SessionID != sessionID {
			return bookmark{}, "", errors.New("指定的会话已结束")
		}
		b = bookmark{id: d.library.runningID, dir: d.library.runningDir}
	case appid != "" || projectID != "":
		if projectID != "" {
			if dir, ok := d.library.unpacked[projectID]; ok && dir != "" {
				return bookmark{id: projectID, dir: dir}, dir, nil
			}
		}
		var err error
		b, _, err = d.resolveProject(appid, projectID)
		if err != nil {
			return bookmark{}, "", err
		}
	case s.Running:
		b = bookmark{id: d.library.runningID, dir: d.library.runningDir}
	default:
		b = d.permittedProjects()[0]
	}
	if _, err := d.metadata(b); err != nil {
		return bookmark{}, "", err
	}
	dir := b.dir
	if dir == "" {
		dir = d.preview.SampleDir()
	}
	return b, dir, nil
}

func (d *MacDesktop) scanRulesList() ([]dynamic.ScanRule, error) {
	dyn, _, err := d.dynamicStorage()
	if err != nil {
		return nil, err
	}
	raw, err := dyn.ScanRules(map[string]any{"action": "list"})
	if err != nil {
		return nil, err
	}
	out, _ := raw.(map[string]any)
	rules, _ := out["rules"].([]dynamic.ScanRule)
	return rules, nil
}

func (d *MacDesktop) scanDirectory(b bookmark, dir string) (macpreview.ScanResult, error) {
	rules, err := d.scanRulesList()
	if err != nil {
		return macpreview.ScanResult{}, err
	}
	res, err := macpreview.ScanProject(dir, rules)
	if err != nil {
		return macpreview.ScanResult{}, err
	}
	if b.dir == "" {
		res.Name = "内置计数示例"
	}
	if _, reportPath, err := d.dynamicStorage(); err == nil && reportPath != "" {
		if err := macpreview.WriteScanReport(reportPath, res); err != nil {
			return macpreview.ScanResult{}, err
		}
	}
	return res, nil
}

func (d *MacDesktop) runProjectScan(sessionID, appid, projectID string) (bookmark, macpreview.ScanResult, error) {
	b, dir, err := d.resolveAnalysisTarget(sessionID, appid, projectID)
	if err != nil {
		return bookmark{}, macpreview.ScanResult{}, err
	}
	res, err := d.scanDirectory(b, dir)
	if err != nil {
		return bookmark{}, macpreview.ScanResult{}, err
	}
	return b, res, nil
}

// Desktop Wails bindings for the macOS Static Analysis view.
func (d *MacDesktop) analysisDirForDesktop() (bookmark, string, error) {
	d.mu.Lock()
	unpacked := d.unpackedDir
	d.mu.Unlock()
	if unpacked != "" {
		return bookmark{dir: unpacked}, unpacked, nil
	}
	return d.resolveAnalysisTarget("", "", "")
}

func (d *MacDesktop) UnpackLocalWxapkg(appID string) (macpreview.UnpackResult, error) {
	file, err := runtime.OpenFileDialog(d.backend.ctx, runtime.OpenDialogOptions{
		Title:   "选择本地 .wxapkg 小程序包",
		Filters: []runtime.FileFilter{{DisplayName: "微信小程序包", Pattern: "*.wxapkg"}},
	})
	if err != nil || file == "" {
		return macpreview.UnpackResult{}, err
	}
	return d.unpackWxapkgPath(file, appID)
}

func (d *MacDesktop) unpackWxapkgPath(file, appID string) (macpreview.UnpackResult, error) {
	baseOut := d.outDir
	if baseOut == "" && d.dataDir != "" {
		baseOut = filepath.Join(d.dataDir, "out")
	}
	if baseOut == "" && d.cfg != nil && d.cfg.Path != "" {
		baseOut = filepath.Join(filepath.Dir(d.cfg.Path), "out")
	}
	if baseOut == "" {
		return macpreview.UnpackResult{}, errors.New("未配置本地输出目录")
	}
	tag := strings.TrimSpace(appID)
	if tag == "" {
		tag = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, tag)
	if safe == "" {
		safe = "package"
	}
	outDir := filepath.Join(baseOut, "wxapkg", safe+"-"+time.Now().Format("20060102-150405"))
	res, err := macpreview.UnpackWxapkg(file, appID, outDir)
	if err != nil {
		return macpreview.UnpackResult{}, err
	}
	if res.HasAppJSON {
		_ = d.addBookmark(res.OutDir)
		d.mu.Lock()
		d.unpackedDir = ""
		if !d.preview.Status().Running {
			d.project = res.OutDir
			d.library.currentID = ""
		}
		d.mu.Unlock()
	} else if res.HasConfig {
		d.mu.Lock()
		d.unpackedDir = res.OutDir
		d.mu.Unlock()
	}
	d.backend.logf("已解包本地 wxapkg · %d 个文件", res.FileCount)
	return res, nil
}

func (d *MacDesktop) ClearUnpackedAnalysisTarget() {
	d.mu.Lock()
	d.unpackedDir = ""
	d.mu.Unlock()
}

func (d *MacDesktop) AnalysisTargetLabel() map[string]any {
	d.mu.Lock()
	unpacked := d.unpackedDir
	d.mu.Unlock()
	if unpacked != "" {
		return map[string]any{"name": filepath.Base(unpacked), "unpacked": true}
	}
	row := d.DisplayProject()
	return map[string]any{"name": row.Name, "appid": row.AppID, "unpacked": false}
}

func (d *MacDesktop) AnalyzeCurrentProject() (map[string]any, error) {
	b, dir, err := d.analysisDirForDesktop()
	if err != nil {
		return nil, err
	}
	out, err := macpreview.AnalyzeProject(dir, 100, 0, true)
	if err != nil {
		return nil, err
	}
	if b.dir == "" {
		out["name"] = "内置计数示例"
	}
	out["project_id"] = b.id
	out["built_in"] = b.dir == ""
	return out, nil
}

func (d *MacDesktop) ScanCurrentProject() (macpreview.ScanResult, error) {
	b, dir, err := d.analysisDirForDesktop()
	if err != nil {
		return macpreview.ScanResult{}, err
	}
	return d.scanDirectory(b, dir)
}

func (d *MacDesktop) ScanRulesSummary() (map[string]int, error) {
	rules, err := d.scanRulesList()
	if err != nil {
		return nil, err
	}
	enabled := 0
	for _, r := range rules {
		if r.Enabled {
			enabled++
		}
	}
	return map[string]int{"total": len(rules), "enabled": enabled}, nil
}

func (d *MacDesktop) ListScanRules() ([]dynamic.ScanRule, error) {
	return d.scanRulesList()
}

func (d *MacDesktop) SaveScanRule(action, id, name, pattern, severity string, enabled bool) ([]dynamic.ScanRule, error) {
	dyn, _, err := d.dynamicStorage()
	if err != nil {
		return nil, err
	}
	m := map[string]any{"action": strings.TrimSpace(action), "enabled": enabled}
	if strings.TrimSpace(id) != "" {
		m["id"] = strings.TrimSpace(id)
	}
	if strings.TrimSpace(name) != "" {
		m["name"] = strings.TrimSpace(name)
	}
	if strings.TrimSpace(pattern) != "" {
		m["pattern"] = pattern
	}
	if strings.TrimSpace(severity) != "" {
		m["severity"] = strings.TrimSpace(severity)
	}
	if _, err := dyn.ScanRules(m); err != nil {
		return nil, err
	}
	return d.scanRulesList()
}

// ExportAnalysisSummary saves a Markdown static audit summary (API surface +
// sensitive findings) for the current analysis target without leaking host paths.
func (d *MacDesktop) ExportAnalysisSummary() (string, error) {
	b, dir, err := d.analysisDirForDesktop()
	if err != nil {
		return "", err
	}
	apiRes, err := macpreview.AnalyzeProject(dir, 200, 0, true)
	if err != nil {
		return "", err
	}
	scanRes, err := d.scanDirectory(b, dir)
	if err != nil {
		return "", err
	}
	var md strings.Builder
	fmt.Fprintf(&md, "# 小程序静态审计摘要\n\n")
	fmt.Fprintf(&md, "- 生成时间：%s\n", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&md, "- 项目名称：%s\n", scanRes.Name)
	fmt.Fprintf(&md, "- AppID：`%s`\n", scanRes.AppID)
	fmt.Fprintf(&md, "- 扫描文件数：%d\n", scanRes.FilesScanned)
	fmt.Fprintf(&md, "- 敏感命中：总计 %d（高危 %d / 中危 %d / 低危 %d / 提示 %d）\n\n",
		scanRes.Count, scanRes.Summary.High, scanRes.Summary.Medium, scanRes.Summary.Low, scanRes.Summary.Info)
	md.WriteString("## 敏感信息命中\n\n")
	if len(scanRes.Findings) == 0 {
		md.WriteString("未发现敏感信息命中。\n\n")
	} else {
		md.WriteString("| 等级 | 规则 | 文件:行号 | 片段 |\n|---|---|---|---|\n")
		for _, f := range scanRes.Findings {
			snip := strings.ReplaceAll(strings.ReplaceAll(f.Snippet, "|", "\\|"), "\n", " ")
			fmt.Fprintf(&md, "| %s | %s | `%s:%d` | `%s` |\n", strings.ToUpper(f.Severity), f.Rule, f.FileDisplay, f.Line, snip)
		}
		md.WriteByte('\n')
	}
	md.WriteString("## 静态接口与云函数（candidate）\n\n")
	writePairs := func(title string, raw any) {
		rows, _ := raw.([]any)
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(&md, "### %s（%d）\n\n", title, len(rows))
		for _, item := range rows {
			pair, _ := item.([]any)
			if len(pair) < 2 {
				continue
			}
			meta, _ := pair[1].(map[string]any)
			cnt := meta["count"]
			fmt.Fprintf(&md, "- `%v`（×%v）\n", pair[0], cnt)
		}
		md.WriteByte('\n')
	}
	writePairs("wx 网络调用", apiRes["wx_api_urls"])
	writePairs("候选 URL", apiRes["request_urls"])
	writePairs("候选云函数", apiRes["cloud_functions"])

	dest, err := runtime.SaveFileDialog(d.backend.ctx, runtime.SaveDialogOptions{
		Title:           "导出静态审计摘要（Markdown）",
		DefaultFilename: "wmpf-audit-" + time.Now().Format("20060102-150405") + ".md",
		Filters:         []runtime.FileFilter{{DisplayName: "Markdown 报告", Pattern: "*.md"}},
	})
	if err != nil || dest == "" {
		return "", err
	}
	if !strings.HasSuffix(strings.ToLower(dest), ".md") {
		dest += ".md"
	}
	if err := os.WriteFile(dest, []byte(md.String()), 0o600); err != nil {
		return "", err
	}
	d.backend.logf("已导出静态审计摘要")
	return dest, nil
}

// ImportHARAndCorrelate opens a local HAR 1.2 file exported from Proxyman,
// Charles or DevTools and cross-verifies observed L7 endpoints against static
// candidates in the current analysis target.
func (d *MacDesktop) ImportHARAndCorrelate() (macpreview.HARCorrelationResult, error) {
	file, err := runtime.OpenFileDialog(d.backend.ctx, runtime.OpenDialogOptions{
		Title:   "选择抓包导出的 .har 文件（Proxyman / Charles / 浏览器）",
		Filters: []runtime.FileFilter{{DisplayName: "HAR 流量记录", Pattern: "*.har;*.json"}},
	})
	if err != nil || file == "" {
		return macpreview.HARCorrelationResult{}, err
	}
	_, dir, err := d.analysisDirForDesktop()
	if err != nil {
		return macpreview.HARCorrelationResult{}, err
	}
	res, err := macpreview.CorrelateHARWithProject(file, dir)
	if err != nil {
		return macpreview.HARCorrelationResult{}, err
	}
	d.backend.logf("HAR 交叉印证完成 · 实测确认 %d 个静态接口，另发现 %d 个动态接口", res.ConfirmedCount, res.LiveOnlyCount)
	return res, nil
}

// ImportHARPreview avoids serializing thousands of rows across Wails when
// the panel only shows the top 60 per group. Keep the full import API intact.
func (d *MacDesktop) ImportHARPreview() (macpreview.HARCorrelationResult, error) {
	res, err := d.ImportHARAndCorrelate()
	return harPanelPreview(res), err
}

func harPanelPreview(res macpreview.HARCorrelationResult) macpreview.HARCorrelationResult {
	const limit = 60
	res.ConfirmedStaticAndLive = res.ConfirmedStaticAndLive[:min(limit, len(res.ConfirmedStaticAndLive))]
	res.LiveOnly = res.LiveOnly[:min(limit, len(res.LiveOnly))]
	return res
}

func (d *MacDesktop) HasScanReport() bool {
	_, reportPath, err := d.dynamicStorage()
	if err != nil || reportPath == "" {
		return false
	}
	st, err := os.Stat(reportPath)
	return err == nil && st.Mode().IsRegular()
}

func (d *MacDesktop) OpenScanReport() error {
	_, reportPath, err := d.dynamicStorage()
	if err != nil {
		return err
	}
	st, err := os.Stat(reportPath)
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("尚未生成扫描报告，请先执行扫描")
	}
	return exec.Command("/usr/bin/open", reportPath).Start()
}

func (d *MacDesktop) addAnalysisTools(server *mcp.Server, disabled []string) {
	inspectDisabled := slices.Contains(disabled, "applet.inspect")
	analysisDisabled := slices.Contains(disabled, "extract_api_surface")
	scanDisabled := slices.Contains(disabled, "scan.run")

	mcp.AddTool(server, &mcp.Tool{
		Name:        "extract_api_surface",
		Description: "从当前或明确共享的本地项目源码中静态提取候选 URL、wx.request/uploadFile/downloadFile/connectSocket、云函数、关联 AppID，以及可选的页面路由图谱（page_map）。静态命中均为 candidate 级别。",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args localAPISurface) (*mcp.CallToolResult, map[string]any, error) {
		b, dir, err := d.resolveAnalysisTarget(args.ID, args.AppID, args.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		out, err := macpreview.AnalyzeProject(dir, args.Limit, args.Offset, args.IncludePageMap)
		if err != nil {
			return nil, nil, err
		}
		if b.dir == "" {
			out["name"] = "内置计数示例"
		}
		out["project_id"] = b.id
		out["built_in"] = b.dir == ""
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "scan.rules",
		Description: "管理本地敏感信息扫描规则（内置 26 条常用规则并支持自定义规则）：action 支持 list（默认）、add、update、remove。",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args localScanRules) (*mcp.CallToolResult, map[string]any, error) {
		dyn, _, err := d.dynamicStorage()
		if err != nil {
			return nil, nil, err
		}
		m := map[string]any{}
		if args.Action != "" {
			m["action"] = args.Action
		}
		if args.ID != "" {
			m["id"] = args.ID
		}
		if args.Name != "" {
			m["name"] = args.Name
		}
		if args.Pattern != "" {
			m["pattern"] = args.Pattern
		}
		if args.Severity != "" {
			m["severity"] = args.Severity
		}
		if args.Enabled != nil {
			m["enabled"] = *args.Enabled
		}
		res, err := dyn.ScanRules(m)
		if err != nil {
			return nil, nil, err
		}
		out, _ := res.(map[string]any)
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "scan.run",
		Description: "对当前或明确共享的本地项目源码执行敏感信息扫描（基于已启用规则），生成本地 HTML 报告并返回相对路径命中结果。",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args localScanRun) (*mcp.CallToolResult, map[string]any, error) {
		b, res, err := d.runProjectScan(args.ID, args.AppID, args.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{
			"ok":               true,
			"mode":             "local_preview",
			"project_id":       b.id,
			"appid":            res.AppID,
			"name":             res.Name,
			"built_in":         b.dir == "",
			"files_scanned":    res.FilesScanned,
			"count":            res.Count,
			"truncated":        res.Truncated,
			"summary":          res.Summary,
			"findings":         res.Findings,
			"report_available": true,
		}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "scan.report",
		Description: "查询最近一次本地敏感信息扫描 HTML 报告的生成状态、体积与更新时间。报告文件可在桌面端「静态分析」页打开。",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
		_, reportPath, err := d.dynamicStorage()
		if err != nil {
			return nil, nil, err
		}
		st, err := os.Stat(reportPath)
		if err != nil || !st.Mode().IsRegular() {
			return nil, map[string]any{"ok": true, "exists": false}, nil
		}
		return nil, map[string]any{
			"ok":         true,
			"exists":     true,
			"size":       st.Size(),
			"updated_at": st.ModTime().UTC().Format(time.RFC3339),
		}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "applet.recon",
		Description: "一键冷启侦察：单次返回当前本地预览运行态、路由清单、可见控件与 @eN 引用、静态页面图谱（page_map）与候选 API 摘要。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localRecon) (*mcp.CallToolResult, map[string]any, error) {
		s := d.preview.Status()
		if !s.Ready || (args.ID != "" && args.ID != s.SessionID) {
			return nil, nil, errors.New("当前本地预览会话未就绪或已结束")
		}
		routes, err := d.preview.Routes(s.SessionID)
		if err != nil {
			return nil, nil, err
		}
		out := map[string]any{
			"ok":          true,
			"mode":        "local_preview",
			"session_id":  s.SessionID,
			"appid":       s.AppID,
			"runtime":     sessionInfo(s),
			"routes":      routes,
			"route_count": len(routes),
			"capabilities": map[string]any{
				"dom_ui":           !inspectDisabled && !s.Hidden,
				"act":              !slices.Contains(disabled, "applet.act"),
				"static_analysis":  !analysisDisabled,
				"scan":             !scanDisabled,
				"network_capture":  false,
				"causal_trace":     true,
				"recommended_flow": "inspect(ui)+tap/batch",
			},
			"source_readiness": map[string]any{"level": "L2_local_source", "ready": true},
		}
		includeUI := args.IncludeUI == nil || *args.IncludeUI
		if !inspectDisabled && !s.Hidden {
			depth := "light"
			if includeUI {
				depth = "ui"
			}
			inspect, err := d.preview.Automate(ctx, s.SessionID, macpreview.Automation{Depth: depth, MaxElements: args.MaxElements})
			if err != nil {
				out["inspect_error"] = err.Error()
			} else {
				out["inspect"] = inspect
			}
		} else if inspectDisabled {
			out["inspect_disabled"] = true
		}
		if !analysisDisabled {
			b, dir, err := d.resolveAnalysisTarget(s.SessionID, "", "")
			if err == nil {
				out["project_id"] = b.id
				maxEndpoints := args.MaxEndpoints
				if maxEndpoints <= 0 {
					maxEndpoints = 40
				}
				if maxEndpoints > 200 {
					maxEndpoints = 200
				}
				includePageMap := args.IncludePageMap == nil || *args.IncludePageMap
				if analyzed, err := macpreview.AnalyzeProject(dir, maxEndpoints, 0, includePageMap); err == nil {
					if includePageMap {
						out["page_map"] = analyzed["page_map"]
						out["page_map_count"] = analyzed["page_map_count"]
					}
					out["api_surface"] = map[string]any{
						"scanned_files":         analyzed["scanned_files"],
						"request_urls_total":    analyzed["request_urls_total"],
						"wx_api_urls_total":     analyzed["wx_api_urls_total"],
						"cloud_functions_total": analyzed["cloud_functions_total"],
						"request_urls":          analyzed["request_urls"],
						"wx_api_urls":           analyzed["wx_api_urls"],
						"cloud_functions":       analyzed["cloud_functions"],
						"related_appids":        analyzed["related_appids"],
						"grade":                 "candidate",
					}
				}
			}
		}
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "applet.trace",
		Description: "查看、导出或清空当前本地预览会话的操作轨迹（记录启动、跳转、显隐与自动化动作的路由变化）。",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args localTrace) (*mcp.CallToolResult, map[string]any, error) {
		action := strings.ToLower(strings.TrimSpace(args.Action))
		if action == "" {
			action = "list"
		}
		switch action {
		case "clear":
			if err := d.preview.ClearTrace(args.ID); err != nil {
				return nil, nil, err
			}
			s := d.preview.Status()
			return nil, map[string]any{"ok": true, "mode": "local_preview", "session_id": s.SessionID, "cleared": true}, nil
		case "list", "export":
			entries, s, err := d.preview.Trace(args.ID, args.Limit)
			if err != nil {
				return nil, nil, err
			}
			if entries == nil {
				entries = []macpreview.TraceEntry{}
			}
			out := map[string]any{
				"ok":         true,
				"mode":       "local_preview",
				"session_id": s.SessionID,
				"appid":      s.AppID,
				"count":      len(entries),
				"entries":    entries,
			}
			if action == "export" {
				out["format"] = "json"
				out["exported_at"] = time.Now().UTC().Format(time.RFC3339)
			}
			return nil, out, nil
		default:
			return nil, nil, errors.New("action 仅支持 list、export 或 clear")
		}
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "console.list",
		Description: "读取当前本地预览会话中页面输出的 console.log/info/warn/error 记录（最多保留最近 100 条）。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localConsoleList) (*mcp.CallToolResult, map[string]any, error) {
		level := strings.ToLower(strings.TrimSpace(args.Level))
		if level != "" && !slices.Contains([]string{"all", "log", "info", "warn", "error"}, level) {
			return nil, nil, errors.New("level 仅支持 all、log、info、warn 或 error")
		}
		out, err := d.preview.Automate(ctx, args.ID, macpreview.Automation{Query: "console", Filter: level, Limit: args.Limit})
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "wxapi.list",
		Description: "读取当前本地预览会话中页面调用的 wx.* API 记录（含导航、Storage、Toast/Modal、系统信息及沙盒拦截的网络/云函数调用，不含存储值）。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localWxAPIList) (*mcp.CallToolResult, map[string]any, error) {
		out, err := d.preview.Automate(ctx, args.ID, macpreview.Automation{Query: "wxapi", Filter: strings.TrimSpace(args.API), Limit: args.Limit})
		return nil, out, err
	})

	if !slices.Contains(disabled, "unpack_wxapkg") {
		mcp.AddTool(server, &mcp.Tool{
			Name:        "unpack_wxapkg",
			Description: "在受控沙箱目录（工作台线上拉包的最新 release-*/original_wxapkg/<appid>/wxapkg、downloads/<appid> 或已共享本地项目）内解密解包 .wxapkg（支持主包+分包合并、app-service.js 模块拆分与轻量格式化），并返回只读 project_id 供 extract_api_surface 与 scan.run 直接审计。拒绝任意外部路径。",
		}, func(_ context.Context, _ *mcp.CallToolRequest, args localUnpackWxapkg) (*mcp.CallToolResult, map[string]any, error) {
			out, err := d.unpackControlledWxapkg(args)
			return nil, out, err
		})
	}
}

// findControlledDownloadDir locates the newest confined wxapkg download folder
// for appID inside workspace/release-*/original_wxapkg/<appID>/wxapkg or
// workspace/downloads/<appID>.
func findControlledDownloadDir(baseHome, appID string) string {
	ws := filepath.Join(baseHome, "workspace")
	bestDir := ""
	var bestMod time.Time
	if entries, err := os.ReadDir(ws); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() || !strings.HasPrefix(ent.Name(), "release-") {
				continue
			}
			cand := filepath.Join(ws, ent.Name(), "original_wxapkg", appID, "wxapkg")
			fi, err := os.Stat(cand)
			if err != nil || !fi.IsDir() {
				continue
			}
			if bestDir == "" || fi.ModTime().After(bestMod) {
				bestDir = cand
				bestMod = fi.ModTime()
			}
		}
	}
	if bestDir != "" {
		return bestDir
	}
	return filepath.Join(ws, "downloads", appID)
}

// UnpackLatestOnlineRelease is a desktop Wails binding that unpacks the most
// recently downloaded online release packages (main + subpackages) directly
// into the Static Analysis target.
func (d *MacDesktop) UnpackLatestOnlineRelease() (macpreview.UnpackResult, error) {
	panel := d.OnlineStatus()
	folder := strings.TrimSpace(panel.Folder)
	appID := strings.TrimSpace(panel.AppID)
	if folder == "" {
		baseHome := d.accounts.home
		if baseHome == "" && d.dataDir != "" {
			baseHome = filepath.Join(d.dataDir, "mac-login")
		}
		if baseHome != "" && app.AppID.MatchString(appID) {
			folder = findControlledDownloadDir(baseHome, appID)
		}
	}
	if folder == "" {
		return macpreview.UnpackResult{}, errors.New("当前没有可解包的线上下载目录，请先执行「线上拉包」")
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return macpreview.UnpackResult{}, errors.New("无法打开下载目录")
	}
	defer root.Close()
	realFolder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return macpreview.UnpackResult{}, errors.New("无法解析下载目录")
	}
	var files []string
	_ = fs.WalkDir(root.FS(), ".", func(rel string, ent fs.DirEntry, walkErr error) error {
		if walkErr != nil || ent.IsDir() || !ent.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(rel), ".wxapkg") && len(files) < 32 {
			files = append(files, filepath.Join(realFolder, filepath.FromSlash(rel)))
		}
		return nil
	})
	slices.Sort(files)
	if len(files) == 0 {
		return macpreview.UnpackResult{}, errors.New("下载目录中未找到 .wxapkg 文件")
	}
	baseOut := d.outDir
	if baseOut == "" && d.dataDir != "" {
		baseOut = filepath.Join(d.dataDir, "out")
	}
	if baseOut == "" {
		return macpreview.UnpackResult{}, errors.New("未配置输出目录")
	}
	tag := appID
	if tag == "" {
		tag = "release"
	}
	outDir := filepath.Join(baseOut, "wxapkg", tag+"-"+time.Now().Format("20060102-150405"))
	res, err := macpreview.UnpackWxapkgFiles(files, appID, outDir, true)
	if err != nil {
		return macpreview.UnpackResult{}, err
	}
	d.mu.Lock()
	d.unpackedDir = res.OutDir
	d.mu.Unlock()
	d.backend.logf("已一键解包线上拉包 · %d 个包 · %d 个文件", len(files), res.FileCount)
	return res, nil
}

func (d *MacDesktop) unpackControlledWxapkg(args localUnpackWxapkg) (map[string]any, error) {
	formatCode := args.FormatCode == nil || *args.FormatCode
	appID := strings.TrimSpace(args.AppID)
	projectID := strings.TrimSpace(args.ProjectID)
	relPath := strings.TrimSpace(args.RelativePath)
	if relPath != "" {
		relPath = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(relPath)), "/")
		if !fs.ValidPath(relPath) || strings.HasPrefix(relPath, "../") || strings.Contains(relPath, "..") || !strings.HasSuffix(strings.ToLower(relPath), ".wxapkg") {
			return nil, errors.New("relative_path 必须是受控目录内的 .wxapkg 相对路径")
		}
	}

	var rootDir string
	if projectID != "" {
		d.mu.Lock()
		b, _, err := d.resolveProject("", projectID)
		d.mu.Unlock()
		if err != nil || b.dir == "" {
			return nil, errors.New("未找到匹配的已共享本地项目，无法解包")
		}
		rootDir = b.dir
	} else {
		if !app.AppID.MatchString(appID) {
			return nil, errors.New("请提供 wx 开头的 18 位 appid，或指定已共享项目的 project_id")
		}
		baseHome := d.accounts.home
		if baseHome == "" && d.dataDir != "" {
			baseHome = filepath.Join(d.dataDir, "mac-login")
		}
		if baseHome == "" {
			return nil, errors.New("未配置工作台下载目录")
		}
		rootDir = findControlledDownloadDir(baseHome, appID)
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, errors.New("未找到受控 .wxapkg 目录，请先在「线上联调」拉包或共享对应项目目录")
	}
	defer root.Close()

	realRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return nil, errors.New("无法解析受控目录路径")
	}

	var files []string
	if relPath != "" {
		fi, err := root.Stat(relPath)
		if err != nil || !fi.Mode().IsRegular() {
			return nil, errors.New("受控目录内不存在指定的 .wxapkg 文件")
		}
		files = []string{filepath.Join(realRoot, filepath.FromSlash(relPath))}
	} else {
		err := fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() || !strings.HasSuffix(strings.ToLower(rel), ".wxapkg") {
				return nil
			}
			if len(files) >= 32 {
				return nil
			}
			files = append(files, filepath.Join(realRoot, filepath.FromSlash(rel)))
			return nil
		})
		if err != nil {
			return nil, err
		}
		slices.Sort(files)
	}
	if len(files) == 0 {
		return nil, errors.New("受控目录内未发现 .wxapkg 文件")
	}

	baseOut := d.dataDir
	if baseOut == "" {
		baseOut = d.outDir
	}
	if baseOut == "" && d.cfg != nil && d.cfg.Path != "" {
		baseOut = filepath.Dir(d.cfg.Path)
	}
	if baseOut == "" {
		return nil, errors.New("未配置工作台数据目录")
	}
	tag := appID
	if tag == "" {
		tag = "pkg"
	}
	unpackedID := "unpacked-" + rand.Text()
	outDir := filepath.Join(baseOut, "mac-unpacked", tag+"-"+time.Now().Format("20060102-150405")+"-"+unpackedID[:min(12, len(unpackedID))])
	res, err := macpreview.UnpackWxapkgFiles(files, appID, outDir, formatCode)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	if d.library.unpacked == nil {
		d.library.unpacked = map[string]string{}
	}
	if len(d.library.unpacked) >= 32 {
		d.library.unpacked = map[string]string{}
	}
	d.library.unpacked[unpackedID] = res.OutDir
	d.mu.Unlock()

	d.backend.logf("MCP 受控解包 · %d 个包 · %d 个文件", len(files), res.FileCount)
	return map[string]any{
		"ok":             true,
		"project_id":     unpackedID,
		"appid":          res.AppID,
		"packages_count": len(files),
		"file_count":     res.FileCount,
		"split_modules":  res.SplitModules,
		"total_bytes":    res.TotalBytes,
		"encrypted":      res.Encrypted,
		"formatted":      formatCode,
		"has_app_json":   res.HasAppJSON,
		"has_app_config": res.HasConfig,
		"next_hint":      "可将返回的 project_id 直接传给 extract_api_surface 或 scan.run 进行静态审计",
	}, nil
}
