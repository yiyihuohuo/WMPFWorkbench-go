package macpreview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type page struct {
	Route, Script, Style string
	Template             string `json:"-"`
	Config               componentConfig
}

type tabBar struct {
	List                                  []struct{ PagePath, Text string }
	Color, SelectedColor, BackgroundColor string
	Custom                                bool
}

type project struct {
	Components           []page
	Global               map[string]string
	Modules, Templates   map[string]string
	Requires             map[string]map[string]string
	TabBar               tabBar
	AppID                string `json:"-"`
	Query                map[string]string
	Entry, Script, Style string
	Pages                []page
}

func readSource(root *os.Root, name string) (string, error) {
	info, err := root.Stat(name)
	if err != nil {
		return "", err
	}
	const max = 1 << 20
	if !info.Mode().IsRegular() || info.Size() > max {
		return "", fmt.Errorf("文件无效或超过 1 MiB · %s", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if len(raw) > max {
		return "", fmt.Errorf("文件过大 · %s", name)
	}
	return string(raw), err
}

func validRoute(path string) bool {
	return len(path) < 1024 && fs.ValidPath(path) && path != "." && !strings.ContainsAny(path, "?#\\:\x00")
}

type sourceConfig struct{ MiniprogramRoot, AppID, ProjectName string }

// Open the configured subtree relative to the selection, then confine all
// subsequent reads to that subtree (including symlinks).
func openSourceRoot(dir string) (*os.Root, sourceConfig, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, sourceConfig{}, err
	}
	conf, err := readSource(root, "project.config.json")
	if errors.Is(err, os.ErrNotExist) {
		return root, sourceConfig{AppID: "touristappid"}, nil
	}
	var cfg sourceConfig
	if err != nil || json.Unmarshal([]byte(conf), &cfg) != nil {
		root.Close()
		return nil, sourceConfig{}, errors.New("无法读取 project.config.json")
	}
	if cfg.AppID == "" {
		cfg.AppID = "touristappid"
	}
	if cfg.MiniprogramRoot == "" || cfg.MiniprogramRoot == "." || cfg.MiniprogramRoot == "./" {
		return root, cfg, nil
	}
	defer root.Close()
	sub := strings.TrimSuffix(strings.TrimPrefix(cfg.MiniprogramRoot, "./"), "/")
	if !validRoute(sub) {
		return nil, sourceConfig{}, errors.New("project.config.json 的 miniprogramRoot 不是有效的相对目录")
	}
	child, err := root.OpenRoot(sub)
	if err != nil {
		return nil, sourceConfig{}, fmt.Errorf("无法打开 miniprogramRoot · %w", err)
	}
	return child, cfg, nil
}

type Metadata struct {
	Name      string `json:"name"`
	AppID     string `json:"appid"`
	Title     string `json:"title"`
	Entry     string `json:"entry_page"`
	PageCount int    `json:"page_count"`
}

// Metadata reads only the two project manifests, never page or module code.
func ProjectMetadata(dir string) (Metadata, error) {
	root, cfg, err := openSourceRoot(dir)
	if err != nil {
		return Metadata{}, err
	}
	defer root.Close()
	raw, err := readSource(root, "app.json")
	if err != nil {
		return Metadata{}, errors.New("请选择含 app.json 的源码目录或配置了 miniprogramRoot 的项目目录")
	}
	manifest, err := parseManifest(raw)
	if err != nil {
		return Metadata{}, err
	}
	name := strings.TrimSpace(cfg.ProjectName)
	title := strings.TrimSpace(manifest.Window.NavigationBarTitleText)
	if name == "" {
		name = title
	}
	if name == "" {
		name = filepath.Base(dir)
	}
	if len(name) > 512 || len(title) > 512 || len(cfg.AppID) > 128 {
		return Metadata{}, errors.New("项目名称、标题或 AppID 过长")
	}
	return Metadata{name, cfg.AppID, title, manifest.EntryPagePath, len(manifest.Pages)}, nil
}

func ValidateProject(dir string) error {
	_, err := ProjectMetadata(dir)
	return err
}

func readProject(dir string) (project, error) {
	root, cfg, err := openSourceRoot(dir)
	if err != nil {
		return project{}, err
	}
	defer root.Close()
	return readProjectSources(cfg, projectReader(context.Background(), root))
}

type appManifest struct {
	Window          struct{ NavigationBarTitleText string }
	UsingComponents map[string]string
	TabBar          tabBar
	Pages           []string
	EntryPagePath   string
	SubPackages     []struct {
		Root        string
		Pages       []string
		Independent bool
	}
}

func parseManifest(conf string) (appManifest, error) {
	var manifest appManifest
	if json.Unmarshal([]byte(conf), &manifest) != nil || len(manifest.Pages) == 0 {
		return appManifest{}, errors.New("app.json 缺少有效的 pages 列表")
	}
	// A long root repeated across many short page names can expand a small
	// manifest into an unbounded list of paths before any source file is read.
	routeBudget := 4 << 20
	if manifest.TabBar.Custom {
		return appManifest{}, errors.New("暂不支持自定义 tabBar")
	}
	tabPages := map[string]bool{}
	for _, tab := range manifest.TabBar.List {
		if !slices.Contains(manifest.Pages, tab.PagePath) || tabPages[tab.PagePath] {
			return appManifest{}, errors.New("tabBar 页面必须属于主包且不能重复")
		}
		tabPages[tab.PagePath] = true
	}
	for _, sub := range manifest.SubPackages {
		base := strings.TrimSuffix(sub.Root, "/")
		if sub.Independent {
			return appManifest{}, errors.New("暂不支持独立分包")
		}
		if !validRoute(base) || len(sub.Pages) == 0 {
			return appManifest{}, errors.New("app.json 分包目录或页面列表无效")
		}
		for _, name := range sub.Pages {
			if !validRoute(name) {
				return appManifest{}, fmt.Errorf("分包页面路径无效 · %s", name)
			}
			routeBudget -= len(base) + 1 + len(name)
			if routeBudget < 0 {
				return appManifest{}, errors.New("展开后的分包路径总长度超过 4 MiB")
			}
			manifest.Pages = append(manifest.Pages, base+"/"+name)
		}
	}
	seen := map[string]bool{}
	for _, route := range manifest.Pages {
		if !validRoute(route) || seen[route] {
			return appManifest{}, fmt.Errorf("app.json 页面路径无效或重复 · %s", route)
		}
		seen[route] = true
	}
	if manifest.EntryPagePath == "" {
		manifest.EntryPagePath = manifest.Pages[0]
	}
	if !seen[manifest.EntryPagePath] {
		return appManifest{}, errors.New("entryPagePath 不在 pages 列表中")
	}
	return manifest, nil
}

// Keep the same open root and byte budget from the first manifest through
// the last dependency, including cache hits and older compiler fallbacks.
func projectReader(ctx context.Context, root *os.Root) sourceReader {
	remaining := 4 << 20
	return func(name string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw, err := readSource(root, name)
		remaining -= len(raw)
		if remaining < 0 {
			return "", errors.New("本地预览源码总大小超过 4 MiB")
		}
		return raw, err
	}
}

func readProjectSources(cfg sourceConfig, read sourceReader) (project, error) {
	conf, err := read("app.json")
	if err != nil {
		return project{}, fmt.Errorf("请选择含 app.json 的小程序源码目录 · %w", err)
	}
	manifest, err := parseManifest(conf)
	if err != nil {
		return project{}, err
	}
	proj := project{Global: manifest.UsingComponents, TabBar: manifest.TabBar, Entry: manifest.EntryPagePath, AppID: cfg.AppID}
	optional := func(name string) (string, error) {
		value, err := read(name)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return value, err
	}
	if proj.Script, err = optional("app.js"); err != nil {
		return project{}, err
	}
	if proj.Style, err = optional("app.wxss"); err != nil {
		return project{}, err
	}
	if err := proj.loadViews(manifest.Pages, read, optional); err != nil {
		return project{}, err
	}
	return proj, nil
}

type compiledProject struct {
	tabs   map[string]bool
	appid  string
	html   []byte
	routes []string
}

// Compiler results are immutable. A dependency hit reuses only the parsed
// references: resolution and reads through os.Root still run for every launch.
type compilerResult struct {
	key          string
	html         []byte
	dependencies *dependencyList
}

type compilerCache struct {
	expiry  idleExpiry
	idleFor time.Duration
	mu      sync.Mutex
	entries []compilerResult // fixed-length MRU; empty slots have an empty key
}

var (
	projectCache = compilerCache{idleFor: previewIdleTTL, entries: make([]compilerResult, 8)}
	// Keep dependency batches separate so a deep project cannot evict its
	// own bundle and final document while traversing up to 32 levels.
	dependencyCache = compilerCache{idleFor: previewIdleTTL, entries: make([]compilerResult, 32)}
)

// A launch can visit many dependency layers. Stat the compiler and its scripts
// once per launch, not once per layer; never reuse this stamp across launches.
type templateCompiler struct {
	resources string
	stamp     string
}

func newTemplateCompiler(resources string) templateCompiler {
	var b strings.Builder
	b.Grow(len(resources) + 1024)
	b.WriteString(resources)
	b.WriteByte(0)
	for _, name := range []string{"TemplateCompiler", "encoding.js", "acorn.js", "compile.js", "engine.js", "adapter.js", "page-runtime.js", "template-compiler.js"} {
		if fi, err := os.Stat(filepath.Join(resources, name)); err == nil {
			appendStat(&b, name, fi)
		}
	}
	return templateCompiler{resources: resources, stamp: b.String()}
}

func (c *compilerCache) touchLocked() {
	if c.idleFor > 0 {
		c.expiry.armLocked(&c.mu, time.Now().Add(c.idleFor), func() { clear(c.entries) })
	}
}

func (c *compilerCache) lookup(key string) (compilerResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, entry := range c.entries {
		if entry.key == key {
			copy(c.entries[1:i+1], c.entries[:i])
			c.entries[0] = entry
			c.touchLocked()
			return entry, true
		}
	}
	return compilerResult{}, false
}

func (c *compilerCache) store(result compilerResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.entries, func(e compilerResult) bool { return e.key == result.key })
	if i < 0 {
		i = len(c.entries) - 1
	}
	copy(c.entries[1:i+1], c.entries[:i])
	c.entries[0] = result
	c.touchLocked()
	// Bound aggregate HTML even when several large projects are previewed.
	budget := 32 << 20
	for i, entry := range c.entries {
		budget -= cap(entry.html)
		if budget < 0 {
			clear(c.entries[i:])
			break
		}
	}
}

func compileProject(ctx context.Context, resources, dir string) (compiledProject, error) {
	return compileLaunch(ctx, resources, dir, "", "")
}

type bundleAllRequest struct {
	Batch   sourceBatch `json:"batch"`
	Project project     `json:"project"`
}

type bundleAllResponse struct {
	Compiled     bool            `json:"compiled"`
	HTML         string          `json:"html"`
	Dependencies *dependencyList `json:"dependencies"`
}

func compileLaunch(ctx context.Context, resources, dir, appid, path string) (compiledProject, error) {
	if err := ctx.Err(); err != nil {
		return compiledProject{}, err
	}
	if dir == "" {
		dir = filepath.Join(resources, "sample")
	}
	// Read base project manifests, pages, and components first without running
	// TemplateCompiler so we can use single-invocation --bundle-all when possible.
	root, cfg, err := openSourceRoot(dir)
	if err != nil {
		return compiledProject{}, err
	}
	defer root.Close()
	read := projectReader(ctx, root)
	proj, err := readProjectSources(cfg, read)
	if err != nil {
		return compiledProject{}, err
	}
	if appid != "" && appid != proj.AppID {
		return compiledProject{}, errors.New("AppID 与当前本地项目不匹配")
	}
	out := compiledProject{appid: proj.AppID, tabs: map[string]bool{}}
	for _, tab := range proj.TabBar.List {
		out.tabs[tab.PagePath] = true
	}
	for _, page := range proj.Pages {
		out.routes = append(out.routes, page.Route)
	}
	if path != "" {
		idx, query, err := resolveRoute(out.routes, path)
		if err != nil {
			return compiledProject{}, err
		}
		proj.Entry, proj.Query = out.routes[idx], query
	}

	// Fast single-invocation path: check dependencies + compile in one JSC process
	// when the project has no local require/template references (e.g. built-in sample).
	compiler := newTemplateCompiler(resources)
	if resources != "" {
		var initial *dependencyList
		batch := proj.initialSourceBatch()
		result, err := compiler.runCached(ctx, bundleAllRequest{Batch: batch, Project: proj}, "--bundle-all")
		if err == nil {
			if result.dependencies == nil {
				out.html = result.html
				return out, nil
			}
			initial = result.dependencies
		} else if ctx.Err() != nil {
			return compiledProject{}, ctx.Err()
		}
		// Older compilers fall back to a dependency pass over the same batch.
		if err := proj.loadDependencies(ctx, compiler, read, batch, initial); err != nil {
			return compiledProject{}, err
		}
	}
	final, err := compiler.runCached(ctx, proj, "")
	out.html = final.html
	return out, err
}

// The compiler reads only its bundled resources and the JSON on stdin. Never
// cache failures, incomplete responses, or resolved files from other runs.
func (compiler templateCompiler) runCached(ctx context.Context, input any, mode string) (compilerResult, error) {
	if err := ctx.Err(); err != nil {
		return compilerResult{}, err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return compilerResult{}, err
	}
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\x00%s\x00", mode, compiler.stamp)
	sum.Write(data)
	key := hex.EncodeToString(sum.Sum(nil))
	cache := &projectCache
	if mode == "--dependencies" {
		cache = &dependencyCache
	}
	if result, ok := cache.lookup(key); ok {
		return result, nil
	}
	var args []string
	if mode != "" {
		args = []string{mode}
	}
	raw, err := runCompilerRaw(ctx, compiler.resources, data, args...)
	if err != nil {
		return compilerResult{}, err
	}
	result := compilerResult{key: key}
	switch mode {
	case "--bundle-all":
		var resp bundleAllResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return compilerResult{}, err
		}
		if resp.Compiled && resp.HTML != "" {
			result.html = []byte(resp.HTML)
		} else if !resp.Compiled && resp.Dependencies != nil && resp.Dependencies.Scripts != nil && resp.Dependencies.Templates != nil {
			result.dependencies = resp.Dependencies
		} else {
			return compilerResult{}, errors.New("无法解析本地编译结果")
		}
	case "--dependencies":
		var deps dependencyList
		if err := json.Unmarshal(raw, &deps); err != nil || deps.Scripts == nil || deps.Templates == nil {
			return compilerResult{}, errors.New("无法解析本地依赖清单")
		}
		result.dependencies = &deps
	default:
		result.html = raw
	}
	// Limit parsed metadata by its serialized size, independently of HTML.
	if (result.dependencies != nil && len(raw) <= 64<<10) ||
		(len(result.html) > 0 && len(result.html) <= 16<<20) {
		cache.store(result)
	}
	return result, nil
}

func runCompilerRaw(ctx context.Context, resources string, data []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(resources, "TemplateCompiler"), args...)
	cmd.Stdin = bytes.NewReader(data)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	html, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, fmt.Errorf("项目编译失败 · %.320s", strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("项目编译失败 · %w", err)
	}
	return html, nil
}

func (m *Manager) SampleDir() string { return filepath.Join(m.resources, "sample") }

func (m *Manager) SampleMetadata() (Metadata, error) {
	info, err := ProjectMetadata(m.SampleDir())
	info.Name = "内置计数示例"
	return info, err
}
