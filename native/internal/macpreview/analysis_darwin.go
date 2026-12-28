package macpreview

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"wmpfworkbench/internal/app"
	"wmpfworkbench/internal/dynamic"
	"wmpfworkbench/internal/source"
)

// Also used by filename detection, which should not initialize the full
// API analysis set.
var reRelatedAppID = regexp.MustCompile(`\bwx[0-9a-f]{16}\b`)

var skipBinaryExt = map[string]bool{
	".wxapkg": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".svg": true, ".ico": true, ".woff": true, ".woff2": true,
	".ttf": true, ".otf": true, ".mp3": true, ".mp4": true, ".wav": true,
	".zip": true, ".gz": true, ".tar": true, ".exe": true, ".dll": true,
	".pak": true, ".so": true, ".dylib": true, ".pdf": true,
}

type projectFile struct {
	rel  string
	text string
}

type cachedProjectFiles struct {
	dir       string
	stamp     string
	createdAt time.Time
	files     []projectFile
}

var (
	projectFilesMu     sync.Mutex
	projectFilesExpiry idleExpiry
	projectFilesCache  cachedProjectFiles

	scanRegexMu     sync.Mutex
	scanRegexExpiry idleExpiry
	scanRegexCache  = map[string]*regexp.Regexp{}
)

func touchRegexCacheLocked() {
	scanRegexExpiry.armLocked(&scanRegexMu, time.Now().Add(previewIdleTTL), func() {
		scanRegexCache = map[string]*regexp.Regexp{}
	})
}

func compileScanRegex(pattern string) (*regexp.Regexp, error) {
	scanRegexMu.Lock()
	re, ok := scanRegexCache[pattern]
	if ok {
		touchRegexCacheLocked()
	}
	scanRegexMu.Unlock()
	if ok {
		return re, nil
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	scanRegexMu.Lock()
	if len(scanRegexCache) >= 256 {
		scanRegexCache = map[string]*regexp.Regexp{}
	}
	scanRegexCache[pattern] = compiled
	touchRegexCacheLocked()
	scanRegexMu.Unlock()
	return compiled, nil
}

func projectSnapshotStamp(dir string, root *os.Root) string {
	var b strings.Builder
	if fi, err := os.Stat(dir); err == nil {
		b.WriteString(fi.ModTime().UTC().Format(time.RFC3339Nano))
	}
	for _, name := range []string{"project.config.json", "app.json", "app-config.json"} {
		if fi, err := root.Stat(name); err == nil {
			b.WriteByte('|')
			b.WriteString(name)
			b.WriteByte(':')
			b.WriteString(fi.ModTime().UTC().Format(time.RFC3339Nano))
		}
	}
	return b.String()
}

func walkProjectTextCached(dir string, root *os.Root) ([]projectFile, error) {
	const snapshotTTL = 10 * time.Second
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		realDir = filepath.Clean(dir)
	}
	stamp := projectSnapshotStamp(realDir, root)
	now := time.Now()
	projectFilesMu.Lock()
	if projectFilesCache.dir == realDir &&
		projectFilesCache.stamp == stamp &&
		now.Sub(projectFilesCache.createdAt) >= 0 &&
		now.Sub(projectFilesCache.createdAt) < snapshotTTL {
		files := projectFilesCache.files
		projectFilesMu.Unlock()
		return files, nil
	}
	projectFilesMu.Unlock()

	files, err := walkProjectText(root)
	if err != nil {
		return nil, err
	}
	projectFilesMu.Lock()
	// Do not replace a newer snapshot if two scans finish out of order.
	if now.After(projectFilesCache.createdAt) && time.Since(now) < snapshotTTL {
		projectFilesCache = cachedProjectFiles{
			dir:       realDir,
			stamp:     stamp,
			createdAt: now,
			files:     files,
		}
		// Hits must not extend the freshness window for source files.
		projectFilesExpiry.armLocked(&projectFilesMu, now.Add(snapshotTTL), func() {
			projectFilesCache = cachedProjectFiles{}
		})
	}
	projectFilesMu.Unlock()
	return files, nil
}

// walkProjectText reads bounded UTF-8/text files strictly inside the confined
// *os.Root. Symlinks, binary files, node_modules and .git are never read.
func walkProjectText(root *os.Root) ([]projectFile, error) {
	const (
		maxFileBytes  = 1 << 20
		maxTotalBytes = 8 << 20
		maxFiles      = 1000
	)
	var files []projectFile
	remaining := maxTotalBytes
	err := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if rel != "." && (name == ".git" || name == "node_modules" || strings.HasPrefix(name, ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || len(files) >= maxFiles || remaining <= 0 {
			return nil
		}
		if skipBinaryExt[strings.ToLower(filepath.Ext(rel))] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 || info.Size() > maxFileBytes {
			return nil
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		f.Close()
		if err != nil || len(raw) == 0 || len(raw) > maxFileBytes {
			return nil
		}
		head := raw
		if len(head) > 2048 {
			head = head[:2048]
		}
		if !app.Textish(head) {
			return nil
		}
		remaining -= len(raw)
		if remaining < 0 {
			return nil
		}
		files = append(files, projectFile{rel: filepath.ToSlash(rel), text: string(raw)})
		return nil
	})
	return files, err
}

type apiCandidate struct {
	count     int
	sources   map[string]bool
	api, note string
}

func loadAnalysisManifest(root *os.Root) (appManifest, error) {
	if raw, err := readSource(root, "app.json"); err == nil {
		return parseManifest(raw)
	}
	// Support unpacked compiled .wxapkg archives containing app-config.json.
	raw, err := readSource(root, "app-config.json")
	if err != nil {
		return appManifest{}, errors.New("请选择含 app.json 或解包后含 app-config.json 的小程序目录")
	}
	var cfg struct {
		Pages         []string `json:"pages"`
		EntryPagePath string   `json:"entryPagePath"`
		Global        struct {
			Window struct {
				NavigationBarTitleText string `json:"navigationBarTitleText"`
			} `json:"window"`
		} `json:"global"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return appManifest{}, errors.New("app-config.json 解析失败")
	}
	var manifest appManifest
	manifest.Window.NavigationBarTitleText = cfg.Global.Window.NavigationBarTitleText
	for _, p := range cfg.Pages {
		p = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(p), "/"), ".html")
		if validRoute(p) {
			manifest.Pages = append(manifest.Pages, p)
		}
	}
	manifest.EntryPagePath = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(cfg.EntryPagePath), "/"), ".html")
	if manifest.EntryPagePath == "" && len(manifest.Pages) > 0 {
		manifest.EntryPagePath = manifest.Pages[0]
	}
	return manifest, nil
}

// AnalyzeProject extracts static API URLs, wx network calls, cloud functions,
// related AppIDs and an optional route->handlers->APIs page map from a confined
// local mini-program source tree or unpacked wxapkg directory.
func AnalyzeProject(dir string, limit, offset int, includePageMap bool) (map[string]any, error) {
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 200 || offset < 0 {
		return nil, errors.New("limit 应为 1–200，offset 应 ≥ 0")
	}
	root, cfg, err := openSourceRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	manifest, err := loadAnalysisManifest(root)
	if err != nil {
		return nil, err
	}
	files, err := walkProjectTextCached(dir, root)
	if err != nil {
		return nil, err
	}
	u := map[string]*apiCandidate{}
	w := map[string]*apiCandidate{}
	c := map[string]*apiCandidate{}
	envs := map[string]bool{}
	ids := map[string]bool{}
	add := func(m map[string]*apiCandidate, key, file, api, note string) {
		r := m[key]
		if r == nil {
			r = &apiCandidate{sources: map[string]bool{}, api: api, note: note}
			m[key] = r
		}
		r.count++
		if file != "" {
			r.sources[file] = true
		}
	}
	patterns := source.SharedAPIPatterns()
	for _, f := range files {
		for _, v := range patterns.URLs.FindAllString(f.text, -1) {
			v = strings.TrimRight(v, "'\",;)\\")
			key, _, _ := strings.Cut(v, "?")
			add(u, key, f.rel, "", "")
		}
		for _, m := range patterns.CloudCall.FindAllStringSubmatch(f.text, -1) {
			add(c, m[1], f.rel, "", "")
		}
		for _, m := range patterns.WeakCloud.FindAllStringSubmatch(f.text, -1) {
			add(c, m[1], f.rel, "", "weaker pattern")
		}
		for _, m := range patterns.WxRequest.FindAllStringSubmatch(f.text, -1) {
			add(w, m[2], f.rel, m[1], "")
		}
		for _, m := range patterns.CloudEnv.FindAllStringSubmatch(f.text, -1) {
			envs[m[1]] = true
		}
		for _, m := range patterns.RelatedAppID.FindAllString(f.text, -1) {
			ids[m] = true
		}
	}
	pack := func(m map[string]*apiCandidate, skip, n int) []any {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.SliceStable(keys, func(i, j int) bool {
			if m[keys[i]].count != m[keys[j]].count {
				return m[keys[i]].count > m[keys[j]].count
			}
			return keys[i] < keys[j]
		})
		start := min(skip, len(keys))
		end := min(skip+n, len(keys))
		out := make([]any, 0, end-start)
		for _, k := range keys[start:end] {
			v := m[k]
			sources := make([]string, 0, len(v.sources))
			for s := range v.sources {
				sources = append(sources, s)
			}
			slices.Sort(sources)
			row := map[string]any{"count": v.count, "sources": sources[:min(len(sources), 8)]}
			if v.api != "" {
				row["api"] = v.api
			}
			if v.note != "" {
				row["note"] = v.note
			}
			out = append(out, []any{k, row})
		}
		return out
	}
	sortedKeys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	relatedIDs := sortedKeys(ids)
	out := map[string]any{
		"ok":                    true,
		"mode":                  "local_preview",
		"appid":                 cfg.AppID,
		"name":                  projectDisplayName(dir, cfg, manifest),
		"scanned_files":         len(files),
		"request_urls_total":    len(u),
		"wx_api_urls_total":     len(w),
		"cloud_functions_total": len(c),
		"request_urls":          pack(u, offset, limit),
		"wx_api_urls":           pack(w, 0, min(limit, 80)),
		"cloud_functions":       pack(c, 0, min(limit, 80)),
		"cloud_env":             sortedKeys(envs),
		"related_appids":        relatedIDs[:min(len(relatedIDs), 40)],
		"limit":                 limit,
		"offset":                offset,
		"grade":                 "candidate",
		"grade_note":            "静态命中一律 candidate：源码里出现 URL / callFunction 名不等于接口可达；Mac 本地预览暂不提供运行期网络抓包证据。",
	}
	if includePageMap {
		pm := buildConfinedPageMap(root, manifest.Pages, 80)
		out["page_map"] = pm
		out["page_map_count"] = len(pm)
	}
	return out, nil
}

func projectDisplayName(dir string, cfg sourceConfig, manifest appManifest) string {
	if n := strings.TrimSpace(cfg.ProjectName); n != "" {
		return n
	}
	if t := strings.TrimSpace(manifest.Window.NavigationBarTitleText); t != "" {
		return t
	}
	return filepath.Base(dir)
}

func uniqueLimited(items []string, capN int) []string {
	if len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	slices.Sort(out)
	if capN > 0 && len(out) > capN {
		out = out[:capN]
	}
	return out
}

func buildConfinedPageMap(root *os.Root, pages []string, limit int) []source.PageEntry {
	routes := uniqueLimited(pages, limit)
	out := make([]source.PageEntry, 0, len(routes))
	patterns := source.SharedPagePatterns()
	for _, route := range routes {
		clean := strings.TrimLeft(route, "/")
		entry := source.PageEntry{Route: route}
		if wxml, err := readSource(root, clean+".wxml"); err == nil {
			var hs, ots []string
			for _, m := range patterns.WXMLBind.FindAllStringSubmatch(wxml, 40) {
				hs = append(hs, m[1])
			}
			for _, m := range patterns.WXMLOpenType.FindAllStringSubmatch(wxml, 10) {
				ots = append(ots, m[1])
			}
			entry.Handlers = uniqueLimited(hs, 20)
			entry.OpenTypes = uniqueLimited(ots, 8)
		}
		if js, err := readSource(root, clean+".js"); err == nil {
			var apis, clouds []string
			for _, m := range patterns.JSURLPath.FindAllStringSubmatch(js, 40) {
				u := m[1]
				if strings.HasSuffix(u, ".png") || strings.HasSuffix(u, ".jpg") || strings.HasSuffix(u, ".svg") {
					continue
				}
				apis = append(apis, u)
			}
			for _, m := range patterns.JSCloudName.FindAllStringSubmatch(js, 15) {
				clouds = append(clouds, m[1])
			}
			entry.APIs = uniqueLimited(apis, 20)
			entry.CloudFuncs = uniqueLimited(clouds, 10)
		}
		out = append(out, entry)
	}
	return out
}

type ScanFinding struct {
	Rule        string `json:"rule"`
	Severity    string `json:"severity"`
	FileDisplay string `json:"file_display"`
	Line        int    `json:"line"`
	Column      int    `json:"column"`
	Snippet     string `json:"snippet"`
	Match       string `json:"match"`
	SourceType  string `json:"source_type"`
}

type ScanSummary struct {
	High   int `json:"high"`
	Medium int `json:"medium"`
	Low    int `json:"low"`
	Info   int `json:"info"`
}

type ScanResult struct {
	AppID        string        `json:"appid"`
	Name         string        `json:"name"`
	FilesScanned int           `json:"files_scanned"`
	Count        int           `json:"count"`
	Truncated    bool          `json:"truncated,omitempty"`
	Summary      ScanSummary   `json:"summary"`
	Findings     []ScanFinding `json:"findings"`
}

func severityOrder(v string) int {
	switch v {
	case "high":
		return 0
	case "medium":
		return 1
	case "low":
		return 2
	default:
		return 3
	}
}

func needsSecretCheck(id string) bool {
	switch id {
	case "secret-assignment", "private-token-field", "bearer", "basic-auth":
		return true
	default:
		return false
	}
}

func isNoiseSecretMatch(match string) bool {
	i := strings.IndexAny(match, ":=")
	if i < 0 {
		return false
	}
	value := strings.Trim(strings.TrimSpace(match[i+1:]), `"'`)
	if len(value) < 8 {
		return true
	}
	lower := strings.ToLower(value)
	for _, prefix := range []string{"/", "./", "../", "http://", "https://", "data:", "wx.", "#", "$", "{", "[", "("} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	switch lower {
	case "null", "undefined", "true", "false", "0", "none":
		return true
	}
	return false
}

func scanSnippet(line string, start, end int) string {
	const pad = 70
	left, right := start-pad, end+pad
	if left < 0 {
		left = 0
	}
	if right > len(line) {
		right = len(line)
	}
	out := strings.TrimSpace(line[left:right])
	if left > 0 {
		out = "…" + out
	}
	if right < len(line) {
		out += "…"
	}
	return out
}

// ScanProject scans bounded text files strictly inside the project's *os.Root
// against enabled ScanRules. Returned findings contain only relative paths.
func ScanProject(dir string, rules []dynamic.ScanRule) (ScanResult, error) {
	root, cfg, err := openSourceRoot(dir)
	if err != nil {
		return ScanResult{}, err
	}
	defer root.Close()
	manifest, err := loadAnalysisManifest(root)
	if err != nil {
		return ScanResult{}, err
	}
	files, err := walkProjectTextCached(dir, root)
	if err != nil {
		return ScanResult{}, err
	}
	type compiledRule struct {
		rule dynamic.ScanRule
		re   *regexp.Regexp
	}
	compiled := make([]compiledRule, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		re, err := compileScanRegex(r.Pattern)
		if err != nil {
			continue
		}
		compiled = append(compiled, compiledRule{rule: r, re: re})
	}
	findings := []ScanFinding{}
	for _, f := range files {
		lines := strings.Split(f.text, "\n")
		for lineNo, line := range lines {
			type hit struct {
				rule, severity string
				start, end     int
				match          string
			}
			var lineHits []hit
			for _, item := range compiled {
				for _, loc := range item.re.FindAllStringIndex(line, 20) {
					match := line[loc[0]:loc[1]]
					if needsSecretCheck(item.rule.ID) && isNoiseSecretMatch(match) {
						continue
					}
					lineHits = append(lineHits, hit{
						rule: item.rule.Name, severity: item.rule.Severity,
						start: loc[0], end: loc[1], match: match,
					})
				}
			}
			sort.SliceStable(lineHits, func(i, j int) bool {
				if severityOrder(lineHits[i].severity) != severityOrder(lineHits[j].severity) {
					return severityOrder(lineHits[i].severity) < severityOrder(lineHits[j].severity)
				}
				return lineHits[i].start < lineHits[j].start
			})
			var selected []hit
			for _, cur := range lineHits {
				overlap := false
				for _, prev := range selected {
					if cur.start < prev.end && cur.end > prev.start {
						overlap = true
						break
					}
				}
				if !overlap {
					selected = append(selected, cur)
				}
			}
			for _, item := range selected {
				findings = append(findings, ScanFinding{
					Rule: item.rule, Severity: item.severity,
					FileDisplay: f.rel, Line: lineNo + 1, Column: item.start + 1,
					Snippet: scanSnippet(line, item.start, item.end),
					Match:   item.match, SourceType: "source",
				})
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if severityOrder(findings[i].Severity) != severityOrder(findings[j].Severity) {
			return severityOrder(findings[i].Severity) < severityOrder(findings[j].Severity)
		}
		if findings[i].FileDisplay != findings[j].FileDisplay {
			return findings[i].FileDisplay < findings[j].FileDisplay
		}
		return findings[i].Line < findings[j].Line
	})
	var summary ScanSummary
	for _, f := range findings {
		switch f.Severity {
		case "high":
			summary.High++
		case "medium":
			summary.Medium++
		case "low":
			summary.Low++
		default:
			summary.Info++
		}
	}
	const maxFindings = 500
	truncated := len(findings) > maxFindings
	total := len(findings)
	if truncated {
		findings = findings[:maxFindings]
	}
	return ScanResult{
		AppID:        cfg.AppID,
		Name:         projectDisplayName(dir, cfg, manifest),
		FilesScanned: len(files),
		Count:        total,
		Truncated:    truncated,
		Summary:      summary,
		Findings:     findings,
	}, nil
}

const macScanReportTemplate = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>敏感信息扫描报告</title>
<style>
:root{--bg:#f6f8f7;--panel:#fff;--text:#1f2933;--muted:#6b7280;--border:#dfe5e2;--head:#eef5f1;--high:#dc2626;--medium:#d97706;--low:#2563eb;--info:#6b7280}
@media(prefers-color-scheme:dark){:root{--bg:#1b1d21;--panel:#26292d;--text:#e5e7eb;--muted:#9ca3af;--border:#3a3e45;--head:#2e3136;--high:#f87171;--medium:#fbbf24;--low:#60a5fa;--info:#9ca3af}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:13px/1.55 -apple-system,BlinkMacSystemFont,"PingFang SC",system-ui,sans-serif}
.wrap{max-width:1180px;margin:0 auto;padding:28px 22px 40px}
h1{font-size:24px;margin:0 0 4px}.sub{color:var(--muted);margin:0 0 20px}
.summary{display:grid;grid-template-columns:repeat(5,minmax(0,1fr));gap:10px;margin-bottom:16px}
.metric{background:var(--panel);border:1px solid var(--border);border-radius:9px;padding:12px}.metric .k{font-size:11px;color:var(--muted)}.metric .v{font-size:22px;font-weight:700;margin-top:3px}
.target{background:var(--panel);border:1px solid var(--border);border-radius:9px;padding:12px 14px;margin-bottom:16px}.target div{color:var(--muted);font-size:12px;margin:2px 0}.target code{color:var(--text)}
.toolbar{display:flex;gap:8px;align-items:center;margin:0 0 10px}.toolbar input{flex:1;max-width:340px;background:var(--panel);color:var(--text);border:1px solid var(--border);border-radius:7px;padding:8px 10px}
table{width:100%;border-collapse:collapse;background:var(--panel);border:1px solid var(--border);border-radius:9px;overflow:hidden}
th,td{padding:9px 10px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}th{background:var(--head);font-size:11px;color:var(--muted);font-weight:600}
tr:last-child td{border-bottom:0}.sev{font-weight:700}.sev.high{color:var(--high)}.sev.medium{color:var(--medium)}.sev.low{color:var(--low)}.sev.info{color:var(--info)}
.file{max-width:280px;word-break:break-all}.line{white-space:nowrap;color:var(--muted)}
code{display:block;max-width:520px;white-space:pre-wrap;word-break:break-all;background:var(--head);border-radius:5px;padding:5px 7px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:11px}
button{border:1px solid var(--border);background:var(--panel);color:var(--text);border-radius:6px;padding:4px 8px;cursor:pointer}
.empty{padding:30px;text-align:center;color:var(--muted)}
</style></head><body><div class="wrap">
<h1>敏感信息扫描报告</h1><p class="sub">WMPFWorkbench macOS · 生成于 {{.Generated}}</p>
<div class="summary"><div class="metric"><div class="k">扫描文件</div><div class="v">{{.Result.FilesScanned}}</div></div><div class="metric"><div class="k">命中总数</div><div class="v">{{.Result.Count}}</div></div><div class="metric"><div class="k">高危</div><div class="v sev high">{{.Result.Summary.High}}</div></div><div class="metric"><div class="k">中危</div><div class="v sev medium">{{.Result.Summary.Medium}}</div></div><div class="metric"><div class="k">低危/提示</div><div class="v">{{.LowInfo}}</div></div></div>
<div class="target"><div>项目名称：<code>{{.Result.Name}}</code></div><div>AppID：<code>{{.Result.AppID}}</code></div></div>
<div class="toolbar"><input id="filter" placeholder="按规则、文件或代码片段筛选"><span class="sub" style="margin:0">展示 {{len .Rows}} / {{.Result.Count}} 条</span></div>
{{if .Rows}}<table id="findings"><thead><tr><th>等级</th><th>规则</th><th>文件</th><th>位置</th><th>代码上下文 / 原始匹配</th></tr></thead><tbody>
{{range .Rows}}<tr><td><span class="sev {{.Severity}}">{{.SeverityText}}</span></td><td>{{.Rule}}</td><td class="file">{{.FileDisplay}}</td><td class="line">{{.Line}}:{{.Column}}</td><td><code>{{.Snippet}}</code><div style="margin-top:5px"><button data-copy="{{.Match}}">复制原始内容</button></div></td></tr>{{end}}
</tbody></table>{{else}}<div class="empty">没有发现匹配项。</div>{{end}}
</div><script>
document.getElementById('filter')?.addEventListener('input',e=>{const q=e.target.value.toLowerCase();document.querySelectorAll('#findings tbody tr').forEach(tr=>{tr.style.display=tr.textContent.toLowerCase().includes(q)?'':'none';});});
document.querySelectorAll('[data-copy]').forEach(b=>b.addEventListener('click',()=>navigator.clipboard.writeText(b.dataset.copy)));
</script></body></html>`

var macScanReportTmpl = sync.OnceValue(func() *template.Template {
	return template.Must(template.New("mac-scan-report").Parse(macScanReportTemplate))
})

// WriteScanReport atomically writes the HTML report without embedding host paths.
func WriteScanReport(reportPath string, result ScanResult) error {
	if err := os.MkdirAll(filepath.Dir(reportPath), 0700); err != nil {
		return err
	}
	type row struct {
		ScanFinding
		SeverityText string
	}
	labels := map[string]string{"high": "高危", "medium": "中危", "low": "低危", "info": "提示"}
	rows := make([]row, 0, len(result.Findings))
	for _, f := range result.Findings {
		text := labels[f.Severity]
		if text == "" {
			text = f.Severity
		}
		rows = append(rows, row{ScanFinding: f, SeverityText: text})
	}
	tmp, err := os.CreateTemp(filepath.Dir(reportPath), ".scan-report-*.html")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	err = macScanReportTmpl().Execute(tmp, struct {
		Generated string
		Result    ScanResult
		LowInfo   int
		Rows      []row
	}{
		Generated: time.Now().Format("2006-01-02 15:04:05"),
		Result:    result,
		LowInfo:   result.Summary.Low + result.Summary.Info,
		Rows:      rows,
	})
	_ = tmp.Chmod(0600)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, reportPath)
}
