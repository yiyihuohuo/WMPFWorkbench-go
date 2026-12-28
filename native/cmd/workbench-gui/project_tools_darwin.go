package main

import (
	"context"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"wmpfworkbench/internal/macpreview"
)

type projectSearch struct {
	Keyword         string `json:"keyword"`
	Limit           *int   `json:"limit,omitempty"`
	Source          string `json:"source,omitempty" jsonschema:"搜索来源：offline 或 local（本地项目，默认）、yyb 或 online（应用宝在线搜索）、wechat（微信同源搜索，需本机安装 wx-search，缺失时报错不回退）。"`
	IncludeUnlisted bool   `json:"include_unlisted,omitempty"`
}
type projectLookup struct {
	AppID     string `json:"appid,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

func projectItem(b bookmark, m macpreview.Metadata) map[string]any {
	return map[string]any{"project_id": b.id, "appid": m.AppID, "name": m.Name, "title": m.Title, "page_count": m.PageCount, "entry_page": m.Entry, "kind": "mini_program", "built_in": b.dir == "", "sources": []string{"local_preview"}}
}

func (d *MacDesktop) searchProjects(q projectSearch) (map[string]any, error) {
	if q.Source != "" && q.Source != "offline" && q.Source != "local" {
		return nil, errors.New("Mac 版仅支持本地项目搜索，请使用 offline")
	}
	limit := 30
	if q.Limit != nil {
		limit = *q.Limit
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("limit 需要在 1 到 100 之间")
	}
	keyword := strings.ToLower(strings.TrimSpace(q.Keyword))
	d.mu.Lock()
	permitted := append([]bookmark(nil), d.permittedProjects()...)
	selectedDir := d.project
	d.mu.Unlock()
	items := []map[string]any{}
	unavailable := 0
	for _, b := range permitted {
		m, err := d.metadata(b)
		if err != nil {
			unavailable++
			continue
		}
		if !strings.Contains(strings.ToLower(m.Name+"\n"+m.AppID+"\n"+m.Title), keyword) {
			continue
		}
		item := projectItem(b, m)
		item["selected"] = b.dir == selectedDir
		items = append(items, item)
		if len(items) == limit {
			break
		}
	}
	grade := "candidate"
	if len(items) > 0 {
		grade = "confirmed"
	}
	return map[string]any{"source": "offline", "keyword": q.Keyword, "hits": len(items), "items": items, "unavailable": unavailable, "grade": grade}, nil
}

// Caller holds d.mu until launch begins, so revoking a share cannot race
// resolution. An explicit project_id must match, even if the AppID is shared.
func (d *MacDesktop) resolveProject(appid, id string) (bookmark, macpreview.Metadata, error) {
	var chosen bookmark
	var info macpreview.Metadata
	for _, b := range d.permittedProjects() {
		if id != "" && id != b.id {
			continue
		}
		m, err := d.metadata(b)
		if err != nil || (appid != "" && m.AppID != appid) {
			continue
		}
		if id != "" || b.dir == d.project {
			return b, m, nil
		}
		if chosen.id != "" {
			return bookmark{}, info, errors.New("多个项目使用相同 AppID，请指定搜索结果中的 project_id")
		}
		chosen, info = b, m
	}
	if chosen.id == "" {
		return bookmark{}, info, errors.New("没有匹配的可用本地项目，请检查 AppID、项目标识和共享状态")
	}
	return chosen, info, nil
}

func (d *MacDesktop) addProjectTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{Name: "search_mini_programs", Description: "搜索微信小程序或本地项目，返回 AppID 供线上联调或本地预览使用。source: offline/local（默认，当前及已共享本地项目）、yyb/online（应用宝在线搜索，10 分钟缓存）、wechat（微信同源搜索，需本机安装 wx-search，缺失则报错不回退）。"}, func(ctx context.Context, _ *mcp.CallToolRequest, q projectSearch) (*mcp.CallToolResult, map[string]any, error) {
		switch strings.ToLower(strings.TrimSpace(q.Source)) {
		case "", "offline", "local":
			out, err := d.searchProjects(q)
			return nil, out, err
		case "yyb", "online", "wechat":
			limit := 30
			if q.Limit != nil {
				limit = *q.Limit
			}
			out, err := d.searchOnline(ctx, q.Keyword, q.Source, limit)
			return nil, out, err
		default:
			return nil, nil, errors.New("不支持的搜索来源，请使用 offline、yyb 或 wechat")
		}
	})
	mcp.AddTool(server, &mcp.Tool{Name: "get_app_detail", Description: "查看本地项目名称、AppID、入口和页面数。省略参数时查看运行中或当前选中的项目。"}, func(_ context.Context, _ *mcp.CallToolRequest, q projectLookup) (*mcp.CallToolResult, map[string]any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if q.AppID == "" && q.ProjectID == "" && d.preview.Status().Running {
			q.ProjectID = d.library.runningID
		}
		b, m, err := d.resolveProject(q.AppID, q.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		item := projectItem(b, m)
		item["app_name"] = m.Name
		item["display_appid"] = m.AppID
		item["package_source"] = "local_preview"
		return nil, item, nil
	})
}
