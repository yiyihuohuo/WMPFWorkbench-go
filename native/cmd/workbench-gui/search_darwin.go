package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"weak"

	"wmpfworkbench/internal/account"
	"wmpfworkbench/internal/catalog"
	"wmpfworkbench/internal/wechat"
)

const (
	macSearchCacheTTL = 10 * time.Minute
	macSearchCacheCap = 64
)

type macCachedSearch struct {
	Source     string           `json:"source"`
	Keyword    string           `json:"keyword"`
	Items      []map[string]any `json:"items"`
	Extra      map[string]any   `json:"extra,omitempty"`
	Exhaustive bool             `json:"exhaustive"`
	CreatedAt  time.Time        `json:"created_at"`
}

type macPersistedSearchCache struct {
	Schema  int                        `json:"schema"`
	Entries map[string]macCachedSearch `json:"entries"`
}

type macSearchState struct {
	mu           sync.Mutex
	cache        map[string]macCachedSearch
	cacheFileMod time.Time
	cacheLoaded  bool
	cacheExpiry  *time.Timer
	yybEndpoint  string
	yybHTTP      *http.Client
	wechatExe    string
	accountStore string
	now          func() time.Time
}

func (s *macSearchState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (d *MacDesktop) wechatSearchExe() string {
	if v := strings.TrimSpace(d.search.wechatExe); v != "" {
		return v
	}
	return wechat.Locate(d.dataDir)
}

func (d *MacDesktop) wechatAccountStore() string {
	if v := strings.TrimSpace(d.search.accountStore); v != "" {
		return v
	}
	if d.accounts.home != "" {
		return filepath.Join(d.accounts.home, "accounts")
	}
	if d.dataDir != "" {
		return filepath.Join(d.dataDir, "mac-login", "accounts")
	}
	return ""
}

// SearchSources reports which online search sources are available on macOS.
// WeChat search only appears when an executable wx-search sidecar is installed.
func (d *MacDesktop) SearchSources() map[string]any {
	exe := d.wechatSearchExe()
	store := d.wechatAccountStore()
	wechatInstalled := exe != ""
	wechatReady := false
	wechatReason := ""
	if wechatInstalled {
		searcher := &wechat.Searcher{Exe: exe, Store: store}
		wechatReason = searcher.UnavailableReason()
		wechatReady = wechatReason == ""
	} else {
		wechatReason = "未检测到 wx-search（可选组件，需从 wx-search-dist 自行安装）"
	}
	sources := make([]map[string]any, 0, 2)
	defaultSource := "yyb"
	if wechatInstalled {
		sources = append(sources, map[string]any{"id": "wechat", "name": "微信"})
		defaultSource = "wechat"
	}
	sources = append(sources, map[string]any{"id": "yyb", "name": "应用宝"})
	return map[string]any{
		"wechat_available": wechatInstalled,
		"wechat_ready":     wechatReady,
		"wechat_reason":    wechatReason,
		"yyb_available":    true,
		"default_source":   defaultSource,
		"sources":          sources,
	}
}

// SearchOnlineMiniPrograms is bound to the macOS Wails frontend.
func (d *MacDesktop) SearchOnlineMiniPrograms(keyword, source string, limit int) (map[string]any, error) {
	ctx := d.backend.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if limit == 0 {
		limit = 30
	}
	return d.searchOnline(ctx, keyword, source, limit)
}

func (d *MacDesktop) searchOnline(ctx context.Context, keyword, source string, limit int) (map[string]any, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" || len([]rune(keyword)) > 200 || strings.IndexFunc(keyword, unicode.IsControl) >= 0 {
		return nil, errors.New("关键词需要 1 到 200 个字符且不含控制字符")
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("返回条数需要在 1 到 100 之间")
	}
	src := strings.ToLower(strings.TrimSpace(source))
	if src == "" {
		if d.wechatSearchExe() != "" {
			src = "wechat"
		} else {
			src = "yyb"
		}
	}
	if src == "online" {
		src = "yyb"
	}
	switch src {
	case "wechat":
		if limit > 50 {
			limit = 50
		}
		return d.searchWechat(ctx, keyword, limit)
	case "yyb":
		return d.searchYYB(ctx, keyword, limit)
	default:
		return nil, errors.New("不支持的在线搜索来源，请使用 yyb 或 wechat")
	}
}

func (d *MacDesktop) searchScope(ctx context.Context) string {
	d.accounts.mu.Lock()
	client := d.accounts.client
	d.accounts.mu.Unlock()
	if client != nil {
		statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if st, err := client.Status(statusCtx); err == nil && st.Account != nil && st.Account.Online {
			if ref := strings.TrimSpace(st.Account.Ref()); ref != "" {
				return ref
			}
		}
	}
	return "default"
}

func (d *MacDesktop) searchCachePath() string {
	if strings.TrimSpace(d.dataDir) == "" {
		return ""
	}
	return filepath.Join(d.dataDir, "desktop", "search_cache.json")
}

// Apply the same limit to local writes and each incoming disk snapshot.
// Another process can replace all 64 keys while this one only reads.
func (s *macSearchState) storeLocked(key string, entry macCachedSearch, now time.Time) {
	if s.cache == nil {
		s.cache = make(map[string]macCachedSearch)
	}
	if _, exists := s.cache[key]; !exists && len(s.cache) >= macSearchCacheCap {
		// Consider the incoming entry too: an older disk snapshot must not
		// displace newer results. Prefer dropping invalid future timestamps.
		discard, oldest := key, entry.CreatedAt
		for k, v := range s.cache {
			if v.CreatedAt.After(now) {
				discard = k
				break
			}
			if !v.CreatedAt.After(oldest) {
				discard, oldest = k, v.CreatedAt
			}
		}
		if discard == key {
			return
		}
		delete(s.cache, discard)
	}
	s.cache[key] = entry
}

// One timer per active cache, not per result. Expire entries even when no
// further queries arrive, without keeping a discarded desktop alive.
func (s *macSearchState) expireLocked(now time.Time) {
	next := macSearchCacheTTL
	for k, v := range s.cache {
		age := now.Sub(v.CreatedAt)
		if age < 0 || age > macSearchCacheTTL {
			delete(s.cache, k)
			continue
		}
		next = min(next, macSearchCacheTTL-age)
	}
	if len(s.cache) == 0 {
		s.cache = nil
		if s.cacheExpiry != nil {
			s.cacheExpiry.Stop()
		}
		return
	}
	// Results remain valid at exactly TTL.
	next += time.Millisecond
	if s.cacheExpiry != nil {
		s.cacheExpiry.Reset(next)
		return
	}
	ref := weak.Make(s)
	s.cacheExpiry = time.AfterFunc(next, func() {
		if state := ref.Value(); state != nil {
			state.mu.Lock()
			defer state.mu.Unlock()
			state.expireLocked(state.clock())
		}
	})
}

// loadSearchCacheLocked merges fresh entries from disk when the on-disk file
// has changed (enabling GUI <-> standalone -mcp stdio cache sharing).
func (d *MacDesktop) loadSearchCacheLocked() {
	path := d.searchCachePath()
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 4<<20 {
		return
	}
	if d.search.cacheLoaded && info.ModTime().Equal(d.search.cacheFileMod) {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var disk macPersistedSearchCache
	if err := json.Unmarshal(raw, &disk); err != nil || disk.Schema != 1 {
		return
	}
	now := d.search.clock()
	for k, v := range disk.Entries {
		age := now.Sub(v.CreatedAt)
		if age < 0 || age > macSearchCacheTTL {
			continue
		}
		if cur, exists := d.search.cache[k]; !exists || v.CreatedAt.After(cur.CreatedAt) {
			d.search.storeLocked(k, v, now)
		}
	}
	d.search.expireLocked(now)
	d.search.cacheFileMod = info.ModTime()
	d.search.cacheLoaded = true
}

func (d *MacDesktop) persistSearchCacheLocked() {
	path := d.searchCachePath()
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	payload, err := json.Marshal(macPersistedSearchCache{
		Schema:  1,
		Entries: d.search.cache,
	})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "search_cache-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return
	}
	ok = true
	if info, err := os.Stat(path); err == nil {
		d.search.cacheFileMod = info.ModTime()
		d.search.cacheLoaded = true
	}
}

func (d *MacDesktop) getSearchCache(scope, source, keyword string, limit int) (map[string]any, bool) {
	s := &d.search
	s.mu.Lock()
	defer s.mu.Unlock()
	d.loadSearchCacheLocked()
	if s.cache == nil {
		return nil, false
	}
	key := scope + "|" + source + "|" + keyword
	entry, ok := s.cache[key]
	if !ok {
		return nil, false
	}
	age := s.clock().Sub(entry.CreatedAt)
	if age < 0 || age > macSearchCacheTTL {
		delete(s.cache, key)
		return nil, false
	}
	if len(entry.Items) < limit && !entry.Exhaustive {
		return nil, false
	}
	n := min(len(entry.Items), limit)
	items := make([]map[string]any, n)
	matches := 0
	for i := range n {
		cp := make(map[string]any, len(entry.Items[i]))
		for k, v := range entry.Items[i] {
			cp[k] = v
		}
		if cp["name_contains_keyword"] == true {
			matches++
		}
		items[i] = cp
	}
	out := map[string]any{
		"keyword":            keyword,
		"source":             source,
		"grade":              "confirmed",
		"hits":               len(items),
		"count":              len(items),
		"name_match_count":   matches,
		"items":              items,
		"truncated":          len(entry.Items) > limit,
		"cached":             true,
		"cached_age_seconds": int(age.Seconds()),
		"note_cached":        "本地缓存命中，未重复请求服务端；10 分钟内自动复用",
	}
	for k, v := range entry.Extra {
		if _, exists := out[k]; !exists && v != nil {
			out[k] = v
		}
	}
	return out, true
}

func (d *MacDesktop) putSearchCache(scope, source, keyword string, items []map[string]any, exhaustive bool, extra map[string]any) {
	s := &d.search
	s.mu.Lock()
	defer s.mu.Unlock()
	d.loadSearchCacheLocked()
	now := s.clock()
	copied := make([]map[string]any, len(items))
	for i, row := range items {
		cp := make(map[string]any, len(row))
		for k, v := range row {
			cp[k] = v
		}
		copied[i] = cp
	}
	extraCopy := make(map[string]any, len(extra))
	for k, v := range extra {
		extraCopy[k] = v
	}
	s.storeLocked(scope+"|"+source+"|"+keyword, macCachedSearch{
		Source:     source,
		Keyword:    strings.Clone(keyword),
		Items:      copied,
		Extra:      extraCopy,
		Exhaustive: exhaustive,
		CreatedAt:  now,
	}, now)
	s.expireLocked(now)
	d.persistSearchCacheLocked()
}

// startTransferProxy opens a short-lived loopback relay that only forwards
// GET /api/ilink/status and POST /api/ilink/transfer to wx-dump, injecting
// x-admin-key inside Go so the admin key is never exposed to child processes.
func startTransferProxy(baseURL, adminKey string) (string, func(), error) {
	target, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || target.Scheme != "http" || target.Host == "" {
		return "", nil, errors.New("无效的账号服务地址")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, errors.New("无法创建微信搜索中继端口")
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	transport := &http.Transport{Proxy: nil}
	proxy.Transport = transport
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		if adminKey != "" {
			req.Header.Set("x-admin-key", adminKey)
		}
	}
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.Method == http.MethodGet && r.URL.Path == "/api/ilink/status") ||
				(r.Method == http.MethodPost && r.URL.Path == "/api/ilink/transfer") {
				proxy.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		}),
	}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String(), func() {
		srv.Close()
		ln.Close()
		transport.CloseIdleConnections()
	}, nil
}

func (d *MacDesktop) searchWechat(ctx context.Context, keyword string, limit int) (map[string]any, error) {
	exe := d.wechatSearchExe()
	store := d.wechatAccountStore()
	if exe == "" {
		return nil, errors.New("微信搜索不可用：本机未安装 wx-search，该来源不存在")
	}
	baseURL, adminKey, err := d.accounts.transferTarget(ctx)
	if err != nil {
		return nil, errors.New("微信搜索不可用：" + err.Error())
	}
	scope := d.searchScope(ctx)
	if hit, ok := d.getSearchCache(scope, "wechat", keyword, limit); ok {
		return hit, nil
	}
	var serviceURL string
	if baseURL != "" {
		relayURL, closeProxy, err := startTransferProxy(baseURL, adminKey)
		if err != nil {
			return nil, err
		}
		defer closeProxy()
		serviceURL = relayURL
	}
	searcher := &wechat.Searcher{Exe: exe, Store: store, ServiceURL: serviceURL}
	if reason := searcher.UnavailableReason(); reason != "" {
		return nil, errors.New(reason)
	}
	out, err := searcher.Search(ctx, keyword, limit, "")
	if err != nil {
		return nil, err
	}
	out["keyword"] = keyword
	out["grade"] = "confirmed"
	out["source"] = "wechat"
	out["note"] = "微信客户端同源接口（pcmsgchannel），结果与微信「搜索小程序」一致；服务端有风控，请勿连续或批量调用"
	rows := []map[string]any{}
	if rawItems, ok := out["items"].([]any); ok {
		for _, raw := range rawItems {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if _, exists := item["kind"]; !exists {
				item["kind"] = "mini_program"
			}
			if _, exists := item["match_note"]; !exists {
				item["match_note"] = "微信搜索结果"
			}
			rows = append(rows, item)
		}
	}
	out["items"] = rows
	out["hits"] = len(rows)
	out["count"] = len(rows)
	d.putSearchCache(scope, "wechat", keyword, rows, len(rows) < limit, map[string]any{
		"note":          out["note"],
		"session":       out["session"],
		"cache_seconds": out["cache_seconds"],
	})
	return out, nil
}

func (d *MacDesktop) yybSession(ctx context.Context) (pairs map[string]string, cookie, provider string, loggedIn bool) {
	pairs = map[string]string{"guid": "00000000000000000000000000000000"}
	d.accounts.mu.Lock()
	client := d.accounts.client
	d.accounts.mu.Unlock()
	if client == nil {
		return pairs, "", "anonymous", false
	}
	sessionCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	status, err := client.Status(sessionCtx)
	if err != nil || status.Account == nil || !status.Account.Online || !macLaunchProvider(status.Account.Provider) {
		return pairs, "", "anonymous", false
	}
	lease := macLease{client, status.Account.Ref(), status.SelectionRevision, status.Account.Provider}
	sess, err := (&account.Client{Leases: lease}).Session(sessionCtx)
	if err != nil {
		return pairs, "", "anonymous", false
	}
	if sess.Pairs != nil {
		for k, v := range sess.Pairs {
			if v != "" {
				pairs[k] = v
			}
		}
	}
	return pairs, sess.Cookie, status.Account.Provider, true
}

func (d *MacDesktop) searchYYB(ctx context.Context, keyword string, limit int) (map[string]any, error) {
	scope := d.searchScope(ctx)
	if hit, ok := d.getSearchCache(scope, "yyb", keyword, limit); ok {
		return hit, nil
	}
	pairs, cookie, provider, loggedIn := d.yybSession(ctx)
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(catalog.BuildRequest(keyword, pairs)); err != nil {
		return nil, errors.New("无法构造应用宝搜索请求")
	}
	endpoint := strings.TrimSpace(d.search.yybEndpoint)
	if endpoint == "" {
		endpoint = catalog.NewOnline(nil).Endpoint
	}
	httpClient := d.search.yybHTTP
	if httpClient == nil {
		httpClient = account.HTTPClient(25 * time.Second)
		defer httpClient.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, errors.New("应用宝搜索请求初始化失败")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Origin", "https://pc.yyb.qq.com")
	req.Header.Set("Referer", "https://pc.yyb.qq.com/")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, errors.New("应用宝搜索网络请求失败，请检查网络连接")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("应用宝搜索返回异常状态码（HTTP %d）", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&raw); err != nil {
		return nil, errors.New("应用宝搜索返回内容无法解析")
	}
	full, err := catalog.Normalize(raw, keyword, 100)
	if err != nil {
		return nil, errors.New("应用宝搜索结果无效或被拒绝，请稍后重试")
	}
	allRows, _ := full["items"].([]map[string]any)
	sliced := allRows[:min(len(allRows), limit)]
	matches := 0
	for _, row := range sliced {
		if row["name_contains_keyword"] == true {
			matches++
		}
	}
	full["source"] = "yyb"
	full["hits"] = len(sliced)
	full["count"] = len(sliced)
	full["items"] = sliced
	full["truncated"] = len(allRows) > limit
	full["name_match_count"] = matches
	full["auth_source"] = map[string]any{"provider": provider, "account_selected": loggedIn}
	d.putSearchCache(scope, "yyb", keyword, allRows, true, map[string]any{
		"available_mini_programs": full["available_mini_programs"],
		"server_search_items":     full["server_search_items"],
		"pagination":              full["pagination"],
		"catalog_exhaustive":      full["catalog_exhaustive"],
		"note":                    full["note"],
		"auth_source":             full["auth_source"],
	})
	return full, nil
}
