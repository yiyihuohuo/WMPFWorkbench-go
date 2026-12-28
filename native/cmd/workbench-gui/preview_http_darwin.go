package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/portconflict"
)

type previewHTTP struct {
	server   *http.Server
	endpoint string
	token    string
	done     chan error
}

// Only enabled by the desktop switch or an explicit -mcp http invocation.
// No browser-origin requests or external interfaces are required.
func (d *MacDesktop) StartPreviewHTTP() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.http != nil {
		return d.http.endpoint, nil
	}
	server, err := d.previewServer()
	if err != nil {
		return "", err
	}
	values, err := d.cfg.Read()
	if err != nil {
		return "", err
	}
	port := d.port
	if port == 0 {
		port = config.Int(values, "mcp_port")
	}
	if port < 1 || port > 65535 {
		return "", errors.New("MCP 端口无效")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		return "", fmt.Errorf("无法启动本地 MCP 服务 · %w", portconflict.Describe(addr, err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	token, err := d.cfg.EnsureToken(ctx, "mcp_token")
	if err != nil || token == "" {
		listener.Close()
		return "", errors.New("无法读取或创建 MCP 访问令牌")
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	check := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	h := &previewHTTP{
		server:   &http.Server{Handler: check, ReadHeaderTimeout: 5 * time.Second},
		endpoint: "http://" + addr + "/mcp", token: token, done: make(chan error, 1),
	}
	d.http = h
	go func() {
		err := h.server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		d.mu.Lock()
		if d.http == h {
			d.http = nil
		}
		d.mu.Unlock()
		h.done <- err
	}()
	d.backend.logf("本地 MCP 已打开 · %s", h.endpoint)
	return h.endpoint, nil
}

func (d *MacDesktop) StopPreviewHTTP() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h := d.http; h != nil {
		d.http = nil
		h.server.Close()
		d.backend.logf("已停止本地 MCP 服务")
	}
}

func (d *MacDesktop) PreviewEndpoint() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.http == nil {
		return ""
	}
	return d.http.endpoint
}

func (d *MacDesktop) previewConfig(kind string) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var entry map[string]any
	switch kind {
	case "http":
		if d.http == nil {
			return nil, errors.New("请先启动本地 MCP 服务")
		}
		entry = map[string]any{
			"type": "streamable-http", "url": d.http.endpoint,
			"headers": map[string]string{"Authorization": "Bearer " + d.http.token},
		}
	case "stdio":
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		entry = map[string]any{
			"type": "stdio", "command": exe,
			"args": []string{"-mcp", "stdio", "-config", d.cfg.Path, "-runtime", d.preview.RuntimeDir()},
			"env":  map[string]string{"WMPF_PREVIEW_PROJECT": d.project, "WMPF_PREVIEW_PROJECTS": "", "WMPF_PREVIEW_ENGINE": d.preview.EnginePreference()},
		}
	default:
		return nil, errors.New("不支持的 MCP 连接方式")
	}
	return json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"wmpf-mac": entry}}, "", "  ")
}

// Do not pass the token to the frontend or log the client configuration.
func (d *MacDesktop) CopyPreviewConfig(kind string) error {
	raw, err := d.previewConfig(kind)
	if err != nil {
		return err
	}
	return runtime.ClipboardSetText(d.backend.ctx, string(raw))
}
