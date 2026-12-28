package main

import (
	"context"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/macpreview"
)

type localSession struct {
	ID string `json:"session_id,omitempty"`
}
type localLaunch struct {
	ProjectID string `json:"project_id,omitempty" jsonschema:"搜索结果中的本地项目标识，用于区分相同 AppID 的项目。"`
	AppID     string `json:"appid" jsonschema:"本地项目的 AppID。内置示例为 touristappid。"`
	Path      string `json:"path,omitempty"`
	WaitReady bool   `json:"wait_ready,omitempty" jsonschema:"Mac 本地预览始终等待页面就绪。"`
	Hide      bool   `json:"hide_window,omitempty"`
}
type localStatus struct {
	IncludeDiagnostics bool `json:"include_diagnostics,omitempty"`
	IncludeProcesses   bool `json:"include_processes,omitempty"`
}
type localVisibility struct {
	localSession
	Hide bool `json:"hide"`
}
type localNavigate struct {
	localSession
	Path   string `json:"path"`
	Method string `json:"method,omitempty" jsonschema:"支持 reLaunch（默认）、navigateTo、redirectTo、switchTab。"`
}
type localClose struct {
	localSession
	All bool `json:"all,omitempty"`
}

func sessionInfo(s macpreview.Status) map[string]any {
	state := "starting"
	if s.Ready {
		state = "ready"
	}
	return map[string]any{
		"ok": true, "mode": "local_preview", "session_id": s.SessionID, "appid": s.AppID, "active_appid": s.AppID,
		"engine": s.Engine, "fallback": s.Fallback, "state": state, "path": s.Route, "depth": s.Depth, "widget_id": s.WidgetID, "host_architecture": s.HostArchitecture,
		"visible": s.Ready && !s.Hidden, "hide_window": s.Hidden,
	}
}

// Match the Workbench tool names for the supported local operations. The
// launch target is always the desktop selection or the configured source tree.
func (d *MacDesktop) addWorkbenchTools(server *mcp.Server) {
	manager := d.preview
	mcp.AddTool(server, &mcp.Tool{Name: "login_status", Description: "查询当前预览沙盒的 SDK 登录状态快照与账号服务运行概况。不会泄露账号凭据或发起扫码。"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
		login := manager.LoginState()
		state := "unknown"
		switch login {
		case "logged_in":
			state = "valid"
		case "manual", "auto_required":
			state = "none"
		}
		d.accounts.mu.Lock()
		svcRunning := d.accounts.client != nil
		d.accounts.mu.Unlock()
		return nil, map[string]any{
			"ok": state != "unknown", "complete": state != "unknown", "state": state, "mode": "local_preview",
			"sandbox_status": login, "valid": state == "valid", "online": state == "valid",
			"accounts": []any{}, "has_saved_account": d.HasSavedAccount(),
			"login_service": map[string]bool{"running": svcRunning, "healthy": svcRunning},
		}, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "runtime_status", Description: "读取本机预览组件可用性、当前本地预览会话、热宿主与线上任务概况。进程只包含本工作台的宿主。"}, func(_ context.Context, _ *mcp.CallToolRequest, args localStatus) (*mcp.CallToolResult, map[string]any, error) {
		s := manager.Status()
		warm := manager.WarmStatus()
		online := d.OnlineStatus()
		d.accounts.mu.Lock()
		svcRunning := d.accounts.client != nil
		d.accounts.mu.Unlock()
		sessions := []map[string]any{}
		out := map[string]any{
			"mode": "local_preview", "architecture": d.Architecture(),
			"engine_preference": manager.EnginePreference(), "runtime_available": manager.CheckRuntime() == nil,
			"warm_host":               warm,
			"online_busy":             online.Busy,
			"account_service_running": svcRunning,
		}
		if s.Running {
			sessions = append(sessions, sessionInfo(s))
			out["active_session_id"] = s.SessionID
			out["active_appid"] = s.AppID
		}
		out["sessions"] = sessions
		if args.IncludeDiagnostics {
			out["diagnostics"] = s
		}
		if args.IncludeProcesses {
			processes := []map[string]any{}
			if s.HostPID != 0 {
				name := "PreviewHost"
				if s.Engine == "webkit" {
					name = "WebKitHost"
				}
				processes = append(processes, map[string]any{"pid": s.HostPID, "name": name})
			}
			out["processes"] = processes
		}
		return nil, out, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "launch", Description: "启动当前或明确共享的本地项目，可指定入口页和查询参数。同一 AppID 默认优先当前项目，建议携带 project_id。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localLaunch) (*mcp.CallToolResult, map[string]any, error) {
		if strings.TrimSpace(args.AppID) == "" {
			return nil, nil, errors.New("请提供本地项目的 AppID")
		}
		s, err := d.launchPreview(ctx, args.AppID, args.Path, args.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		if args.Hide {
			hidden, err := manager.SetHidden(ctx, s.SessionID, true)
			if err != nil {
				_ = manager.CloseSession(s.SessionID)
				return nil, nil, err
			}
			s = hidden
		}
		return nil, sessionInfo(s), nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "close_runtime", Description: "关闭本工作台的本地预览，等待宿主退出。"}, func(_ context.Context, _ *mcp.CallToolRequest, args localClose) (*mcp.CallToolResult, map[string]any, error) {
		if args.All && args.ID != "" {
			return nil, nil, errors.New("不能同时指定 all 和 session_id")
		}
		s := manager.Status()
		if args.ID != "" && args.ID != s.SessionID {
			return nil, nil, errors.New("指定的会话已结束")
		}
		count := 0
		if s.Running {
			if err := manager.CloseSession(s.SessionID); err != nil {
				return nil, nil, err
			}
			count++
		}
		return nil, map[string]any{"ok": true, "session_id": s.SessionID, "closed_count": count}, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "set_window_visibility", Description: "隐藏或恢复本地预览的 NSWindow，保留页面状态。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localVisibility) (*mcp.CallToolResult, map[string]any, error) {
		s, err := manager.SetHidden(ctx, args.ID, args.Hide)
		if err != nil {
			return nil, nil, err
		}
		return nil, sessionInfo(s), nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "route.list", Description: "读取当前本地会话已编译的页面清单。"}, func(_ context.Context, _ *mcp.CallToolRequest, args localSession) (*mcp.CallToolResult, map[string]any, error) {
		s := manager.Status()
		if args.ID != "" && args.ID != s.SessionID {
			return nil, nil, errors.New("指定的会话已结束")
		}
		paths, err := manager.Routes(s.SessionID)
		if err != nil {
			return nil, nil, err
		}
		routes := make([]map[string]any, 0, len(paths))
		for _, route := range paths {
			path := route.Path
			category, _, ok := strings.Cut(path, "/")
			if !ok {
				category = "根目录"
			}
			routes = append(routes, map[string]any{"path": path, "category": category, "tab": route.Tab, "current": s.Route == path})
		}
		return nil, map[string]any{"ok": true, "session_id": s.SessionID, "routes": routes, "count": len(routes)}, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "route.navigate", Description: "跳转到当前本地项目声明的页面。等待新的页面已就绪再返回。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localNavigate) (*mcp.CallToolResult, map[string]any, error) {
		s, err := manager.Navigate(ctx, args.ID, args.Path, args.Method)
		if err != nil {
			return nil, nil, err
		}
		return nil, sessionInfo(s), nil
	})
}
