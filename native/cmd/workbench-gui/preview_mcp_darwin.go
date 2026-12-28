package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/macpreview"
)

// The launch configuration selects the local source tree. Tools cannot read
// arbitrary paths or supply executable source via request arguments.
func (d *MacDesktop) servePreview(mode string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if mode == "http" {
		endpoint, err := d.StartPreviewHTTP()
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Mac MCP", endpoint)
		select {
		case <-ctx.Done():
			return nil
		case err := <-d.http.done:
			return err
		}
	}
	server, err := d.previewServer()
	if err != nil {
		return err
	}
	return server.Run(ctx, &mcp.StdioTransport{})
}

func (d *MacDesktop) previewServer() (*mcp.Server, error) {
	manager := d.preview
	values, err := d.cfg.Read()
	if err != nil {
		return nil, err
	}
	if values["mcp_enabled"] != true {
		return nil, errors.New("配置已禁用 MCP")
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "wmpf-mac-preview", Version: appVersion}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "preview_status", Description: "读取本地预览的窗口标识、当前页面、页面栈深度、视口和点击次数。"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, macpreview.Status, error) {
		return nil, manager.Status(), nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "preview_stop", Description: "关闭本进程启动的本地预览。"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, macpreview.Status, error) {
		manager.Stop()
		return nil, manager.Status(), nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "preview_start", Description: "打开已配置的本地小程序或内置计数示例，等待原生窗口和页面就绪。"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, macpreview.Status, error) {
		s, err := d.launchPreview(ctx, "", "", "")
		return nil, s, err
	})
	d.addProjectTools(server)
	d.addWorkbenchTools(server)
	disabled := values["disabled_tools"].([]string)
	d.addAutomationTools(server, disabled)
	d.addAnalysisTools(server, disabled)
	for _, name := range disabled {
		switch name {
		case "preview_start", "launch":
			server.RemoveTools("preview_start", "launch")
		case "preview_stop", "close_runtime":
			server.RemoveTools("preview_stop", "close_runtime")
		case "preview_status", "runtime_status":
			server.RemoveTools("preview_status", "runtime_status")
		default:
			server.RemoveTools(name)
		}
	}
	return server, nil
}

func (d *MacDesktop) launchPreview(ctx context.Context, appid, path, projectID string) (macpreview.Status, error) {
	id, err := d.beginPreview(appid, path, projectID)
	if err != nil {
		return macpreview.Status{}, err
	}
	timer := time.NewTicker(80 * time.Millisecond)
	defer timer.Stop()
	for {
		s := d.preview.Status()
		switch {
		case s.SessionID != id:
			return macpreview.Status{}, errors.New("预览已关闭")
		case s.Ready:
			return s, nil
		case s.Error != "":
			return s, errors.New(s.Error)
		case !s.Running:
			return s, errors.New("预览已关闭")
		}
		select {
		case <-ctx.Done():
			_ = d.preview.CloseSession(id)
			return macpreview.Status{}, ctx.Err()
		case <-timer.C:
		}
	}
}
