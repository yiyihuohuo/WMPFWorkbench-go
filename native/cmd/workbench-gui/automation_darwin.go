package main

import (
	"context"
	"errors"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/macpreview"
)

type localInspect struct {
	localSession
	Depth       string `json:"depth,omitempty" jsonschema:"light（默认）、ui 或 full。后两种含可见控件。"`
	MaxElements int    `json:"max_elements,omitempty" jsonschema:"返回 1 至 150 个可见元素，默认 60。"`
}
type localAct struct {
	localSession
	macpreview.Step
	After string `json:"after,omitempty" jsonschema:"none（默认）、light、ui 或 full。"`
}
type localBatch struct {
	localSession
	Steps       []macpreview.Step `json:"steps"`
	StopOnError *bool             `json:"stop_on_error,omitempty" jsonschema:"默认在首个失败步骤后停止。"`
	After       string            `json:"after,omitempty" jsonschema:"light（默认）、none、ui 或 full。"`
}

func (d *MacDesktop) addAutomationTools(server *mcp.Server, disabled []string) {
	inspectDisabled := slices.Contains(disabled, "applet.inspect")
	if !inspectDisabled {
		mcp.AddTool(server, &mcp.Tool{Name: "applet.inspect", Description: "查看当前可见的本地预览页面栈、数值和布尔数据摘要。depth=ui 可获取可见文字和按钮的 @eN 引用。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localInspect) (*mcp.CallToolResult, map[string]any, error) {
			out, err := d.preview.Automate(ctx, args.ID, macpreview.Automation{Depth: args.Depth, MaxElements: args.MaxElements})
			return nil, out, err
		})
	}
	if !slices.Contains(disabled, "applet.screenshot") {
		mcp.AddTool(server, &mcp.Tool{Name: "applet.screenshot", Description: "对当前可见的本地预览窗口执行原生无侵入 PNG 截图（无需系统录屏权限，不截取其他窗口），返回图像与视口尺寸元数据。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localSession) (*mcp.CallToolResult, map[string]any, error) {
			pngBytes, s, err := d.preview.Screenshot(ctx, args.ID)
			if err != nil {
				return nil, nil, err
			}
			meta := map[string]any{
				"ok": true, "mode": "local_preview", "session_id": s.SessionID,
				"appid": s.AppID, "route": s.Route, "width": s.Width, "height": s.Height,
				"mime_type": "image/png", "bytes": len(pngBytes),
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.ImageContent{Data: pngBytes, MIMEType: "image/png"},
				},
			}, meta, nil
		})
	}
	// Batch and after_inspect must honor the same tool restrictions as direct calls.
	if slices.Contains(disabled, "applet.act") {
		return
	}
	run := func(ctx context.Context, id string, a macpreview.Automation) (*mcp.CallToolResult, map[string]any, error) {
		if inspectDisabled {
			if a.Depth != "" && a.Depth != "none" {
				return nil, nil, errors.New("已禁用 applet.inspect")
			}
			a.Depth = "none"
		}
		if slices.Contains(disabled, "route.navigate") {
			for _, s := range a.Steps {
				if s.Action == "navigate" || s.Action == "back" {
					return nil, nil, errors.New("已禁用 route.navigate")
				}
			}
		}
		out, err := d.preview.Automate(ctx, id, a)
		return nil, out, err
	}
	mcp.AddTool(server, &mcp.Tool{Name: "applet.act", Description: "操作当前可见的本地预览。tap 按 ref 或 text 点击按钮，navigate 按 path 跳转，back 按 delta 返回，scroll 上下滚动。无需使用系统鼠标。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localAct) (*mcp.CallToolResult, map[string]any, error) {
		return run(ctx, args.ID, macpreview.Automation{Steps: []macpreview.Step{args.Step}, Depth: args.After})
	})
	mcp.AddTool(server, &mcp.Tool{Name: "applet.batch", Description: "在同一本地预览会话中顺序执行 1 到 20 个 applet.act 步骤，返回逐步结果及最终页面观察。"}, func(ctx context.Context, _ *mcp.CallToolRequest, args localBatch) (*mcp.CallToolResult, map[string]any, error) {
		return run(ctx, args.ID, macpreview.Automation{Steps: args.Steps, Batch: true, Continue: args.StopOnError != nil && !*args.StopOnError, Depth: args.After})
	})
}
