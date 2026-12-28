package macpreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Paths are slash separated and rooted at the selected miniprogramRoot, never
// relative to the application's working directory. read also enforces os.Root.
type sourceReader func(string) (string, error)
type componentConfig struct {
	Component      bool              `json:"component"`
	Using          map[string]string `json:"usingComponents,omitempty"`
	StyleIsolation string            `json:"styleIsolation,omitempty"`
	AddGlobalClass bool              `json:"addGlobalClass,omitempty"`
}

var tagName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,127}$`)
})

func localPath(owner, name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "//") || len(name) > 1024 {
		return "", fmt.Errorf("%s · 本地路径无效", owner)
	}
	var target string
	if strings.HasPrefix(name, "/") {
		target = path.Clean(name[1:])
	} else {
		target = path.Join(path.Dir(owner), name)
	}
	if !validRoute(target) {
		return "", fmt.Errorf("%s · 路径必须在项目内 · %s", owner, name)
	}
	return target, nil
}

func (p *project) loadViews(routes []string, read, optional sourceReader) error {
	pending := slices.Clone(routes)
	seen := make(map[string]bool)
	for _, route := range routes {
		seen[route] = true
	}
	resolve := func(owner string, using map[string]string) error {
		// Component order becomes part of the compiler input and its cache key.
		for _, name := range slices.Sorted(maps.Keys(using)) {
			ref := using[name]
			if !tagName().MatchString(name) || name == "constructor" || name == "prototype" {
				return fmt.Errorf("%s · 组件名无效 · %s", owner, name)
			}
			route, err := localPath(owner, ref)
			if err != nil {
				return err
			}
			if !seen[route] {
				if len(pending)-len(routes) >= 256 {
					return errors.New("本地组件超过 256 个")
				}
				pending = append(pending, route)
				seen[route] = true
			} else if slices.Contains(routes, route) {
				return fmt.Errorf("%s · 组件不能指向已注册页面 · %s", owner, route)
			}
			using[name] = "/" + route
		}
		return nil
	}
	if err := resolve("app.json", p.Global); err != nil {
		return err
	}
	for i := 0; i < len(pending); i++ {
		route := pending[i]
		item := page{Route: route}
		filename := route + ".json"
		conf, err := read(filename)
		if err == nil {
			if json.Unmarshal([]byte(conf), &item.Config) != nil {
				return fmt.Errorf("%s · JSON 配置无效", filename)
			}
		} else if i >= len(routes) || !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s · 无法读取组件配置 · %w", filename, err)
		}
		if i >= len(routes) && !item.Config.Component {
			return fmt.Errorf("%s · 自定义组件需要 component 为 true", filename)
		}
		if err := resolve(filename, item.Config.Using); err != nil {
			return err
		}
		if item.Template, err = read(route + ".wxml"); err != nil {
			return err
		}
		if item.Script, err = read(route + ".js"); err != nil {
			return err
		}
		if item.Style, err = optional(route + ".wxss"); err != nil {
			return err
		}
		if i < len(routes) {
			p.Pages = append(p.Pages, item)
		} else {
			p.Components = append(p.Components, item)
		}
	}
	return nil
}

type sourceBatch struct{ Scripts, Templates map[string]string }
type dependencyList struct{ Scripts, Templates map[string][]string }

// Initialize the project and its first dependency batch together. The
// compiler only reads the batch; resolution adds templates after that call.
func (p *project) initialSourceBatch() sourceBatch {
	count := len(p.Pages) + len(p.Components)
	p.Requires = map[string]map[string]string{}
	p.Modules = map[string]string{}
	p.Templates = make(map[string]string, count)
	batch := sourceBatch{Scripts: make(map[string]string, count+1), Templates: p.Templates}
	batch.Scripts["app.js"] = p.Script
	for _, group := range [][]page{p.Pages, p.Components} {
		for _, entry := range group {
			batch.Scripts[entry.Route+".js"] = entry.Script
			batch.Templates[entry.Route] = entry.Template
		}
	}
	return batch
}

func (p *project) loadDependencies(ctx context.Context, compiler templateCompiler, read sourceReader, batch sourceBatch, initial *dependencyList) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	entries := batch.Scripts
	edges := 0
	for depth := 0; len(batch.Scripts)+len(batch.Templates) > 0; depth++ {
		if depth >= 32 {
			return errors.New("本地模块或模板依赖超过 32 层")
		}
		var deps dependencyList
		if depth == 0 && initial != nil {
			deps = *initial
		} else {
			result, err := compiler.runCached(ctx, batch, "--dependencies")
			if err != nil {
				return err
			}
			deps = *result.dependencies
		}
		batch = sourceBatch{map[string]string{}, map[string]string{}}
		for file, refs := range deps.Templates {
			for _, target := range refs {
				edges++
				if edges > 4096 || !validRoute(target) {
					return fmt.Errorf("%s.wxml · 模板引用无效或过多", file)
				}
				if _, ok := p.Templates[target]; ok {
					continue
				}
				source, err := read(target + ".wxml")
				if err != nil {
					return fmt.Errorf("%s.wxml 引用 %s.wxml · %w", file, target, err)
				}
				p.Templates[target] = source
				batch.Templates[target] = source
			}
		}
		for file, refs := range deps.Scripts {
			if len(refs) == 0 {
				continue
			}
			p.Requires[file] = map[string]string{}
			for _, ref := range refs {
				edges++
				if edges > 4096 {
					return errors.New("本地模块与模板引用超过 4096 项")
				}
				if !strings.HasPrefix(ref, "./") && !strings.HasPrefix(ref, "../") && !strings.HasPrefix(ref, "/") {
					return fmt.Errorf("%s · 只支持项目内模块 · %s", file, ref)
				}
				base, err := localPath(file, ref)
				if err != nil {
					return err
				}
				names := []string{base}
				if path.Ext(base) == "" {
					names = []string{base + ".js", base + ".json", base + "/index.js"}
				}
				for _, name := range names {
					if !validRoute(name) || (path.Ext(name) != ".js" && path.Ext(name) != ".json") {
						return fmt.Errorf("%s · 不支持的模块路径 · %s", file, ref)
					}
					if _, ok := entries[name]; ok {
						return fmt.Errorf("%s · 不能把应用、页面或组件入口当作工具模块 · %s", file, ref)
					}
					if _, ok := p.Modules[name]; !ok {
						source, err := read(name)
						if errors.Is(err, os.ErrNotExist) {
							continue
						}
						if err != nil {
							return fmt.Errorf("%s 引用 %s · %w", file, ref, err)
						}
						if path.Ext(name) == ".json" {
							if !json.Valid([]byte(source)) {
								return fmt.Errorf("%s · JSON 无效", name)
							}
						} else {
							batch.Scripts[name] = source
						}
						p.Modules[name] = source
					}
					p.Requires[file][ref] = name
					break
				}
				if p.Requires[file][ref] == "" {
					return fmt.Errorf("%s · 找不到本地模块 %s", file, ref)
				}
			}
		}
	}
	return nil
}
