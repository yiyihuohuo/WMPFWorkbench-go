package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wmpfworkbench/internal/config"
	"wmpfworkbench/internal/dumpclient"
	"wmpfworkbench/internal/macpreview"
)

func yybFixtureResponse() map[string]any {
	return map[string]any{
		"ret": 0,
		"data": map[string]any{
			"offset": 0,
			"size":   3,
			"total":  3,
			"components": []any{
				map[string]any{
					"cardId": "SearchResult",
					"data": map[string]any{
						"itemData": []any{
							map[string]any{"pkg_name": "wxde8ac0a21135c07d", "name": "美团测试", "game_type": 3, "status": "1"},
							map[string]any{"pkg_name": "wx2c348cf579062e56", "name": "美团外卖测试", "game_type": 3, "status": "1"},
							map[string]any{"pkg_name": "com.example.android", "name": "非小程序", "game_type": 1, "status": "1"},
						},
					},
				},
			},
		},
	}
}

func TestMacOnlineSearchYYBAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("invalid body: %v", err)
		}
		json.NewEncoder(w).Encode(yybFixtureResponse())
	}))
	defer srv.Close()

	now := time.Unix(1700000000, 0)
	d := &MacDesktop{
		search: macSearchState{
			yybEndpoint: srv.URL,
			yybHTTP:     srv.Client(),
			now:         func() time.Time { return now },
		},
	}
	res, err := d.SearchOnlineMiniPrograms("美团", "yyb", 1)
	if err != nil {
		t.Fatal(err)
	}
	if res["source"] != "yyb" || res["hits"] != 1 || res["truncated"] != true || hits.Load() != 1 {
		t.Fatalf("unexpected first result: %+v hits=%d", res, hits.Load())
	}
	items := res["items"].([]map[string]any)
	if items[0]["appid"] != "wxde8ac0a21135c07d" {
		t.Fatalf("unexpected item: %+v", items[0])
	}

	// Second request within 10 minutes with larger limit should still hit cache because all 2 items were cached.
	now = now.Add(3 * time.Minute)
	res2, err := d.SearchOnlineMiniPrograms("美团", "online", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res2["cached"] != true || res2["hits"] != 2 || hits.Load() != 1 {
		t.Fatalf("expected cache hit with 2 items: %+v hits=%d", res2, hits.Load())
	}

	// After 11 minutes cache expires and re-fetches.
	now = now.Add(11 * time.Minute)
	res3, err := d.SearchOnlineMiniPrograms("美团", "yyb", 10)
	if err != nil {
		t.Fatal(err)
	}
	if res3["cached"] == true || hits.Load() != 2 {
		t.Fatalf("expected cache expiry: %+v hits=%d", res3, hits.Load())
	}

	// Validation checks.
	if _, err := d.SearchOnlineMiniPrograms("   ", "yyb", 10); err == nil {
		t.Fatal("empty keyword accepted")
	}
	if _, err := d.SearchOnlineMiniPrograms("美团", "yyb", 101); err == nil {
		t.Fatal("oversized limit accepted")
	}
	if _, err := d.SearchOnlineMiniPrograms("美团", "unknown", 10); err == nil {
		t.Fatal("unknown source accepted")
	}
}

func TestMacOnlineSearchWechatSidecar(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WMPF_WX_SEARCH", "")

	// Without wx-search installed, SearchSources omits wechat and explicit wechat call fails.
	d := &MacDesktop{dataDir: dir}
	sources := d.SearchSources()
	if sources["wechat_available"] != false || sources["default_source"] != "yyb" {
		t.Fatalf("unexpected sources without wx-search: %+v", sources)
	}
	if _, err := d.SearchOnlineMiniPrograms("记账", "wechat", 5); err == nil || !strings.Contains(err.Error(), "wx-search") {
		t.Fatalf("expected missing wx-search error, got %v", err)
	}

	// Install a stub executable wx-search and a pcmgr account.json.
	if err := os.WriteFile(filepath.Join(store, "account.json"), []byte(`{"schema":2,"account":{"identity":"pcmgr:1","provider":"pcmgr","session":{"login_buffer":"bG9naW4=","credentials":{"provider":"pcmgr"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	counterFile := filepath.Join(dir, "calls.txt")
	stub := filepath.Join(dir, "wx-search-stub")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %q\nprintf '{\"ok\":true,\"source\":\"wechat\",\"keyword\":\"记账\",\"count\":1,\"items\":[{\"appid\":\"wx5e68e2e9055b6ebb\",\"name\":\"柚子记账\",\"username\":\"gh_test@app\",\"refer\":\"1万+人最近使用\"}],\"session\":\"reused\",\"cache_seconds\":600}\\n'\n", counterFile)
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	d.search.wechatExe = stub
	d.search.accountStore = store
	sources = d.SearchSources()
	if sources["wechat_available"] != true || sources["wechat_ready"] != true || sources["default_source"] != "wechat" {
		t.Fatalf("unexpected sources with wx-search: %+v", sources)
	}
	res, err := d.SearchOnlineMiniPrograms("记账", "wechat", 5)
	if err != nil {
		t.Fatal(err)
	}
	if res["source"] != "wechat" || res["hits"] != 1 {
		t.Fatalf("unexpected wechat result: %+v", res)
	}
	items := res["items"].([]map[string]any)
	if items[0]["appid"] != "wx5e68e2e9055b6ebb" || items[0]["kind"] != "mini_program" {
		t.Fatalf("unexpected wechat item: %+v", items[0])
	}
	// Repeat search hits 10-minute cache without invoking stub twice.
	res2, err := d.SearchOnlineMiniPrograms("记账", "wechat", 5)
	if err != nil || res2["cached"] != true {
		t.Fatalf("expected cached wechat result: %+v %v", res2, err)
	}
	calls, err := os.ReadFile(counterFile)
	if err != nil || len(strings.Fields(string(calls))) != 1 {
		t.Fatalf("expected 1 stub invocation, got %q (%v)", string(calls), err)
	}
}

func TestMacOnlineSearchMCP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(yybFixtureResponse())
	}))
	defer srv.Close()

	dir := t.TempDir()
	d := &MacDesktop{
		preview: macpreview.New(dir, dir),
		cfg:     config.New(filepath.Join(dir, "config.json")),
		project: localFixture(t, "本地示例", "wx1111111111111111"),
		dataDir: dir,
		search: macSearchState{
			yybEndpoint: srv.URL,
			yybHTTP:     srv.Client(),
		},
	}
	d.backend.ctx = context.Background()
	call := projectClient(t, d)

	// Default (omitted source) keeps local search behavior.
	localRes := call("search_mini_programs", map[string]any{"keyword": "本地示例"}, false)
	if localRes["source"] != "offline" || localRes["hits"] != float64(1) {
		t.Fatalf("expected local search default: %+v", localRes)
	}

	// Explicit yyb online search via MCP returns online AppIDs.
	onlineRes := call("search_mini_programs", map[string]any{"keyword": "美团", "source": "yyb", "limit": 2}, false)
	if onlineRes["source"] != "yyb" || onlineRes["hits"] != float64(2) {
		t.Fatalf("expected yyb search via MCP: %+v", onlineRes)
	}
	first := onlineRes["items"].([]any)[0].(map[string]any)
	if first["appid"] != "wxde8ac0a21135c07d" {
		t.Fatalf("unexpected MCP online item: %+v", first)
	}

	// Explicit limit=0 must be rejected consistently across online and offline sources.
	call("search_mini_programs", map[string]any{"keyword": "美团", "source": "yyb", "limit": 0}, true)
}

func TestMacOnlineSearchCacheBounded(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := &MacDesktop{search: macSearchState{now: func() time.Time { return now }}}
	for i := 0; i < macSearchCacheCap+12; i++ {
		now = now.Add(time.Second)
		d.putSearchCache("default", "yyb", fmt.Sprintf("kw-%d", i), []map[string]any{{"appid": "wx0123456789abcdef"}}, true, nil)
	}
	if len(d.search.cache) > macSearchCacheCap {
		t.Fatalf("cache grew past cap: %d > %d", len(d.search.cache), macSearchCacheCap)
	}
}

func TestMacOnlineSearchLiveYYB(t *testing.T) {
	if os.Getenv("WMPF_TEST_LIVE_SEARCH") != "1" {
		t.Skip("opt in to live online search")
	}
	d := &MacDesktop{}
	d.backend.ctx = context.Background()
	res, err := d.SearchOnlineMiniPrograms("美团", "yyb", 5)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := res["items"].([]map[string]any)
	if len(items) == 0 {
		t.Fatalf("expected live items, got %+v", res)
	}
	t.Logf("live yyb search returned %d items; first=%v (%v)", len(items), items[0]["appid"], items[0]["name"])
	res2, err := d.SearchOnlineMiniPrograms("美团", "yyb", 5)
	if err != nil || res2["cached"] != true {
		t.Fatalf("expected second live call to hit cache: %+v %v", res2, err)
	}
}

func TestMacOnlineSearchWechatTransferProxy(t *testing.T) {
	const secretKey = "top-secret-admin-key"
	var sawTransfer atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-admin-key") != secretKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/ilink/status":
			fmt.Fprint(w, `{"ok":true,"data":{"account":{"identity":"pcmgr:1","provider":"pcmgr","online":true}}}`)
		case "/api/ilink/transfer":
			sawTransfer.Store(true)
			fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected forwarded path: %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer upstream.Close()

	dir := t.TempDir()
	stub := filepath.Join(dir, "wx-search")
	// Verify child never receives WXAPKG_ADMIN_KEY, blocked routes return 404, and /api/ilink/transfer succeeds.
	script := `#!/bin/sh
if [ -n "$WXAPKG_ADMIN_KEY" ]; then
  echo '{"ok":false,"error":"leaked admin key"}'
  exit 1
fi
code=$(/usr/bin/curl -s -o /dev/null -w '%{http_code}' "$WX_DUMP_URL/api/ilink/account/launch-lease")
if [ "$code" != "404" ]; then
  echo "{\"ok\":false,\"error\":\"unexpected lease status $code\"}"
  exit 1
fi
tcode=$(/usr/bin/curl -s -o /dev/null -w '%{http_code}' -X POST "$WX_DUMP_URL/api/ilink/transfer")
if [ "$tcode" != "200" ]; then
  echo "{\"ok\":false,\"error\":\"unexpected transfer status $tcode\"}"
  exit 1
fi
echo '{"ok":true,"source":"wechat","keyword":"测试","count":1,"items":[{"appid":"wx7c86e0c731b9b8ef","name":"微信记账本"}],"session":"service","cache_seconds":600}'
`
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	d := &MacDesktop{
		dataDir: dir,
		search:  macSearchState{wechatExe: stub, accountStore: dir},
	}
	d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: upstream.URL, AdminKey: secretKey})
	d.accounts.adminKey = secretKey
	res, err := d.SearchOnlineMiniPrograms("测试", "wechat", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !sawTransfer.Load() || res["source"] != "wechat" || res["hits"] != 1 {
		t.Fatalf("unexpected proxy result: %+v sawTransfer=%v", res, sawTransfer.Load())
	}
}

func TestMacOnlineSearchDiskCachePersistence(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		json.NewEncoder(w).Encode(yybFixtureResponse())
	}))
	defer srv.Close()

	dir := t.TempDir()
	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }

	d1 := &MacDesktop{
		dataDir: dir,
		search:  macSearchState{yybEndpoint: srv.URL, yybHTTP: srv.Client(), now: clock},
	}
	res1, err := d1.SearchOnlineMiniPrograms("美团", "yyb", 5)
	if err != nil || res1["hits"] != 2 || hits.Load() != 1 {
		t.Fatalf("d1 search failed: res=%+v err=%v hits=%d", res1, err, hits.Load())
	}
	cacheFile := filepath.Join(dir, "desktop", "search_cache.json")
	fi, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatalf("expected persisted cache file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", fi.Mode().Perm())
	}

	// A brand new MacDesktop instance (simulating a fresh -mcp stdio process)
	// must hit the persisted cache with zero upstream calls.
	d2 := &MacDesktop{
		dataDir: dir,
		search:  macSearchState{yybEndpoint: srv.URL, yybHTTP: srv.Client(), now: clock},
	}
	res2, err := d2.SearchOnlineMiniPrograms("美团", "yyb", 5)
	if err != nil {
		t.Fatal(err)
	}
	if res2["cached"] != true || res2["hits"] != 2 || hits.Load() != 1 {
		t.Fatalf("expected cross-process disk cache hit: %+v hits=%d", res2, hits.Load())
	}
}

func TestMacSearchCacheMergeAndReplacementBounded(t *testing.T) {
	now := time.Now()
	d := &MacDesktop{dataDir: t.TempDir()}
	peer := &MacDesktop{dataDir: d.dataDir}
	for i := range macSearchCacheCap {
		d.putSearchCache("test", "yyb", fmt.Sprintf("local%d", i), nil, true, nil)
	}
	// A second process may replace the whole file without this GUI writing again.
	peer.search.cache = make(map[string]macCachedSearch)
	for i := range macSearchCacheCap {
		keyword := fmt.Sprintf("peer%d", i)
		peer.search.cache["test|yyb|"+keyword] = macCachedSearch{
			Source: "yyb", Keyword: keyword, Exhaustive: true, CreatedAt: now.Add(-time.Minute),
		}
	}
	peer.persistSearchCacheLocked()
	d.search.cacheLoaded = false
	if _, ok := d.getSearchCache("test", "yyb", "local0", 1); !ok {
		t.Fatal("newer in-memory results evicted by older disk entries")
	}
	if n := len(d.search.cache); n != macSearchCacheCap {
		t.Fatalf("after disk merge: %d entries", n)
	}
	d.putSearchCache("test", "yyb", "local1", nil, true, nil)
	if n := len(d.search.cache); n != macSearchCacheCap {
		t.Fatalf("refresh evicted unrelated result: %d entries", n)
	}
}

func TestMacSearchCacheIdleRelease(t *testing.T) {
	d := &MacDesktop{dataDir: t.TempDir()}
	// Persist one near-expiry entry and one fresh result. After the first read
	// there must be no further search/get/put operations to trigger cleanup.
	now := time.Now()
	peer := &MacDesktop{dataDir: d.dataDir}
	peer.search.cache = map[string]macCachedSearch{
		"test|yyb|old":   {CreatedAt: now.Add(-macSearchCacheTTL + 250*time.Millisecond), Exhaustive: true},
		"test|yyb|fresh": {CreatedAt: now, Exhaustive: true},
	}
	peer.persistSearchCacheLocked()
	if _, ok := d.getSearchCache("test", "yyb", "old", 1); !ok {
		t.Fatal("missing fresh disk result")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		d.search.mu.Lock()
		_, old := d.search.cache["test|yyb|old"]
		_, fresh := d.search.cache["test|yyb|fresh"]
		d.search.mu.Unlock()
		if !fresh {
			t.Fatal("unexpired result lost")
		}
		if !old {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("expired entry retained while idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
