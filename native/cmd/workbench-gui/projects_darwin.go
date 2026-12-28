package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"wmpfworkbench/internal/macpreview"
)

// Only explicitly bookmarked paths persist. Identifiers and MCP sharing are
// scoped to this process. Independent transports never inherit GUI bookmarks.
type bookmark struct {
	id, dir string
	shared  bool
}

type cachedProjectMeta struct {
	dirMod  time.Time
	cfgSize int64
	cfgMod  time.Time
	appSize int64
	appMod  time.Time
	hasCfg  bool
	hasApp  bool
	meta    macpreview.Metadata
}

type projectLibrary struct {
	runningID  string
	file       string
	entries    []bookmark
	currentID  string
	runningDir string
	loadErr    error
	unpacked   map[string]string
}

const maxBookmarks = 99

func (l *projectLibrary) load(file string) {
	l.file = file
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		l.loadErr = err
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		l.loadErr = errors.New("项目列表读取失败")
		return
	}
	l.loadErr = l.parse(raw, false)
}

func (l *projectLibrary) parse(raw []byte, shared bool) error {
	var dirs []string
	if json.Unmarshal(raw, &dirs) != nil || dirs == nil || len(dirs) > maxBookmarks {
		return errors.New("请提供最多 99 个项目目录的 JSON 数组")
	}
	entries := make([]bookmark, 0, len(dirs))
	seen := map[string]bool{}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || len(dir) > 4096 {
			return errors.New("项目列表需要本地绝对路径")
		}
		dir = filepath.Clean(dir)
		if shared {
			var err error
			dir, err = filepath.EvalSymlinks(dir)
			if err != nil || macpreview.ValidateProject(dir) != nil {
				return errors.New("WMPF_PREVIEW_PROJECTS 含无效项目目录")
			}
		}
		if !seen[dir] {
			entries = append(entries, bookmark{id: rand.Text(), dir: dir, shared: shared})
			seen[dir] = true
		}
	}
	l.entries = entries
	return nil
}

func (l *projectLibrary) save(next []bookmark) error {
	if l.loadErr != nil {
		return l.loadErr
	}
	if l.file == "" || len(next) > maxBookmarks {
		return errors.New("无法保存项目，最多可收藏 99 个目录")
	}
	dirs := make([]string, len(next))
	for i, item := range next {
		dirs[i] = item.dir
	}
	raw, err := json.Marshal(dirs)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(l.file), ".projects-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), l.file); err != nil {
		return err
	}
	l.entries = next
	return nil
}

func (d *MacDesktop) addBookmark(dir string) error {
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) || len(path) > 4096 {
		return errors.New("请选择本地项目目录")
	}
	if err = macpreview.ValidateProject(path); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range d.library.entries {
		if b.dir == path {
			return nil
		}
	}
	return d.library.save(append(slices.Clone(d.library.entries), bookmark{id: rand.Text(), dir: path}))
}

func (d *MacDesktop) AddLocalProject() error {
	dir, err := runtime.OpenDirectoryDialog(d.backend.ctx, runtime.OpenDialogOptions{Title: "添加可信小程序项目到本地列表"})
	if err != nil || dir == "" {
		return err
	}
	return d.addBookmark(dir)
}

func (d *MacDesktop) ForgetLocalProject(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, b := range d.library.entries {
		if b.id == id {
			if b.dir == d.project || (d.preview.Status().Running && b.dir == d.library.runningDir) {
				return errors.New("请先切换到其他项目")
			}
			if err := d.library.save(slices.Delete(slices.Clone(d.library.entries), i, i+1)); err != nil {
				return err
			}
			d.invalidateMetadataCache(b.dir)
			return nil
		}
	}
	return errors.New("项目已移除")
}

func (d *MacDesktop) ShareLocalProject(id string, shared bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, b := range d.library.entries {
		if b.id == id {
			if !shared && d.preview.Status().Running && d.library.runningID == id && b.dir != d.project {
				return errors.New("请先停止正在运行的共享项目")
			}
			if shared {
				if _, err := d.metadata(b); err != nil {
					return err
				}
			}
			d.library.entries[i].shared = shared
			return nil
		}
	}
	return errors.New("未找到该项目")
}

func (d *MacDesktop) SelectLocalProject(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.preview.Status().Running {
		return errors.New("请先停止当前预览再切换项目")
	}
	for _, b := range d.library.entries {
		if b.id == id {
			if _, err := d.metadata(b); err != nil {
				return err
			}
			d.project = b.dir
			d.library.currentID = b.id
			return nil
		}
	}
	return errors.New("未找到该项目")
}

// The UI can display directories. The MCP tools construct separate replies
// from manifest metadata and never accept a directory in a request.
type LocalProjectRow struct {
	ID, Dir, Name, Title, AppID, Entry string
	PageCount                          int
	Shared, Selected, Available        bool
}

func (d *MacDesktop) LocalProjects() ([]LocalProjectRow, error) {
	d.mu.Lock()
	if d.library.loadErr != nil {
		err := d.library.loadErr
		d.mu.Unlock()
		return nil, err
	}
	entries := slices.Clone(d.library.entries)
	selectedDir := d.project
	d.mu.Unlock()
	rows := make([]LocalProjectRow, 0, len(entries))
	for _, b := range entries {
		rows = append(rows, d.projectRowSelected(b, selectedDir))
	}
	return rows, nil
}

func (d *MacDesktop) projectRow(b bookmark) LocalProjectRow {
	return d.projectRowSelected(b, d.project)
}

func (d *MacDesktop) projectRowSelected(b bookmark, selectedDir string) LocalProjectRow {
	m, err := d.metadata(b)
	return LocalProjectRow{
		ID: b.id, Dir: b.dir, Name: m.Name, Title: m.Title, AppID: m.AppID,
		Entry: m.Entry, PageCount: m.PageCount, Shared: b.shared,
		Selected: b.dir == selectedDir, Available: err == nil,
	}
}

func (d *MacDesktop) DisplayProject() LocalProjectRow {
	d.mu.Lock()
	selectedDir := d.project
	var b bookmark
	if d.preview.Status().Running {
		b = bookmark{id: d.library.runningID, dir: d.library.runningDir}
	} else {
		b = d.permittedProjects()[0]
	}
	d.mu.Unlock()
	return d.projectRowSelected(b, selectedDir)
}

func statStamp(path string) (size int64, mod time.Time, ok bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, time.Time{}, false
	}
	return fi.Size(), fi.ModTime(), true
}

func (d *MacDesktop) metadata(b bookmark) (macpreview.Metadata, error) {
	if b.dir == "" {
		return d.preview.SampleMetadata()
	}
	dirInfo, err := os.Lstat(b.dir)
	if err != nil || !dirInfo.IsDir() {
		d.invalidateMetadataCache(b.dir)
		return macpreview.Metadata{}, errors.New("项目目录已移动，请重新添加")
	}
	cfgSize, cfgMod, hasCfg := statStamp(filepath.Join(b.dir, "project.config.json"))
	appSize, appMod, hasApp := statStamp(filepath.Join(b.dir, "app.json"))

	d.metaMu.Lock()
	if cached, hit := d.metaCache[b.dir]; hit &&
		cached.dirMod.Equal(dirInfo.ModTime()) &&
		cached.hasCfg == hasCfg && cached.cfgSize == cfgSize && cached.cfgMod.Equal(cfgMod) &&
		cached.hasApp == hasApp && cached.appSize == appSize && cached.appMod.Equal(appMod) {
		d.metaMu.Unlock()
		return cached.meta, nil
	}
	d.metaMu.Unlock()

	path, err := filepath.EvalSymlinks(b.dir)
	if err != nil || path != b.dir {
		d.invalidateMetadataCache(b.dir)
		return macpreview.Metadata{}, errors.New("项目目录已移动，请重新添加")
	}
	meta, err := macpreview.ProjectMetadata(path)
	if err != nil {
		d.invalidateMetadataCache(b.dir)
		return macpreview.Metadata{}, err
	}
	// TrimSpace may leave a short label backed by a 1 MiB manifest field.
	meta.Name = strings.Clone(meta.Name)
	meta.Title = strings.Clone(meta.Title)
	d.metaMu.Lock()
	if d.metaCache == nil {
		d.metaCache = map[string]cachedProjectMeta{}
	}
	if len(d.metaCache) >= 128 {
		d.metaCache = map[string]cachedProjectMeta{}
	}
	d.metaCache[b.dir] = cachedProjectMeta{
		dirMod:  dirInfo.ModTime(),
		cfgSize: cfgSize, cfgMod: cfgMod, hasCfg: hasCfg,
		appSize: appSize, appMod: appMod, hasApp: hasApp,
		meta: meta,
	}
	d.metaMu.Unlock()
	return meta, nil
}

func (d *MacDesktop) invalidateMetadataCache(dir string) {
	d.metaMu.Lock()
	delete(d.metaCache, dir)
	d.metaMu.Unlock()
}

// Called with d.mu held. The first entry is always the current selection.
func (d *MacDesktop) permittedProjects() []bookmark {
	if d.library.currentID == "" {
		d.library.currentID = rand.Text()
	}
	allowed := []bookmark{{id: d.library.currentID, dir: d.project}}
	for _, b := range d.library.entries {
		if b.dir == d.project {
			allowed[0] = b
		} else if b.shared {
			allowed = append(allowed, b)
		}
	}
	return allowed
}

func (d *MacDesktop) SampleProject() LocalProjectRow {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.projectRow(bookmark{})
}
