package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/macpreview"
)

func TestMacPreviewAutomationRestrictions(t *testing.T) {
	for _, disabled := range []string{"applet.act", "applet.inspect", "route.navigate"} {
		t.Run(disabled, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			d := &MacDesktop{preview: macpreview.New(dir, dir), cfg: config.New(filepath.Join(dir, "config.json"))}
			if _, err := d.cfg.Update(ctx, map[string]any{"disabled_tools": []string{disabled}}); err != nil {
				t.Fatal(err)
			}
			srv, err := d.previewServer()
			if err != nil {
				t.Fatal(err)
			}
			a, b := mcp.NewInMemoryTransports()
			sc, err := srv.Connect(ctx, a, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer sc.Close()
			c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			cs, err := c.Connect(ctx, b, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			tools, err := cs.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools.Tools {
				if tool.Name == disabled || disabled == "applet.act" && tool.Name == "applet.batch" {
					t.Fatalf("tool left enabled %s", tool.Name)
				}
			}
			if disabled == "applet.act" {
				return
			}
			args := map[string]any{"action": "back"}
			if disabled == "applet.inspect" {
				args["after"] = "ui"
			}
			result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "applet.act", Arguments: args})
			if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, disabled) {
				t.Fatal(err, result)
			}
		})
	}
}
