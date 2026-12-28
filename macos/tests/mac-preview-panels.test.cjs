// Exercise the actual Wails panel code with an offline DOM/IPC stub, no WebView.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const source = readFileSync(join(__dirname, '../../native/cmd/workbench-gui/frontend/dist/js/mac-preview.js'), 'utf8');
const settle = () => new Promise(resolve => setImmediate(resolve));

function panels(boot = false) {
  const elements = new Map(), events = {}, timers = new Map(), intervals = new Set(), calls = [];
  function element() {
    const el = {
      value: '', dataset: {}, style: {}, children: [],
      selectedIndex: 0, options: [], closest: element, appendChild(item) { this.append(item); },
      classList: { contains: cls => cls === 'active' && !!el.active },
      click() { if (!this.disabled) return this.onclick?.({type: 'click'}); },
      append(...items) { this.children.push(...items); }, after() {},
      replaceChildren(...items) { this.children = items; }, addEventListener() {},
      querySelector: element, cloneNode: element,
    };
    return el;
  }
  function $(id) {
    if (!elements.has(id)) elements.set(id, Object.assign(element(), {id}));
    return elements.get(id);
  }
  const dynamicTab = element();
  dynamicTab.addEventListener = (name, fn, capture) => {
    if (name === 'click' && capture) dynamicTab.capture = fn;
  };
  function nav(name) {
    for (const id of ['page-search', 'page-dynamic', 'page-online', 'page-about', 'page-tools', 'page-accounts', 'page-overview']) {
      const page = $(id), active = id === 'page-' + name;
      if (!!page.active === active) continue;
      page.active = active;
      if (page.notify) queueMicrotask(page.notify);
    }
  }
  dynamicTab.onclick = () => { dynamicTab.capture?.(); nav('dynamic'); };
  const document = {
    hidden: false, createElement: element, querySelectorAll: () => [],
    querySelector: selector => selector === '.nav[data-page="dynamic"]' ? dynamicTab : element(),
    addEventListener(name, fn) { (events[name] ??= []).push(fn); },
  };
  class MutationObserver {
    constructor(fn) { this.fn = fn; }
    observe(el) { if (el.id) elements.set(el.id, el); el.notify = this.fn; }
  }
  const desktop = {};
  for (const [name, value] of Object.entries({
    SearchSources: { sources: [{id: 'yyb', name: '应用宝'}] }, LocalProjects: [],
    SampleProject: {Name: 'Sample', AppID: '', Title: '', Dir: '', Available: true},
    AnalysisTargetLabel: {name: 'Example'}, ScanRulesSummary: {enabled: 4}, HasScanReport: false,
    WarmHostInfo: {active: false}, RecentOnlineAppIDs: [], NetworkSelfCheck: undefined,
    OnlineStatusDelta: {Busy: true, Stage: 'running', PacketCount: 0},
  })) {
    desktop[name] = async () => { calls.push(name); return Array.isArray(value) ? [...value] : value; };
  }
  const env = {
    document, MutationObserver, $, nav, Option: class {}, status() {}, setSide() {}, logAppend() {},
    Image: class { style = {}; },
    setInterval(fn) { intervals.add(fn); return fn; },
    clearInterval(fn) { intervals.delete(fn); },
    window: {runtime: {EventsOn: document.addEventListener}},
    setTimeout(fn) { timers.set(fn, fn); return fn; },
    clearTimeout(id) { timers.delete(id); },
  };
  vm.runInNewContext(source, env);
  if (boot) {
    for (const [name, value] of Object.entries(initial)) desktop[name] = async () => value;
  } else {
    env.setupMacLibrary(desktop);
    env.setupMacAnalysis(desktop);
    env.setupMacOnline(desktop);
  }
  return {
    desktop, $, calls, timers, intervals, startup: snapshot => env.setupMacPreview(desktop, snapshot),
    listenerCount: name => events[name]?.length ?? 0,
    optionalUI() {
      const built = [], ids = [];
      let tags = 0;
      for (const id of ['page-search', 'page-dynamic', 'page-online', 'page-tools', 'page-accounts']) {
        const html = elements.get(id)?.innerHTML;
        if (!html) continue;
        built.push(id);
        tags += (html.match(/<[a-z][a-z0-9]*\b/g) || []).length;
        ids.push(...Array.from(html.matchAll(/ id="([^"]+)"/g), m => m[1]));
      }
      const handlers = ids.flatMap(id => Object.keys(elements.get(id) || {}).filter(k => k.startsWith('on'))).length;
      return {built, tags, handlers};
    },
    clickAnalysis() {
      dynamicTab.capture?.();
      return this.nav('dynamic');
    },
    emit: name => events[name].forEach(fn => fn()),
    async hide(hidden) {
      document.hidden = hidden;
      this.emit('visibilitychange');
      await settle();
    },
    async nav(name) {
      nav(name);
      await settle();
    },
    async tick() {
      const pending = [...timers.values()];
      timers.clear();
      pending.forEach(fn => fn());
      await settle();
    },
  };
}

test('no inactive-panel IPC on startup; programmatic navigation loads each panel', async () => {
  const p = panels();
  await settle();
  assert.deepEqual(p.calls, []);
  await p.nav('search');
  assert.deepEqual(p.calls.splice(0).sort(), ['LocalProjects', 'SampleProject', 'SearchSources']);
  await p.nav('dynamic');
  assert.deepEqual(p.calls.splice(0).sort(), ['AnalysisTargetLabel', 'HasScanReport', 'ScanRulesSummary']);
  assert.equal(p.$('analysisTarget').textContent, 'Example');
  await p.hide(true);
  await p.nav('online');
  assert.deepEqual(p.calls, []);
  await p.hide(false);
  assert.deepEqual(p.calls, ['WarmHostInfo', 'RecentOnlineAppIDs']);
});

test('no offscreen polling; the final state is fetched once when the user returns', async () => {
  const p = panels();
  await p.nav('online');
  await p.$('onlineTest').onclick();
  assert.equal(p.$('onlineHint').textContent, 'running');
  p.calls.length = 0;
  await p.nav('overview');
  for (let i = 0; i < 100; i++) p.emit('mac:online-dirty');
  await p.tick();
  assert.deepEqual(p.calls, []);
  await p.nav('online');
  await p.tick();
  assert.equal(p.calls.filter(c => c === 'OnlineStatusDelta').length, 1);
  await p.hide(true);
  await p.tick();
  let finalReads = 0;
  p.desktop.OnlineStatusDelta = async () => { finalReads++; return {Busy: false, Stage: 'done'}; };
  p.emit('mac:online-dirty');
  await p.hide(false);
  await p.tick();
  assert.equal(finalReads, 1);
  assert.equal(p.$('onlineHint').textContent, 'done');
  assert.equal(p.timers.size, 0);
});

test('an obsolete header cannot overwrite the panel after a second visit', async () => {
  const p = panels();
  let resolve;
  p.desktop.AnalysisTargetLabel = () => new Promise(done => { resolve = done; });
  await p.nav('dynamic');
  await p.nav('overview');
  p.desktop.AnalysisTargetLabel = async () => ({name: 'current'});
  await p.nav('dynamic');
  resolve({name: 'outdated'});
  await settle();
  assert.equal(p.$('analysisTarget').textContent, 'current');
});

test('in-flight hidden deltas do not advance cursors or lose the final change', async () => {
  const p = panels();
  await p.nav('online');
  let resolve;
  const cursors = [];
  p.desktop.OnlineStatusDelta = (...args) => {
    cursors.push(args);
    return new Promise(done => { resolve = done; });
  };
  const started = p.$('onlineTest').onclick();
  await settle();
  await p.nav('overview');
  resolve({Busy: true, Stage: 'hidden', PacketCount: 20});
  await started;
  assert.equal(p.timers.size, 0);
  await p.nav('online');
  await p.tick();
  assert.deepEqual(cursors, [[0, 0], [0, 0]]);
  for (let i = 0; i < 100; i++) p.emit('mac:online-dirty');
  assert.equal(p.timers.size, 0);
  resolve({Busy: true, Stage: 'visible', PacketCount: 21});
  await settle();
  assert.equal(p.timers.size, 1);
  await p.tick();
  assert.deepEqual(cursors, [[0, 0], [0, 0], [21, 0]]);
  resolve({Busy: false, Stage: 'done'});
  await settle();
  assert.equal(p.$('onlineHint').textContent, 'done');
  assert.equal(p.timers.size, 0);
});

test('a quick return while start is pending does not read a previous job', async () => {
  const p = panels();
  await p.nav('online');
  let resolve;
  p.desktop.NetworkSelfCheck = () => new Promise(done => { resolve = done; });
  const started = p.$('onlineTest').onclick();
  await p.nav('overview');
  await p.nav('online');
  await p.tick();
  assert.ok(!p.calls.includes('OnlineStatusDelta'));
  resolve();
  await started;
  assert.equal(p.$('onlineHint').textContent, 'running');
});

test('a tab click loads once; a second click on the current tab explicitly refreshes', async () => {
  const p = panels();
  await p.clickAnalysis();
  assert.equal(p.calls.filter(c => c === 'AnalysisTargetLabel').length, 1);
  await p.clickAnalysis();
  assert.equal(p.calls.filter(c => c === 'AnalysisTargetLabel').length, 2);
});

test('HAR panel uses a bounded preview but reports the full count', async () => {
  const p = panels();
  p.desktop.ImportHARPreview = async () => ({
    total_har_entries: 10000, confirmed_count: 0, live_only_count: 10000,
    live_only: Array(60).fill({method: 'GET', url: 'https://example.test/home', count: 1}),
  });
  await p.nav('dynamic');
  await p.$('importMacHAR').onclick();
  const rows = p.$('macHARResult').children;
  assert.equal(rows.length, 62);
  assert.match(rows[1].textContent, /10000.*60/);
});

const initial = {
  HasAccountService: false, Architecture: 'arm64', PreviewEngine: 'webkit',
  PreviewStatus: {Running: false, Ready: false, SessionID: ''},
  DisplayProject: {Dir: '/fixture', Name: 'Local project'},
  PreviewEndpoint: '', Icon: 'data:image/png;base64,AA==', Version: '2.0',
};

test('cold startup waits for the whole first screen in one parallel round; optional panels load on demand', async () => {
  const p = panels(true);
  const pending = [], rounds = [];
  for (const [name, result] of Object.entries(initial)) {
    p.desktop[name] = () => new Promise(resolve => {
      pending.push({name, finish: () => resolve(result)});
    });
  }
  let ready = false;
  const startup = p.startup().then(() => { ready = true; });
  await settle();
  while (pending.length) {
    assert.equal(ready, false);
    const batch = pending.splice(0);
    rounds.push(batch.map(item => item.name).sort());
    batch.forEach(item => item.finish());
    await settle();
  }
  await startup;
  assert.deepEqual(rounds, [['Architecture', 'DisplayProject', 'HasAccountService', 'PreviewEngine', 'PreviewStatus']]);
  assert.equal(p.$('projectTitle').textContent, 'Local project');
  assert.equal(p.$('previewState').textContent, '空闲');
  assert.equal(p.$('previewEngine').value, 'webkit');
  assert.equal(p.$('startPreview').disabled, false);
  assert.equal(typeof p.$('startPreview').onclick, 'function');
  await p.nav('tools');
  assert.deepEqual(pending.map(r => r.name), ['PreviewEndpoint']);
  pending.shift().finish();
  await settle();
  assert.equal(p.$('previewEndpoint').textContent, '服务已关闭');
  await p.nav('about');
  assert.deepEqual(pending.map(r => r.name).sort(), ['Icon', 'Version']);
  pending.splice(0).forEach(item => item.finish());
  await settle();
  assert.equal(p.$('versionPill').textContent, 'v2.0');
  assert.equal(p.$('aboutLogo').children.length, 1);
  await p.nav('overview');
  await p.nav('about');
  assert.equal(pending.length, 0);
});

test('account restoration is independent of a slow project; startup changes are not lost', async () => {
  const p = panels(true);
  let restored = 0, resolveProject;
  p.desktop.HasAccountService = async () => true;
  p.desktop.HasSavedAccount = async () => true;
  p.desktop.StartAccountService = async () => { restored++; return {}; };
  p.desktop.DisplayProject = () => new Promise(done => { resolveProject = done; });
  const startup = p.startup();
  await settle();
  assert.equal(restored, 1);
  p.desktop.PreviewStatus = async () => ({Running: true, Stage: 'starting', SessionID: 's'});
  p.desktop.DisplayProject = async () => ({Dir: '/active', Name: 'New session'});
  p.emit('mac:preview-status');
  resolveProject(initial.DisplayProject);
  await startup;
  assert.equal(p.$('projectTitle').textContent, 'New session');
  assert.equal(p.$('previewState').textContent, '启动中');
  assert.equal(p.$('startPreview').disabled, true);
  assert.equal(p.$('stopPreview').disabled, false);
  assert.equal(restored, 1);
});

test('a stopped preview releases all route options and their event handlers', async () => {
  const p = panels(true);
  const routes = Array.from({length: 1000}, (_, i) => ({path: 'pages/' + i}));
  p.desktop.PreviewStatus = async () => ({Running: true, Ready: true, Route: routes[0].path, SessionID: 's'});
  p.desktop.PreviewRoutes = async () => routes;
  await p.startup();
  assert.equal(p.$('routeTarget').children.length, routes.length);
  assert.equal(typeof p.$('routeTarget').onchange, 'function');
  p.desktop.PreviewStatus = async () => initial.PreviewStatus;
  p.desktop.StopPreview = async () => {};
  await p.$('stopPreview').onclick();
  assert.equal(p.$('routeTarget').children.length, 0);
  assert.equal(p.$('routeTarget').onchange, null);
  assert.equal(p.$('routeMethod').onchange, null);
});

test('only a visible running preview has a periodic fallback timer', async () => {
  const p = panels(true);
  await p.startup();
  assert.equal(p.intervals.size, 0);
  p.desktop.PreviewStatus = async () => ({Running: true, SessionID: 's'});
  p.emit('mac:preview-status');
  await p.tick();
  assert.equal(p.intervals.size, 1);
  await p.hide(true);
  assert.equal(p.intervals.size, 0);
  await p.hide(false);
  assert.equal(p.intervals.size, 1);
  p.desktop.PreviewStatus = async () => initial.PreviewStatus;
  p.emit('mac:preview-status');
  await p.tick();
  assert.equal(p.intervals.size, 0);
});

test('the five optional panels build no controls at boot and mount once when visible', async () => {
  const p = panels(true);
  p.desktop.HasAccountService = async () => true;
  p.desktop.HasSavedAccount = async () => true;
  let restored = 0;
  p.desktop.StartAccountService = async () => { restored++; return {Nickname: 'Example', Online: true}; };
  await p.startup();
  await settle();
  assert.equal(restored, 1);
  assert.deepEqual(p.optionalUI(), {built: [], tags: 0, handlers: 0});
  assert.equal(p.listenerCount('mac:online-dirty'), 0);
  await p.hide(true);
  await p.nav('online');
  assert.deepEqual(p.optionalUI().built, []);
  await p.hide(false);
  assert.deepEqual(p.optionalUI().built, ['page-online']);
  const stop = p.$('onlineStop').onclick;
  for (const name of ['accounts', 'dynamic', 'tools', 'search', 'online']) {
    await p.nav(name);
  }
  assert.equal(p.optionalUI().built.length, 5);
  assert.equal(p.listenerCount('mac:online-dirty'), 1);
  assert.equal(p.$('onlineStop').onclick, stop);
  assert.equal(p.$('macAccountStatus').textContent, 'Example · 在线');
  assert.equal(restored, 1);
});

test('opening accounts while restoration is in flight shares the operation and reports errors', async () => {
  const p = panels(true);
  p.desktop.HasAccountService = async () => true;
  p.desktop.HasSavedAccount = async () => true;
  let starts = 0, fail;
  p.desktop.StartAccountService = () => new Promise((resolve, reject) => { starts++; fail = reject; });
  await p.startup();
  await p.nav('accounts');
  assert.equal(p.$('macAccountStart').disabled, true);
  fail(new Error('fixture unavailable'));
  await settle();
  assert.match(p.$('macAccountStatus').textContent, /fixture unavailable/);
  assert.equal(p.$('macAccountStart').disabled, false);
  await p.nav('overview');
  await p.nav('accounts');
  assert.equal(starts, 1);
  p.desktop.StartAccountService = async () => ({Nickname: 'Retry'});
  await p.$('macAccountStart').click();
  assert.match(p.$('macAccountStatus').textContent, /Retry/);
});

function button(root, name) {
  if (root.textContent === name && typeof root.onclick === 'function') return root;
  for (const child of root.children) {
    const found = button(child, name);
    if (found) return found;
  }
}

test('first use of a search result fills online controls and navigation mounts analysis', async () => {
  const p = panels(true);
  p.desktop.HasAccountService = async () => true;
  const appid = 'wx1234567890abcdef';
  p.desktop.SearchOnlineMiniPrograms = async () => ({items: [{appid, name: 'Example'}]});
  await p.startup();
  await p.nav('search');
  p.$('macOnlineKeyword').value = 'Example';
  await p.$('macOnlineSearchBtn').click();
  assert.deepEqual(p.optionalUI().built, ['page-search']);
  await button(p.$('macOnlineResults'), '填入联调').click();
  await settle();
  assert.equal(p.$('page-online').active, true);
  assert.equal(p.$('onlineId').value, appid);
  assert.equal(p.$('onlineConsent').checked, false);
  assert.equal(p.$('onlineLaunch').disabled, true);
  p.desktop.UnpackLatestOnlineRelease = async () => ({file_count: 1});
  await p.$('onlineUnpackAudit').click();
  await settle();
  assert.equal(p.$('page-dynamic').active, true);
  assert.equal(p.$('analysisTarget').textContent, 'Example');
});

test('without account tools the library still opens projects and starts previews', async () => {
  const p = panels(true);
  let starts = 0;
  p.desktop.SearchOnlineMiniPrograms = async () => ({items: [{appid: 'wx1234567890abcdef'}]});
  p.desktop.UseSample = async () => { p.desktop.DisplayProject = p.desktop.SampleProject; };
  p.desktop.StartPreview = async () => { starts++; };
  await p.startup();
  await p.nav('search');
  p.$('macOnlineKeyword').value = 'Example';
  await p.$('macOnlineSearchBtn').click();
  assert.equal(button(p.$('macOnlineResults'), '填入联调'), undefined);
  await button(p.$('macResults'), '启动预览').click();
  await settle();
  assert.equal(p.$('page-overview').active, true);
  assert.equal(p.$('projectTitle').textContent, 'Sample');
  assert.equal(starts, 1);
});

test('no saved account means manual start only, even on first panel load', async () => {
  const p = panels(true);
  let starts = 0;
  p.desktop.HasAccountService = async () => true;
  p.desktop.HasSavedAccount = async () => false;
  p.desktop.StartAccountService = async () => { starts++; return {}; };
  await p.startup();
  await p.nav('accounts');
  assert.equal(starts, 0);
  assert.equal(p.$('macAccountStart').disabled, false);
  await p.$('macAccountStart').click();
  assert.equal(starts, 1);
});

const fresh = {
  architecture: 'x86_64', preferredEngine: 'auto', hasAccountService: false,
  firstStatus: {Running: false, Ready: false, SessionID: ''},
  firstProject: {Dir: '', Name: 'Bundled sample'},
};

function traceBootstrap(p) {
  const calls = [];
  for (const name of ['Architecture', 'DisplayProject', 'HasAccountService', 'PreviewEngine', 'PreviewStatus']) {
    const read = p.desktop[name];
    p.desktop[name] = async () => { calls.push(name); return read(); };
  }
  return calls;
}

test('a complete first-response snapshot skips the five getters, including an explicit false', async () => {
  const p = panels(true);
  const calls = traceBootstrap(p);
  await p.startup(fresh);
  assert.deepEqual(calls, []);
  assert.equal(p.$('brandSub').textContent, 'macOS · X86_64');
  assert.equal(p.$('previewEngine').value, 'auto');
  assert.equal(p.$('projectTitle').textContent, 'Bundled sample');
  assert.equal(p.$('sampleProject').hidden, true);
  assert.equal(p.$('startPreview').disabled, false);
  assert.equal(typeof p.$('startPreview').onclick, 'function');
});

test('a partial snapshot is discarded as a whole, falling back to the live getters', async () => {
  for (const invalid of [
    {architecture: ''}, {preferredEngine: undefined}, {hasAccountService: null},
    {firstProject: {}}, {firstStatus: null}, {firstStatus: {Running: false}},
  ]) {
    const p = panels(true);
    const calls = traceBootstrap(p);
    await p.startup({...fresh, ...invalid});
    assert.deepEqual(calls.sort(), ['Architecture', 'DisplayProject', 'HasAccountService', 'PreviewEngine', 'PreviewStatus']);
    assert.equal(p.$('projectTitle').textContent, 'Local project');
  }
});

test('a snapshot still restores saved accounts and yields to a startup status change', async () => {
  const p = panels(true);
  let restored = 0;
  p.desktop.HasSavedAccount = async () => true;
  p.desktop.StartAccountService = async () => { restored++; return {}; };
  p.desktop.PreviewStatus = async () => ({Running: true, Ready: false, SessionID: 'new'});
  p.desktop.DisplayProject = async () => ({Dir: '/new', Name: 'New session'});
  const calls = traceBootstrap(p);
  const ready = p.startup({...fresh, hasAccountService: true});
  p.emit('mac:preview-status');
  await ready;
  await settle();
  assert.deepEqual(calls, ['PreviewStatus', 'DisplayProject']);
  assert.equal(restored, 1);
  assert.equal(p.$('projectTitle').textContent, 'New session');
  assert.equal(p.$('startPreview').disabled, true);
  assert.equal(p.$('stopPreview').disabled, false);
});

test('account keepalive button calls CheckAccount and displays returned note', async () => {
  const p = panels(true);
  let checked = 0;
  p.desktop.HasAccountService = async () => true;
  p.desktop.HasSavedAccount = async () => true;
  p.desktop.StartAccountService = async () => ({
    Nickname: '管家', Online: true, Provider: 'pcmgr',
    Channels: [{id: 'pcmgr', name: '电脑管家', available: true, default: true}],
  });
  p.desktop.CheckAccount = async () => {
    checked++;
    return {
      Nickname: '管家', Online: false, Provider: 'pcmgr',
      Note: '登录已失效，请重新扫码',
      Channels: [{id: 'pcmgr', name: '电脑管家', available: true, default: true}],
    };
  };
  await p.startup();
  await p.nav('accounts');
  await settle();
  assert.equal(p.$('macAccountStatus').textContent, '管家 · 在线');
  assert.equal(p.$('macAccountCheck').disabled, false);
  await p.$('macAccountCheck').click();
  assert.equal(checked, 1);
  assert.equal(p.$('macAccountStatus').textContent, '管家 · 离线 · 登录已失效，请重新扫码');
});
