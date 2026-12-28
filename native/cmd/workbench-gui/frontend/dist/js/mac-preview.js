// Shared Workbench navigation, theme, log view and About page. macOS exposes only
// the native operations available in this build.
async function setupMacNavigation(desktop, hasAccountService = desktop.HasAccountService()) {
  const visible = new Set(['overview', 'search', 'dynamic', 'tools', 'logs', 'about']);
  let fillOnline;
  if (await hasAccountService) {
    visible.add('accounts');
    visible.add('online');
    fillOnline = setupMacOnline(desktop);
    setupMacAccounts(desktop);
  }
  for (const button of document.querySelectorAll('.nav')) {
    if (!visible.has(button.dataset.page)) {
      button.remove();
    } else if (button.dataset.page === 'dynamic') {
      button.dataset.short = '分析';
      const label = button.querySelector('.navText');
      if (label) label.textContent = '静态分析';
    }
  }
  return fillOnline;
}

// A reload or an older host may not have the complete first-response snapshot.
// Use one source for all five fields, never a mix of live and initial state.
function completeMacSnapshot(s) {
  return typeof s?.architecture === 'string' && s.architecture.length > 0 &&
    ['auto', 'webkit', 'wmpf'].includes(s.preferredEngine) &&
    typeof s.hasAccountService === 'boolean' &&
    typeof s.firstStatus?.Running === 'boolean' && typeof s.firstStatus.Ready === 'boolean' &&
    typeof s.firstStatus.SessionID === 'string' &&
    typeof s.firstProject?.Dir === 'string' && typeof s.firstProject.Name === 'string';
}

async function setupMacPreview(desktop, initial) {
  // Subscribe before requesting the snapshot: a project read can outlive a
  // session change. Never use an event payload as an ordered status stream.
  let booting = true, startupChanged = false, eventRefreshQueued = false;
  if (window.runtime && typeof window.runtime.EventsOn === 'function') {
    window.runtime.EventsOn('mac:preview-status', () => {
      if (booting) startupChanged = true;
      else schedulePreviewRefresh();
    });
  }
  const snapshot = completeMacSnapshot(initial) ? initial : null;
  const [architecture, preferredEngine, firstStatus, firstProject, fillOnline] = await Promise.all([
    snapshot?.architecture ?? desktop.Architecture(),
    snapshot?.preferredEngine ?? desktop.PreviewEngine(),
    snapshot?.firstStatus ?? desktop.PreviewStatus(),
    snapshot?.firstProject ?? desktop.DisplayProject(),
    setupMacNavigation(desktop, snapshot?.hasAccountService),
  ]);
  $('brandSub').textContent = 'macOS · ' + architecture.toUpperCase();
  $('page-overview').innerHTML = `
    <h1 class="pageTitle">本地预览</h1>
    <p class="subtitle">在独立窗口预览本地小程序。自动模式优先使用 WMPF，微信运行中或缺少组件时改用 WebKit。</p>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle" id="projectTitle">内置计数示例</h2>
          <div class="muted" id="projectHint" style="overflow-wrap:anywhere">点击页面按钮，检查渲染与鼠标交互。</div>
        </div>
        <button id="sampleProject" hidden>使用示例</button>
        <button id="chooseProject">选择项目…</button>
      </div>
      <div class="row" style="margin-top:20px">
        <select id="previewEngine" aria-label="预览引擎">
          <option value="auto">自动选择引擎</option>
          <option value="wmpf">WMPF</option>
          <option value="webkit">WebKit</option>
        </select>
        <button class="primary" id="startPreview">启动预览</button>
        <button id="stopPreview" disabled>停止预览</button>
        <button id="toggleWindow" hidden>隐藏窗口</button>
        <span id="previewInfo" class="muted" role="status"></span>
      </div>
    </section>
    <div class="metrics">
      <div class="metric"><div class="k">运行时</div><div class="v" id="previewState">空闲</div></div>
      <div class="metric"><div class="k">窗口标识</div><div class="v" id="previewWidget">—</div></div>
      <div class="metric"><div class="k">页面尺寸</div><div class="v" id="previewSize">—</div></div>
      <div class="metric"><div class="k">页面点击</div><div class="v" id="previewClicks">—</div></div>
    </div>
    <div class="card">
      <div class="row">
        <span class="muted">当前页面</span>
        <code id="previewRoute" class="grow" style="overflow-wrap:anywhere">—</code>
        <span class="muted" id="previewDepth"></span>
      </div>
      <div id="routeControls" hidden>
        <div class="row" style="margin-top:14px">
          <select id="routeTarget" class="grow" aria-label="目标页面" style="max-width:100%"></select>
          <input id="routeQuery" class="grow" aria-label="页面参数" placeholder="可选参数，如 count=12" autocomplete="off" spellcheck="false">
          <select id="routeMethod" aria-label="跳转方式">
            <option value="navigateTo">打开新页</option>
            <option value="redirectTo">替换当前页</option>
            <option value="switchTab">切换标签页</option>
            <option value="reLaunch">清空栈并打开</option>
          </select>
          <button id="navigatePreview" class="primary">跳转</button>
        </div>
        <div class="muted" id="routeFeedback" role="status"></div>
      </div>
    </div>
    <section class="card" id="sdkCheck" hidden>
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle">正式启动接口检测</h2>
          <div id="sandboxLogin" class="muted"></div>
        </div>
        <button id="checkSampleLaunch">检测 LaunchApplet</button>
      </div>
      <p class="muted" role="status" id="sampleResult"></p>
    </section>
    <div class="card">
      <h2 class="sectionTitle">预览说明</h2>
      <p>可选择微信开发者工具项目或含 app.json 的源码目录。WebKit 无需安装或退出微信。</p>
      <p class="muted">支持多页跳转、本地自定义组件、WXML 模板和本地 require。修改源码后请重新启动预览。</p>
      <p class="muted">本地预览不使用扫码账号，网络请求仅作模拟。含账号组件的版本可在「线上联调」单独启动正式版。</p>
    </div>`;
  watchMacPage($('page-tools'), page => mountMacTools(page, desktop));
  watchMacPage($('page-about'), () => mountMacAbout(desktop));
  let pending = false, last = '', project = '';
  let generation = 0, rendered = '', active = null;
  let checkedSession = '', checkError = '';
  let safetyTimer = null;
  function syncSafetyTimer() {
    if (!active?.Running || document.hidden) {
      clearInterval(safetyTimer);
      safetyTimer = null;
    } else if (safetyTimer === null) {
      safetyTimer = setInterval(() => {
        if (!pending && !document.hidden) update().catch(e => status(String(e), 'bad'));
      }, 3000);
    }
  }
  function showSDKCheck(s) {
    $('sdkCheck').hidden = !(s.Ready && s.BuiltIn && s.Engine === 'wmpf');
    if ($('sdkCheck').hidden) return;
    const checked = s.SessionID === checkedSession;
    const code = s.SampleLaunchCode;
    $('checkSampleLaunch').disabled = pending || !s.AppletManagerV3 || checked || !!code;
    const auth = {manual: '未登录，需手动登录', auto_required: '未登录，需自动登录', logged_in: '已登录'};
    $('sandboxLogin').textContent = '预览沙盒 · ' + (auth[s.login] || '登录状态未知');
    const reasons = {'0': 'SDK 返回成功，尚未核实正式小程序窗口', '100': '小程序管理器未初始化',
      '101': '沙盒未登录，正式小程序未启动', '102': '启动参数无效', '103': '启动配置格式错误',
      '104': '登录组件未初始化', '304': '没有启动权限'};
    $('sampleResult').textContent = code
      ? 'LaunchApplet 返回 ' + code + ' · ' + (reasons[code] || '请核对 SDK 返回码')
      : !s.AppletManagerV3 ? '当前运行时未提供 IAppletManagerV3。'
      : checked ? checkError || '等待 SDK 回调…'
      : '仅用 touristappid 离线检测一次。正式启动需要登录和授权，本地预览可独立运行。';
  }
  function loadRoutes(s, routes) {
    const target = $('routeTarget');
    target.replaceChildren(...routes.map(r => new Option(r.tab ? r.path + ' · 标签页' : r.path, r.path)));
    target.value = routes.find(r => r.path !== s.Route)?.path || s.Route;
    const method = $('routeMethod');
    const query = $('routeQuery');
    method.onchange = () => {
      query.disabled = method.value === 'switchTab';
      if (query.disabled) query.value = '';
    };
    target.onchange = () => {
      const tab = routes[target.selectedIndex].tab;
      for (const opt of method.options) {
        opt.disabled = tab ? ['navigateTo', 'redirectTo'].includes(opt.value) : opt.value === 'switchTab';
      }
      query.value = '';
      method.value = tab ? 'switchTab' : 'navigateTo';
      method.onchange();
    };
    target.onchange();
    $('routeFeedback').textContent = '';
  }
  function showProject(row) {
    const dir = row.Dir;
    project = dir;
    $('sampleProject').hidden = !dir;
    $('projectTitle').textContent = row.Name || dir.split('/').pop() || '内置计数示例';
    $('projectHint').textContent = dir || '点击页面按钮，检查渲染与鼠标交互。';
  }
  function render(s) {
    const key = JSON.stringify([project, pending, s]);
    if (rendered === key) return;
    rendered = key;
    active = s;
    syncSafetyTimer();
    showSDKCheck(s);
    const label = s.Error ? '预览失败' : s.Hidden ? '已隐藏' : s.Ready ? '已就绪' : s.Running ? '启动中' : '空闲';
    $('toggleWindow').hidden = !s.Ready;
    $('toggleWindow').textContent = s.Hidden ? '显示窗口' : '隐藏窗口';
    $('toggleWindow').disabled = pending;
    $('routeControls').hidden = !s.Ready;
    $('navigatePreview').disabled = pending || s.Hidden;
    if (s.Hidden) $('routeFeedback').textContent = '显示窗口后可以跳转';
    else if ($('routeFeedback').textContent === '显示窗口后可以跳转') $('routeFeedback').textContent = '';
    const kind = s.Error ? 'bad' : s.Ready ? 'ok' : s.Running ? 'loading' : '';
    $('previewState').textContent = label;
    $('previewWidget').textContent = s.WidgetID || '—';
    $('previewSize').textContent = s.Ready ? s.Width + ' × ' + s.Height : '—';
    $('previewRoute').textContent = s.Ready ? s.Route : '—';
    $('previewDepth').textContent = s.Ready ? '页面栈深度 ' + s.Depth : '';
    $('previewClicks').textContent = s.Ready ? s.Clicks : '—';
    const engine = {webkit: 'WebKit', wmpf: 'WMPF'}[s.Engine] || '预览';
    const reasons = {bootstrap: 'WMPF 初始化失败', busy: '微信或其他宿主正在运行', missing: '未找到 WMPF 组件', process_check: '无法确认微信运行状态'};
    const capability = s.Engine === 'webkit'
      ? ['WebKit', reasons[s.Fallback]].filter(Boolean).join(' · ')
      : s.AppletManagerV3 ? '已检测到 IAppletManagerV3' : '未检测到 IAppletManagerV3';
    $('previewInfo').textContent = s.Error || (s.Ready ? capability : s.Running ? s.Stage + '…' : '');
    $('previewInfo').style.color = s.Error ? 'var(--bad)' : '';
    $('sideTargetValue').textContent = $('projectTitle').textContent;
    $('sideTargetMeta').textContent = s.Ready ? engine + ' · ' + s.WidgetID : label;
    setSide(kind, engine + ' · ' + label);
    for (const id of ['startPreview', 'chooseProject', 'sampleProject', 'previewEngine']) $(id).disabled = pending || s.Running;
    $('stopPreview').disabled = pending || !s.Running;
    const message = s.Error || (s.Ready ? label + ' · ' + capability : s.Stage || label);
    if (message !== last) {
      last = message;
      status('本地预览 · ' + message, kind);
      logAppend(engine + ' · ' + message);
    }
  }
  async function update(snapshot, projectRow) {
    const seq = ++generation;
    const s = snapshot ?? await desktop.PreviewStatus();
    if (seq !== generation) return;
    const changed = !active || s.SessionID !== active.SessionID || s.Running !== active.Running;
    const needsRoutes = s.Ready && (!active?.Ready || active.SessionID !== s.SessionID);
    const [row, login, routes] = await Promise.all([
      projectRow ?? (changed ? desktop.DisplayProject() : null),
      s.Ready && s.BuiltIn && s.Engine === 'wmpf' ? desktop.SandboxLogin() : null,
      needsRoutes ? desktop.PreviewRoutes(s.SessionID) : null,
    ]);
    if (seq !== generation) return;
    if (row) showProject(row);
    if (login !== null) s.login = login;
    if (routes) loadRoutes(s, routes);
    else if (!s.Ready && active?.Ready) {
      // The hidden selector and its change handler both retain the route list.
      $('routeTarget').replaceChildren();
      $('routeTarget').onchange = $('routeMethod').onchange = null;
      $('routeQuery').value = '';
      $('routeFeedback').textContent = '';
    }
    render(s);
  }
  function action(id, run) {
    $(id).onclick = async () => {
      if (pending) return;
      pending = true;
      generation++;
      $(id).disabled = true;
      try { await run(); }
      catch (e) { status(String(e), 'bad'); logAppend(String(e)); }
      finally { pending = false; rendered = ''; await update(); }
    };
  }
  action('chooseProject', async () => {
    const dir = await desktop.PickProject();
    if (!dir) return;
    showProject(await desktop.DisplayProject());
  });
  action('sampleProject', async () => {
    await desktop.UseSample();
    showProject(await desktop.DisplayProject());
  });
  setupMacLibrary(desktop, async (row, start) => {
    if (row) await desktop.SelectLocalProject(row.ID);
    else await desktop.UseSample();
    showProject(await desktop.DisplayProject());
    await update();
    nav('overview');
    if (start) $('startPreview').click();
  }, fillOnline);
  setupMacAnalysis(desktop);
  const engineSelect = $('previewEngine');
  engineSelect.value = preferredEngine;
  engineSelect.onchange = async () => {
    pending = true;
    generation++;
    engineSelect.disabled = true;
    try { await desktop.SetPreviewEngine(engineSelect.value); }
    catch (e) { engineSelect.value = await desktop.PreviewEngine(); status(String(e), 'bad'); }
    finally { pending = false; rendered = ''; await update(); }
  };
  action('startPreview', () => desktop.StartPreview());
  action('stopPreview', () => desktop.StopPreview());
  action('toggleWindow', () => desktop.HidePreview(active.SessionID, !active.Hidden));
  action('checkSampleLaunch', async () => {
    checkedSession = active.SessionID;
    checkError = '';
    showSDKCheck(active);
    try { await desktop.CheckSampleLaunch(checkedSession); }
    catch (e) { checkError = String(e); throw e; }
  });
  action('navigatePreview', async () => {
    const query = $('routeQuery').value.trim().replace(/^\?/, '');
    const path = $('routeTarget').value + (query ? '?' + query : '');
    $('routeFeedback').textContent = '等待页面就绪…';
    try {
      const result = await desktop.NavigatePreview(active.SessionID, path, $('routeMethod').value);
      $('routeFeedback').textContent = '';
      logAppend('已打开本地页面 · ' + result.Route);
    } catch (e) {
      $('routeFeedback').textContent = String(e);
    }
  });
  if (!startupChanged) {
    try { await update(firstStatus, firstProject); }
    catch (e) { if (!startupChanged) throw e; }
  }
  if (startupChanged) {
    startupChanged = false;
    await update();
  }
  booting = false;
  if (startupChanged) schedulePreviewRefresh();
  function schedulePreviewRefresh() {
    if (eventRefreshQueued || pending || document.hidden) return;
    eventRefreshQueued = true;
    setTimeout(() => {
      eventRefreshQueued = false;
      if (!pending && !document.hidden) update().catch(e => status(String(e), 'bad'));
    }, 60);
  }
  document.addEventListener('visibilitychange', () => {
    syncSafetyTimer();
    if (!document.hidden && !pending) update().catch(e => status(String(e), 'bad'));
  });
}

// nav() also runs without a button click (for example after choosing a result).
// Observe its active class, rather than fetching every panel during startup.
function macPageVisible(page) {
  return !document.hidden && page.classList.contains('active');
}

// Keep only the page shell until first use. A mounted panel owns its controls
// and subscriptions for the rest of the window's lifetime.
function watchMacPage(page, create) {
  let shown = false, panel;
  const mount = () => panel ??= create(page);
  function sync() {
    const visible = macPageVisible(page);
    if (visible === shown) return;
    shown = visible;
    if (shown) mount().show?.();
    else panel?.hide?.();
  }
  // A click on the selected tab still acts as a manual refresh. Capture it
  // before nav() changes the class so a new selection only loads once.
  const tab = document.querySelector('.nav[data-page="' + page.id.slice(5) + '"]');
  tab?.addEventListener('click', () => {
    if (shown && macPageVisible(page)) mount().show?.();
  }, true);
  new MutationObserver(sync).observe(page, {attributes: true, attributeFilter: ['class']});
  document.addEventListener('visibilitychange', sync);
  sync();
  return mount;
}

function mountMacTools(page, desktop) {
  page.innerHTML = `
    <h1 class="pageTitle">MCP 工具</h1>
    <p class="subtitle">客户端可以查看可见页面文字和数据摘要、点击按钮或切换页面。仅向可信客户端提供配置。</p>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle">共享桌面预览 · HTTP</h2>
          <div class="muted" id="previewEndpoint" role="status"></div>
        </div>
        <button id="toggleMacHTTP" class="primary">开启服务</button>
        <button id="copyMacHTTP" disabled>复制 HTTP 配置</button>
      </div>
      <p class="muted">只允许本机访问。配置含访问令牌，请仅粘贴至可信客户端。关闭服务会断开连接，保留当前窗口。</p>
    </section>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle">独立预览 · stdio</h2>
          <div class="muted">复制当前项目的启动配置。连接前请先停止已有预览。</div>
        </div>
        <button id="copyMacStdio">复制 stdio 配置</button>
      </div>
    </section>
    <section class="card">
      <h2 class="sectionTitle">本地项目工具（25 个）</h2>
      <p><code>login_status</code>　读取预览沙盒的登录状态与账号服务运行概况，不泄露账号凭据。</p>
      <p><code>search_mini_programs</code> · <code>get_app_detail</code>　搜索本地项目，或通过 <code>source=yyb</code> / <code>wechat</code> 在线检索小程序并获取 AppID</p>
      <p><code>launch</code>　按 AppID 和可选的 project_id 打开指定页面，内置示例使用 touristappid。</p>
      <p><code>runtime_status</code> · <code>set_window_visibility</code> · <code>close_runtime</code>　管理会话、窗口与热宿主概况</p>
      <p><code>route.list</code> · <code>route.navigate</code>　查看或跳转到项目声明的页面</p>
      <p><code>applet.recon</code> · <code>applet.inspect</code> · <code>applet.screenshot</code>　一键侦察、页面元素树与原生 PNG 窗口截图</p>
      <p><code>applet.act</code> · <code>applet.batch</code> · <code>applet.trace</code>　点击、滚动、跳转、返回与操作轨迹</p>
      <p><code>console.list</code> · <code>wxapi.list</code>　读取运行期 console 日志与 wx.* API 调用记录</p>
      <p><code>unpack_wxapkg</code>　在受控拉包或共享目录内解密解包 .wxapkg（支持分包合并、app-service.js 拆模块与格式化），生成只读 project_id 衔接静态审计</p>
      <p><code>extract_api_surface</code>　静态提取候选 URL、wx 网络调用、云函数与页面图谱</p>
      <p><code>scan.rules</code> · <code>scan.run</code> · <code>scan.report</code>　管理敏感信息规则、扫描本地源码并生成报告</p>
      <p><code>preview_start</code> · <code>preview_status</code> · <code>preview_stop</code>　快速预览</p>
    </section>`;
  async function refreshEndpoint() {
    const endpoint = await desktop.PreviewEndpoint();
    $('previewEndpoint').textContent = endpoint || '服务已关闭';
    $('toggleMacHTTP').textContent = endpoint ? '关闭服务' : '开启服务';
    $('copyMacHTTP').disabled = !endpoint;
  }
  $('toggleMacHTTP').onclick = async () => {
    const button = $('toggleMacHTTP');
    button.disabled = true;
    try {
      if (await desktop.PreviewEndpoint()) await desktop.StopPreviewHTTP();
      else await desktop.StartPreviewHTTP();
      await refreshEndpoint();
    } catch (e) { status(String(e), 'bad'); }
    finally { button.disabled = false; }
  };
  for (const [id, kind] of [['copyMacHTTP', 'http'], ['copyMacStdio', 'stdio']]) {
    $(id).onclick = async () => {
      try {
        await desktop.CopyPreviewConfig(kind);
        status('已复制 ' + kind + ' 配置', 'ok');
      } catch (e) { status(String(e), 'bad'); }
    };
  }
  async function show() {
    const button = $('toggleMacHTTP');
    if (button.disabled) return;
    button.disabled = true;
    try { await refreshEndpoint(); }
    catch (e) {
      $('previewEndpoint').textContent = String(e);
      $('copyMacHTTP').disabled = true;
    } finally { button.disabled = false; }
  }
  return {show};
}

function mountMacAbout(desktop) {
  $('exportDiagnostics').closest('.card').querySelector('.aboutMeta').textContent =
    '导出本次工作台最近一次预览的启动阶段、耗时、架构和 SDK 状态。不含项目路径、源码、账号标识或原始日志。';
  $('aboutCapabilities').textContent = 'Mac 开发预览版 · 本地多页预览、静态分析与敏感扫描';
  let aboutLoaded = false;
  $('versionPill').textContent = '读取中…';
  async function show() {
    if (aboutLoaded) return;
    aboutLoaded = true;
    try {
      const [version, icon] = await Promise.all([desktop.Version(), desktop.Icon()]);
      $('versionPill').textContent = 'v' + version;
      const logo = new Image();
      logo.src = icon;
      logo.style.cssText = 'width:56px;height:56px;object-fit:contain';
      $('aboutLogo').replaceChildren(logo);
    } catch {
      aboutLoaded = false;
      $('versionPill').textContent = '版本未知';
    }
  }
  return {show};
}

// Only the directory picker can add a path. All project and search data is
// rendered as text, including titles and names supplied externally.
function setupMacLibrary(desktop, openProject, fillOnline) {
  watchMacPage($('page-search'), page => mountMacLibrary(page, desktop, openProject, fillOnline));
}

function mountMacLibrary(page, desktop, openProject, fillOnline) {
  page.innerHTML = `
    <h1 class="pageTitle">搜索与打开</h1>
    <p class="subtitle">在线搜索小程序获取 AppID（可一键填入「线上联调」），或管理常用的本地源码目录。</p>
    <section class="card">
      <div class="row" style="margin-bottom:8px">
        <h2 class="sectionTitle grow" style="margin:0">在线搜索小程序（获取 AppID）</h2>
        <button id="macSearchRefreshSources">刷新来源</button>
      </div>
      <div class="row">
        <input type="search" class="grow" id="macOnlineKeyword" aria-label="在线搜索小程序关键词" placeholder="输入名称或关键词，例如：美团、星巴克、记账" maxlength="200">
        <select id="macOnlineSource" aria-label="在线搜索来源"></select>
        <input id="macOnlineLimit" type="number" min="1" max="100" value="30" aria-label="返回条数" style="width:76px" title="返回条数（1–100；微信上限 50）">
        <button class="primary" id="macOnlineSearchBtn">在线搜索</button>
      </div>
      <p class="muted" id="macOnlineMeta" role="status" style="margin:10px 0 0">内置应用宝在线搜索（10 分钟缓存）。如需微信同源搜索，请从 wx-search-dist 自行安装 wx-search 后点「刷新来源」。</p>
      <div class="resultScroll" id="macOnlineTableWrap" style="margin-top:10px;max-height:320px;overflow:auto" hidden>
        <table>
          <thead><tr><th>AppID</th><th>名称</th><th style="width:68px">类型</th><th>匹配 / 热度</th><th style="width:168px">操作</th></tr></thead>
          <tbody id="macOnlineResults"></tbody>
        </table>
      </div>
    </section>
    <section class="card">
      <h2 class="sectionTitle">本地项目库</h2>
      <div class="row">
        <input type="search" class="grow" id="macFilter" aria-label="搜索本地项目" placeholder="搜索本地项目名称、标题或 AppID">
        <button id="macRefresh">刷新</button>
        <button class="primary" id="macAdd">添加项目…</button>
      </div>
      <p class="muted" style="margin-bottom:0">当前选择的项目可供本机 MCP 访问。勾选「共享」可让桌面 HTTP 客户端搜索并启动其他项目，退出工作台后自动取消。移除收藏会保留源文件。</p>
    </section>
    <div id="macMatches" class="muted" role="status" style="margin:0 0 10px"></div>
    <div id="macResults"></div>`;
  const filter = $('macFilter');
  const results = $('macResults');
  const summary = $('macMatches');
  const onlineKeyword = $('macOnlineKeyword');
  const onlineSource = $('macOnlineSource');
  const onlineLimit = $('macOnlineLimit');
  const onlineBtn = $('macOnlineSearchBtn');
  const onlineMeta = $('macOnlineMeta');
  const onlineTableWrap = $('macOnlineTableWrap');
  const onlineResults = $('macOnlineResults');
  let rows = [], busy = false, searchingOnline = false;

  function node(tag, cls, text) {
    const el = document.createElement(tag);
    el.className = cls;
    el.textContent = text;
    return el;
  }

  async function refreshSources() {
    try {
      const info = await desktop.SearchSources();
      const list = Array.isArray(info.sources) ? info.sources : [{ id: 'yyb', name: '应用宝' }];
      const prev = onlineSource.value;
      onlineSource.replaceChildren(...list.map(s => new Option(s.name, s.id)));
      onlineSource.value = list.some(s => s.id === prev) ? prev : (info.default_source || list[0]?.id || 'yyb');
      if (info.wechat_available && !info.wechat_ready && info.wechat_reason) {
        onlineMeta.textContent = info.wechat_reason;
      } else if (info.wechat_available) {
        onlineMeta.textContent = '已启用「微信」与应用宝搜索（结果缓存 10 分钟；微信接口有风控，请勿连续高频调用）。';
      } else {
        onlineMeta.textContent = '当前可用：应用宝在线搜索（10 分钟缓存）。如需微信同源搜索，请参考 macos/README.md 安装可选组件 wx-search。';
      }
    } catch (e) {
      onlineMeta.textContent = String(e);
    }
  }

  function renderOnlineRows(items) {
    onlineResults.replaceChildren();
    onlineTableWrap.hidden = !items.length;
    for (const item of items) {
      const appid = String(item.appid || '');
      const name = String(item.name || '');
      const kindLabel = item.kind === 'mini_game' ? '小游戏' : '小程序';
      const note = [item.refer, item.match_note, item.desc].filter(Boolean).join(' · ');
      const tr = document.createElement('tr');
      const tdId = document.createElement('td');
      const code = node('code', '', appid);
      code.style.userSelect = 'text';
      tdId.append(code);
      const tdName = node('td', '', name);
      const tdKind = node('td', '', kindLabel);
      const tdNote = node('td', 'muted', note);
      tdNote.style.overflowWrap = 'anywhere';
      const tdAct = document.createElement('td');
      const actRow = node('div', 'row', '');
      actRow.style.gap = '6px';
      const copyBtn = node('button', '', '复制');
      copyBtn.onclick = async () => {
        try {
          await navigator.clipboard.writeText(appid);
          status('已复制 AppID · ' + appid, 'ok');
        } catch {
          status('请手动复制 · ' + appid, 'ok');
        }
      };
      actRow.append(copyBtn);
      if (fillOnline && /^wx[0-9a-f]{16}$/.test(appid)) {
        const useBtn = node('button', 'primary', '填入联调');
        useBtn.onclick = () => fillOnline(appid, name);
        actRow.append(useBtn);
      }
      tdAct.append(actRow);
      tr.append(tdId, tdName, tdKind, tdNote, tdAct);
      onlineResults.append(tr);
    }
  }

  async function runOnlineSearch() {
    if (searchingOnline) return;
    const kw = onlineKeyword.value.trim();
    if (!kw) {
      onlineMeta.textContent = '请输入要搜索的小程序名称或关键词。';
      return;
    }
    const limit = Math.max(1, Math.min(100, parseInt(onlineLimit.value, 10) || 30));
    onlineLimit.value = String(limit);
    searchingOnline = true;
    onlineBtn.disabled = onlineSource.disabled = true;
    onlineMeta.textContent = '正在搜索「' + kw + '」…';
    try {
      const res = await desktop.SearchOnlineMiniPrograms(kw, onlineSource.value, limit);
      const items = Array.isArray(res.items) ? res.items : [];
      renderOnlineRows(items);
      const srcName = res.source === 'wechat' ? '微信' : '应用宝';
      const parts = [srcName + '返回 ' + items.length + ' 条结果'];
      if (res.cached) parts.push('本地缓存命中（' + (res.cached_age_seconds || 0) + ' 秒前）');
      if (res.truncated) parts.push('已按条数上限裁剪');
      onlineMeta.textContent = parts.join(' · ');
      status('在线搜索完成 · ' + items.length + ' 条结果', 'ok');
    } catch (e) {
      renderOnlineRows([]);
      onlineMeta.textContent = String(e);
      status(String(e), 'bad');
    } finally {
      searchingOnline = false;
      onlineBtn.disabled = onlineSource.disabled = false;
    }
  }

  onlineBtn.onclick = runOnlineSearch;
  onlineKeyword.addEventListener('keydown', e => { if (e.key === 'Enter') runOnlineSearch(); });
  $('macSearchRefreshSources').onclick = refreshSources;
  function draw() {
    const keyword = filter.value.trim().toLowerCase();
    const matches = rows.filter(r => [r.Name, r.Title, r.AppID].some(v => v.toLowerCase().includes(keyword)));
    summary.textContent = matches.length ? '本地项目 · ' + matches.length : '未找到匹配的本地项目';
    results.replaceChildren();
    for (const r of matches) {
      const card = node('section', 'card', '');
      const header = node('div', 'row', '');
      const title = node('h2', 'sectionTitle grow', r.Name || r.Dir.split('/').pop());
      title.style.cssText = 'margin:0;overflow-wrap:anywhere';
      header.append(title);
      if (r.Selected) header.append(node('span', 'muted', '当前选择'));
      if (r.AppID) header.append(node('code', '', r.AppID));
      const details = node('p', 'muted', r.Available
        ? [r.Title !== r.Name ? r.Title : '', r.PageCount + ' 个页面', '入口 ' + r.Entry].filter(Boolean).join(' · ')
        : '目录已移动或配置无效，请检查文件后刷新。');
      details.style.overflowWrap = 'anywhere';
      card.append(header, details);
      if (r.Dir) {
        const path = node('div', 'muted', r.Dir);
        path.style.cssText = 'overflow-wrap:anywhere;user-select:text;margin-bottom:14px';
        card.append(path);
      }
      const controls = node('div', 'row', '');
      const button = (label, handler, disabled, cls = '') => {
        const b = node('button', cls, label);
        b.disabled = disabled;
        b.onclick = () => run(handler);
        controls.append(b);
      };
      button('启动预览', () => openProject(r.ID ? r : null, true), !r.Available, 'primary');
      button('选择项目', () => openProject(r.ID ? r : null, false), !r.Available || r.Selected);
      if (r.ID) {
        const label = node('label', 'row grow', '共享');
        const check = document.createElement('input');
        check.type = 'checkbox';
        check.checked = r.Shared;
        check.disabled = !r.Available && !r.Shared;
        check.setAttribute('aria-label', '共享 ' + r.Name);
        check.onchange = () => run(() => desktop.ShareLocalProject(r.ID, check.checked));
        label.prepend(check);
        controls.append(label);
        button('移除', () => desktop.ForgetLocalProject(r.ID), r.Selected);
      }
      card.append(controls);
      results.append(card);
    }
  }
  async function run(task) {
    if (busy) return;
    busy = true;
    page.inert = true;
    try {
      if (task) await task();
      const [projects, sample] = await Promise.all([
        desktop.LocalProjects(), desktop.SampleProject(), !onlineSource.value && refreshSources(),
      ]);
      rows = [...projects, sample];
      draw();
    } catch (e) {
      draw();
      summary.textContent = String(e);
      status(String(e), 'bad');
    } finally {
      page.inert = false;
      busy = false;
    }
  }
  filter.oninput = draw;
  $('macAdd').onclick = () => run(async () => { await desktop.AddLocalProject(); filter.value = ''; });
  $('macRefresh').onclick = () => run();
  return {show: () => run()};
}

// Local static API surface extraction, page map and sensitive-info scanner.
// All project-derived text is rendered via textContent, never innerHTML.
function setupMacAnalysis(desktop) {
  const page = $('page-dynamic');
  if (page) watchMacPage(page, () => mountMacAnalysis(page, desktop));
}

function mountMacAnalysis(page, desktop) {
  page.innerHTML = `
    <h1 class="pageTitle">静态分析</h1>
    <p class="subtitle">仅在当前选中或运行中的本地项目目录内执行静态接口提取与敏感信息扫描，结果均为 candidate 级。</p>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle" id="analysisTarget">内置计数示例</h2>
          <div class="muted" id="analysisMeta" role="status">点击下方按钮分析当前项目源码，或先解包本地 .wxapkg。</div>
        </div>
        <button id="clearUnpacked" hidden>切回预览项目</button>
        <button id="runMacAPI">提取 API 与页面图</button>
        <button class="primary" id="runMacScan">敏感信息扫描</button>
        <button id="openMacReport" disabled>打开 HTML 报告</button>
        <button id="exportMacAuditMD">导出摘要 MD…</button>
        <button id="importMacHAR">导入 HAR 印证接口…</button>
      </div>
    </section>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle" style="margin:0 0 4px">解包本地 .wxapkg</h2>
          <div class="muted">支持明文包和 V1MMWX 加密包，自动拆分 app-service.js 页面模块并轻量格式化，便于精准定位。</div>
        </div>
        <input id="wxapkgAppID" aria-label="加密包 AppID" placeholder="可选 AppID（加密包必填）" autocomplete="off" spellcheck="false" style="max-width:210px">
        <button id="unpackMacWxapkg">选择并解包…</button>
      </div>
    </section>
    <section class="card">
      <details id="macRulesDetails">
        <summary style="cursor:pointer;font-weight:600">敏感扫描规则管理（展开查看/增删自定义规则）</summary>
        <div class="row" style="margin-top:12px">
          <input id="newRuleName" placeholder="规则名称" style="max-width:150px">
          <input id="newRulePattern" class="grow" placeholder="正则表达式（如 secret_key=[A-Za-z0-9]{16,}）" spellcheck="false">
          <select id="newRuleSeverity" aria-label="严重级别">
            <option value="high">高危</option>
            <option value="medium" selected>中危</option>
            <option value="low">低危</option>
            <option value="info">提示</option>
          </select>
          <button id="addScanRule" class="primary">添加规则</button>
        </div>
        <div id="macRulesList" class="muted" style="margin-top:10px;max-height:220px;overflow:auto"></div>
      </details>
    </section>
    <div class="metrics">
      <div class="metric"><div class="k">扫描文件</div><div class="v" id="anaFiles">—</div></div>
      <div class="metric"><div class="k">候选接口 / 云函数</div><div class="v" id="anaAPIs">—</div></div>
      <div class="metric"><div class="k">高危 / 中危命中</div><div class="v" id="anaHighMed">—</div></div>
      <div class="metric"><div class="k">总命中 / 规则数</div><div class="v" id="anaTotal">—</div></div>
    </div>
    <section class="card" id="macScanCard" hidden>
      <div class="row" style="margin-bottom:10px">
        <h2 class="sectionTitle grow" style="margin:0">敏感信息命中</h2>
        <select id="macSevFilter" aria-label="按等级筛选" style="max-width:120px">
          <option value="">全部等级</option>
          <option value="high">仅高危</option>
          <option value="medium">仅中危</option>
          <option value="low">仅低危</option>
          <option value="info">仅提示</option>
        </select>
        <input type="search" id="macFindingFilter" aria-label="筛选扫描命中" placeholder="按规则、文件或片段筛选" style="max-width:240px">
      </div>
      <div id="macFindings" class="muted"></div>
    </section>
    <section class="card" id="macHARCard" hidden>
      <h2 class="sectionTitle">HAR 流量交叉印证（L7 confirmed 接口）</h2>
      <div id="macHARResult" class="muted"></div>
    </section>
    <section class="card" id="macAPICard" hidden>
      <h2 class="sectionTitle">页面图谱与候选接口</h2>
      <div id="macAPIResult" class="muted"></div>
    </section>`;

  let busy = false;
  let lastFindings = [];
  let rulesTotal = 0;

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  function renderFindings() {
    const box = $('macFindings');
    const q = ($('macFindingFilter').value || '').trim().toLowerCase();
    const sevFilter = ($('macSevFilter').value || '').trim().toLowerCase();
    const list = lastFindings.filter(f =>
      (!sevFilter || String(f.severity || '').toLowerCase() === sevFilter) &&
      (!q || [f.rule, f.severity, f.file_display, f.snippet].some(v => String(v || '').toLowerCase().includes(q)))
    );
    box.replaceChildren();
    if (!list.length) {
      box.textContent = lastFindings.length ? '没有匹配筛选条件的命中项。' : '未发现敏感信息命中。';
      return;
    }
    for (const f of list.slice(0, 200)) {
      const item = el('div', '', '');
      item.style.cssText = 'padding:8px 0;border-bottom:1px solid var(--border)';
      const head = el('div', 'row', '');
      const sev = el('strong', '', '[' + String(f.severity || 'info').toUpperCase() + '] ' + (f.rule || ''));
      if (f.severity === 'high') sev.style.color = 'var(--bad)';
      const copyBtn = el('button', '', '复制原文');
      copyBtn.onclick = async () => {
        try {
          await navigator.clipboard.writeText(f.match || f.snippet || '');
          status('已复制命中原文', 'ok');
        } catch { status('复制失败', 'bad'); }
      };
      head.append(sev, el('span', 'muted grow', (f.file_display || '') + ':' + f.line), copyBtn);
      const code = el('code', '', f.snippet || f.match || '');
      code.style.cssText = 'display:block;margin-top:4px;white-space:pre-wrap;overflow-wrap:anywhere';
      item.append(head, code);
      box.append(item);
    }
    if (list.length > 200) {
      box.append(el('p', 'muted', '仅展示前 200 / ' + list.length + ' 条命中，完整结果请打开 HTML 报告或导出 MD 摘要。'));
    }
  }

  async function renderRulesList() {
    const box = $('macRulesList');
    if (typeof desktop.ListScanRules !== 'function') return;
    try {
      const rules = await desktop.ListScanRules();
      box.replaceChildren();
      for (const r of rules) {
        const row = el('div', 'row', '');
        row.style.cssText = 'padding:4px 0;border-bottom:1px solid var(--border)';
        const cb = document.createElement('input');
        cb.type = 'checkbox';
        cb.checked = !!r.enabled;
        cb.onchange = () => runTask(async () => {
          await desktop.SaveScanRule('update', r.id, r.name, r.pattern, r.severity, cb.checked);
          await refreshHeader();
          await renderRulesList();
        });
        const info = el('span', 'grow', '[' + String(r.severity || '').toUpperCase() + '] ' + r.name + ' · ' + r.pattern);
        info.style.cssText = 'overflow-wrap:anywhere;font-size:12px';
        row.append(cb, info);
        if (!r.builtin) {
          const del = el('button', '', '删除');
          del.onclick = () => runTask(async () => {
            await desktop.SaveScanRule('remove', r.id, '', '', '', false);
            await refreshHeader();
            await renderRulesList();
          });
          row.append(del);
        }
        box.append(row);
      }
    } catch (e) { box.textContent = String(e); }
  }

  function renderAPI(data) {
    const box = $('macAPIResult');
    box.replaceChildren();
    const pages = Array.isArray(data.page_map) ? data.page_map : [];
    const urls = Array.isArray(data.request_urls) ? data.request_urls : [];
    const wxApis = Array.isArray(data.wx_api_urls) ? data.wx_api_urls : [];
    const clouds = Array.isArray(data.cloud_functions) ? data.cloud_functions : [];
    const related = Array.isArray(data.related_appids) ? data.related_appids : [];
    if (pages.length) {
      box.append(el('p', '', '页面路由图谱（' + pages.length + ' 页）'));
      for (const p of pages.slice(0, 50)) {
        const line = el('div', 'muted', '');
        line.style.cssText = 'padding:4px 0;overflow-wrap:anywhere';
        const parts = [p.route];
        if (p.handlers?.length) parts.push('事件: ' + p.handlers.join(', '));
        if (p.apis?.length) parts.push('接口: ' + p.apis.join(', '));
        if (p.cloud_functions?.length) parts.push('云函数: ' + p.cloud_functions.join(', '));
        line.textContent = parts.join(' · ');
        box.append(line);
      }
    }
    const addPairs = (title, rows) => {
      if (!rows.length) return;
      box.append(el('p', '', title + '（' + rows.length + '）'));
      for (const pair of rows.slice(0, 40)) {
        const key = pair[0];
        const meta = pair[1] || {};
        const srcs = Array.isArray(meta.sources) ? meta.sources.join(', ') : '';
        const line = el('div', 'muted', key + ' ×' + (meta.count || 1) + (srcs ? ' · ' + srcs : ''));
        line.style.cssText = 'padding:3px 0;overflow-wrap:anywhere';
        box.append(line);
      }
    };
    addPairs('候选 URL', urls);
    addPairs('wx 网络接口调用', wxApis);
    addPairs('候选云函数', clouds);
    if (related.length) {
      box.append(el('p', 'muted', '关联 AppID：' + related.join(', ')));
    }
    if (!pages.length && !urls.length && !wxApis.length && !clouds.length) {
      box.textContent = '未提取到候选接口或页面条目。';
    }
  }

  let headerGeneration = 0;
  async function refreshHeader() {
    const generation = ++headerGeneration;
    try {
      const [target, summary, hasReport] = await Promise.all([
        desktop.AnalysisTargetLabel(),
        desktop.ScanRulesSummary(),
        desktop.HasScanReport(),
      ]);
      if (generation !== headerGeneration) return;
      $('analysisTarget').textContent = (target.unpacked ? '已解包 · ' : '') + (target.name || '内置计数示例') + (target.appid ? ' · ' + target.appid : '');
      $('clearUnpacked').hidden = !target.unpacked;
      rulesTotal = summary.enabled || 0;
      $('openMacReport').disabled = !hasReport;
      if ($('anaTotal').textContent === '—') $('anaTotal').textContent = '0 / ' + rulesTotal;
    } catch (e) {
      if (generation === headerGeneration) $('analysisMeta').textContent = String(e);
    }
  }

  async function runTask(fn) {
    if (busy) return;
    busy = true;
    page.inert = true;
    try { await fn(); }
    catch (e) {
      $('analysisMeta').textContent = String(e);
      status(String(e), 'bad');
    } finally {
      page.inert = false;
      busy = false;
    }
  }

  $('runMacAPI').onclick = () => runTask(async () => {
    $('analysisMeta').textContent = '正在提取接口与页面图谱…';
    const data = await desktop.AnalyzeCurrentProject();
    $('anaFiles').textContent = String(data.scanned_files ?? 0);
    const totalAPI = (data.request_urls_total || 0) + (data.wx_api_urls_total || 0);
    $('anaAPIs').textContent = totalAPI + ' / ' + (data.cloud_functions_total || 0);
    $('macAPICard').hidden = false;
    renderAPI(data);
    $('analysisMeta').textContent = '静态分析完成 · 共扫描 ' + (data.scanned_files ?? 0) + ' 个文件';
    status('静态接口提取完成', 'ok');
  });

  $('runMacScan').onclick = () => runTask(async () => {
    $('analysisMeta').textContent = '正在执行敏感信息扫描…';
    const res = await desktop.ScanCurrentProject();
    lastFindings = Array.isArray(res.findings) ? res.findings : [];
    $('anaFiles').textContent = String(res.files_scanned ?? 0);
    $('anaHighMed').textContent = (res.summary?.high || 0) + ' / ' + (res.summary?.medium || 0);
    $('anaTotal').textContent = (res.count || 0) + ' / ' + rulesTotal;
    $('openMacReport').disabled = !(await desktop.HasScanReport());
    $('macScanCard').hidden = false;
    renderFindings();
    $('analysisMeta').textContent = '敏感扫描完成 · 命中 ' + (res.count || 0) + ' 处，HTML 报告已更新';
    status('敏感信息扫描完成（命中 ' + (res.count || 0) + ' 处）', res.summary?.high ? 'bad' : 'ok');
  });

  $('openMacReport').onclick = () => runTask(async () => {
    await desktop.OpenScanReport();
  });

  $('exportMacAuditMD').onclick = () => runTask(async () => {
    const dest = await desktop.ExportAnalysisSummary();
    if (!dest) return;
    $('analysisMeta').textContent = '已导出静态审计摘要 · ' + dest;
    status('审计摘要已导出', 'ok');
  });

  $('importMacHAR').onclick = () => runTask(async () => {
    const res = await desktop.ImportHARPreview();
    if (!res || !res.total_har_entries) return;
    const box = $('macHARResult');
    box.replaceChildren();
    box.append(el('p', '', '共解析 ' + res.total_har_entries + ' 条 HAR 请求 · 静态+实测双重确认 ' + res.confirmed_count + ' 个 · 动态独有 ' + res.live_only_count + ' 个（已自动剔除查询参数与请求头凭据）'));
    const addList = (title, items, total) => {
      if (!items?.length) return;
      const note = total > items.length ? '，显示前 ' + items.length + ' 个' : '';
      box.append(el('p', '', title + '（' + total + ' 个' + note + '）'));
      for (const ep of items) {
        const codes = Array.isArray(ep.statuses) && ep.statuses.length ? ' [' + ep.statuses.join(',') + ']' : '';
        const line = el('div', 'muted', ep.method + ' ' + ep.url + codes + ' ×' + ep.count);
        line.style.cssText = 'padding:3px 0;overflow-wrap:anywhere';
        box.append(line);
      }
    };
    addList('双重确认接口（confirmed）', res.confirmed_static_and_live, res.confirmed_count);
    addList('仅运行期出现的动态接口（confirmed）', res.live_only, res.live_only_count);
    $('macHARCard').hidden = false;
    $('analysisMeta').textContent = 'HAR 交叉印证完成 · 双重确认 ' + res.confirmed_count + ' 个，动态发现 ' + res.live_only_count + ' 个';
    status('HAR 流量交叉印证完成', 'ok');
  });

  $('addScanRule').onclick = () => runTask(async () => {
    const name = ($('newRuleName').value || '').trim();
    const pattern = ($('newRulePattern').value || '').trim();
    const severity = $('newRuleSeverity').value || 'medium';
    if (!name || !pattern) {
      $('analysisMeta').textContent = '请填写规则名称与正则表达式。';
      return;
    }
    await desktop.SaveScanRule('add', '', name, pattern, severity, true);
    $('newRuleName').value = '';
    $('newRulePattern').value = '';
    await refreshHeader();
    await renderRulesList();
    status('已添加自定义扫描规则 · ' + name, 'ok');
  });

  $('macRulesDetails').addEventListener('toggle', e => {
    if (e.target.open) renderRulesList();
  });

  $('unpackMacWxapkg').onclick = () => runTask(async () => {
    const appid = ($('wxapkgAppID').value || '').trim();
    const res = await desktop.UnpackLocalWxapkg(appid);
    if (!res || !res.out_dir) return;
    await refreshHeader();
    const splitNote = res.split_modules ? '（拆分 ' + res.split_modules + ' 个页面模块）' : '';
    $('analysisMeta').textContent = '已解包 ' + res.file_count + ' 个文件' + splitNote + (res.encrypted ? '（已解密 V1MMWX）' : '') + '，现在可提取接口或执行敏感扫描。';
    status('wxapkg 解包完成 · ' + res.file_count + ' 个文件', 'ok');
  });

  $('clearUnpacked').onclick = () => runTask(async () => {
    await desktop.ClearUnpackedAnalysisTarget();
    await refreshHeader();
    $('analysisMeta').textContent = '已切回当前预览项目。';
  });

  $('macFindingFilter').oninput = renderFindings;
  $('macSevFilter').onchange = renderFindings;
  return {show: refreshHeader};
}


// Account access is deliberately separate from the preview sandbox and MCP.
function setupMacAccounts(desktop) {
  // Restore at startup, even if the panel is never visited. The first visit
  // consumes the same result (including errors), not another service start.
  let restore;
  if (typeof desktop.HasSavedAccount === 'function') {
    restore = desktop.HasSavedAccount().catch(() => false)
      .then(saved => saved ? desktop.StartAccountService() : null);
    restore.catch(() => {}); // Handled by refresh() when the panel mounts.
  }
  watchMacPage($('page-accounts'), page => {
    const panel = mountMacAccounts(page, desktop);
    if (restore) panel.refresh(restore);
    restore = null;
    return panel;
  });
}

function mountMacAccounts(page, desktop) {
  page.innerHTML = `
    <h1 class="pageTitle">扫码与账号</h1>
    <p class="subtitle">单独管理授权账号。本地预览无需登录，扫码后也不会切换预览沙盒的登录状态。</p>
    <section class="card">
      <div class="row">
        <div class="grow">
          <h2 class="sectionTitle">本机账号服务</h2>
          <div class="muted" id="macAccountStatus" role="status">服务已关闭</div>
        </div>
        <button class="primary" id="macAccountStart">启动服务</button>
        <button id="macAccountCheck" disabled>检查/保活</button>
        <button id="macAccountStop" disabled>停止服务</button>
      </div>
      <p class="muted">启动后，wx-dump 会读取本工作区保存的账号，并可能联网维护登录状态。停止服务会保留本机账号数据。</p>
    </section>
    <section class="card" id="macAccountLogin" hidden>
      <div class="row">
        <select id="macAccountChannel" class="grow" aria-label="登录渠道"></select>
        <button class="primary" id="macCreateQR">生成登录二维码</button>
      </div>
      <p class="muted" id="macQRStatus" role="status">请选择渠道，使用本人微信扫码并在手机上确认。</p>
      <div class="qrBox" id="macQRBox" hidden></div>
    </section>`;
  const start = $('macAccountStart'), check = $('macAccountCheck'), stop = $('macAccountStop'), create = $('macCreateQR');
  const service = $('macAccountStatus'), hint = $('macQRStatus'), box = $('macQRBox');
  const channel = $('macAccountChannel');
  let generation = 0;
  function clearImage() {
    box.replaceChildren();
    box.hidden = true;
  }
  function stopped(message) {
    generation++;
    channel.disabled = false;
    clearImage();
    service.textContent = message;
    start.textContent = '启动服务';
    start.disabled = false;
    check.disabled = true;
    stop.disabled = true;
    $('macAccountLogin').hidden = true;
    hint.textContent = '请选择渠道，使用本人微信扫码并在手机上确认。';
  }
  function applyPanel(panel) {
    if (!panel) return stopped('服务已关闭');
    const base = panel.Nickname || panel.Online
      ? (panel.Nickname || '当前账号') + (panel.Online ? ' · 在线' : ' · 离线')
      : '服务已启动，未选择账号';
    service.textContent = panel.Note ? base + ' · ' + panel.Note : base;
    start.textContent = '刷新状态';
    const previous = channel.value;
    const available = (panel.Channels || []).filter(c => c.available);
    channel.replaceChildren(...available.map(c => new Option(c.name, c.id)));
    channel.value = available.find(c => c.id === panel.Provider)?.id || available.find(c => c.id === previous)?.id || available.find(c => c.default)?.id || available[0]?.id || '';
    $('macAccountLogin').hidden = false;
    create.disabled = !channel.value;
    check.disabled = typeof desktop.CheckAccount !== 'function' || !(panel.Nickname || panel.Online);
    start.disabled = stop.disabled = false;
  }
  async function refresh(restoring) {
    start.disabled = check.disabled = stop.disabled = create.disabled = true;
    service.textContent = '正在读取账号状态…';
    try {
      applyPanel(await (restoring || desktop.StartAccountService()));
    } catch (e) { stopped(String(e)); }
  }
  start.onclick = () => refresh();
  check.onclick = async () => {
    if (typeof desktop.CheckAccount !== 'function') return;
    start.disabled = check.disabled = stop.disabled = create.disabled = true;
    service.textContent = '正在检查并保活账号…';
    try {
      applyPanel(await desktop.CheckAccount());
    } catch (e) {
      service.textContent = String(e);
      start.disabled = stop.disabled = false;
      check.disabled = false;
      create.disabled = !channel.value;
    }
  };
  stop.onclick = async () => {
    stopped('服务已关闭');
    start.disabled = true;
    try { await desktop.StopAccountService(); }
    finally { start.disabled = false; }
  };
  create.onclick = async () => {
    const seq = ++generation;
    clearImage();
    create.disabled = start.disabled = channel.disabled = true;
    hint.textContent = '正在获取二维码…';
    try {
      const image = await desktop.CreateAccountQR(channel.value);
      if (seq !== generation) return;
      const img = new Image();
      img.alt = '登录二维码';
      img.src = image;
      box.append(img);
      box.hidden = false;
      hint.textContent = '请使用微信扫码';
      const labels = {waiting: '请使用微信扫码', scanned: '请在手机上确认', retrying: '查询暂时中断，正在重试，无需重复扫码', confirmed: '已确认登录', expired: '二维码已过期', cancelled: '登录已取消'};
      while (seq === generation) {
        const state = await desktop.PollAccountQR();
        if (seq !== generation) return;
        hint.textContent = labels[state] || '登录已结束';
        if (state !== 'waiting' && state !== 'scanned' && state !== 'retrying') {
          clearImage();
          if (state === 'confirmed') await refresh();
          break;
        }
        await new Promise(resolve => setTimeout(resolve, state === 'retrying' ? 3000 : 1500));
      }
    } catch (e) {
      if (seq === generation) hint.textContent = String(e);
    } finally {
      if (seq === generation) {
        clearImage();
        create.disabled = start.disabled = channel.disabled = false;
      }
    }
  };
  return {refresh};
}

function setupMacOnline(desktop) {
  const button = document.querySelector('.nav[data-page="accounts"]').cloneNode(true);
  button.dataset.page = 'online';
  button.dataset.short = '线上';
  button.querySelector('.navText').textContent = '线上联调';
  button.onclick = () => nav('online');
  document.querySelector('.nav[data-page="accounts"]').after(button);
  const page = document.createElement('section');
  page.className = 'page';
  page.id = 'page-online';
  $('page-accounts').after(page);
  const mount = watchMacPage(page, () => mountMacOnline(page, desktop));
  return (appid, name) => {
    if (typeof desktop.RecordRecentOnlineAppID === 'function') {
      desktop.RecordRecentOnlineAppID(appid, name, '').catch(() => {});
    }
    nav('online');
    // The class observer runs in a microtask; first use must not depend on it.
    mount().fill(appid, name);
    status('已填入线上联调 · ' + appid, 'ok');
  };
}

function mountMacOnline(page, desktop) {
  page.innerHTML = `
    <h1 class="pageTitle">线上联调</h1>
    <p class="subtitle">通过「扫码与账号」登录应用宝或电脑管家。正式启动需要渠道授权、WMPF 组件和空闲的微信运行时。</p>
    <section class="card">
      <div class="row" style="margin-bottom:10px">
        <h2 class="sectionTitle grow" style="margin:0">正式版小程序</h2>
        <span class="muted" id="onlineWarmState">热宿主未启动</span>
        <button id="onlineReleaseWarm" hidden>释放热宿主</button>
        <button id="onlineClearCache">清理缓存</button>
      </div>
      <div class="row">
        <input class="grow" id="onlineId" placeholder="AppID · wx 开头的 18 个字符" maxlength="18" aria-label="小程序 AppID">
        <select id="onlineRecent" aria-label="最近使用 AppID" style="max-width:210px" hidden></select>
        <button id="onlineCurrent">使用当前项目</button>
      </div>
      <div class="row" style="margin-top:10px">
        <input class="grow" id="onlineRoute" aria-label="入口页" placeholder="入口页（可选） · pages/index/index" maxlength="4096" autocomplete="off">
      </div>
      <label class="row" style="margin:16px 0 10px"><input id="onlineConsent" type="checkbox">我对此小程序有开发或测试授权</label>
      <label class="row"><input id="onlineCapture" type="checkbox">登录后记录宿主连接并尝试逐包抓取元数据</label>
      <p class="muted">拉包会保存主包和分包。正式启动由 WMPF 自行管理安装包，启动前请关闭本地预览并退出微信。同账号首次启动后将保持热宿主 15 分钟以加速二次打开。</p>
      <div class="row">
        <button id="onlineLogin">宿主登录自检</button>
        <button id="onlineDownload" disabled>线上拉包</button>
        <button class="primary" id="onlineLaunch" disabled>启动正式版</button>
        <button id="onlineStop" disabled>停止任务</button>
        <button id="onlineShow" hidden>在访达中显示</button>
        <button id="onlineUnpackAudit" class="primary" hidden>一键解包并分析</button>
      </div>
      <p class="muted" style="overflow-wrap:anywhere" id="onlineHint" role="status">等待操作</p>
    </section>
    <section class="card">
      <div class="row">
        <h2 class="sectionTitle grow">动态网络记录</h2>
        <button id="onlineTest">网络自检</button>
        <button id="onlineExport" disabled>导出 JSON…</button>
      </div>
      <p class="muted">网络自检只访问本机，无需扫码。宿主登录自检和正式启动仅记录宿主进程组的 TCP 和 UDP 元数据（按连接原地聚合，含实时速率）。开始新任务会清空上次记录。</p>
      <p id="onlineExportHint" class="muted" role="status" style="overflow-wrap:anywhere" hidden></p>
      <h3>逐包记录</h3>
      <label class="row"><input id="onlineTemporary" type="checkbox">仅本次请求 macOS 管理员授权以开启逐包记录</label>
      <p class="muted">系统会弹出授权窗口，取消后仍有连接统计。仅采集本次测试进程，最长 30 分钟。宿主登录自检或启动正式版时还需勾选上方的连接记录。</p>
      <p class="muted" id="onlinePacketStatus">尚未启用抓包</p>
      <div class="resultScroll" style="max-height:280px;overflow:auto" id="onlinePacketTable" hidden>
        <table><thead><tr><th>时间</th><th>PID</th><th>协议</th><th>方向</th><th>远端地址</th><th>载荷 B</th></tr></thead>
        <tbody id="onlinePackets"></tbody></table>
      </div>
      <h3>连接统计</h3>
      <p class="muted" id="onlineStats">尚未启用采样</p>
      <div class="resultScroll" style="max-height:340px;overflow:auto">
        <table><thead><tr><th>末次时间</th><th>PID</th><th>协议</th><th>远端地址</th><th>接收 B</th><th>发送 B</th><th>速率 KB/s</th><th>次数</th></tr></thead>
        <tbody id="onlineFlows"></tbody></table>
      </div>
    </section>`;
  const id = $('onlineId'), route = $('onlineRoute'), consent = $('onlineConsent'), capture = $('onlineCapture');
  const hint = $('onlineHint'), download = $('onlineDownload'), launch = $('onlineLaunch');
  const stop = $('onlineStop'), show = $('onlineShow'), unpackAudit = $('onlineUnpackAudit'), current = $('onlineCurrent');
  const recentSelect = $('onlineRecent'), warmState = $('onlineWarmState'), releaseWarmBtn = $('onlineReleaseWarm'), clearCacheBtn = $('onlineClearCache');
  let busy = false, starting = false, warmGeneration = 0;
  async function refreshWarmAndRecent() {
    if (!macPageVisible(page)) return;
    const generation = ++warmGeneration;
    try {
      if (typeof desktop.WarmHostInfo === 'function') {
        const w = await desktop.WarmHostInfo();
        if (generation !== warmGeneration) return;
        if (w.active) {
          const minLeft = Math.max(1, Math.ceil((w.idle_remain_sec || 0) / 60));
          warmState.textContent = w.in_use
            ? '热宿主运行中 · 缓存 ' + (w.cache_human || '0 B')
            : '热宿主就绪（约剩 ' + minLeft + ' 分钟）· 缓存 ' + (w.cache_human || '0 B');
          releaseWarmBtn.hidden = false;
          releaseWarmBtn.disabled = busy;
        } else {
          warmState.textContent = '热宿主未启动 · 正式版缓存 ' + (w.cache_human || '0 B');
          releaseWarmBtn.hidden = true;
        }
        clearCacheBtn.disabled = busy;
      }
      if (typeof desktop.RecentOnlineAppIDs === 'function') {
        const list = await desktop.RecentOnlineAppIDs();
        if (generation !== warmGeneration) return;
        if (Array.isArray(list) && list.length) {
          recentSelect.replaceChildren(new Option('最近联调 (' + list.length + ')', ''));
          for (const item of list) {
            const label = (item.name ? item.name + ' · ' : '') + item.appid;
            const opt = new Option(label, item.appid);
            opt.dataset.entry = item.entry || '';
            recentSelect.append(opt);
          }
          recentSelect.hidden = false;
        } else {
          recentSelect.hidden = true;
        }
      }
    } catch {}
  }
  recentSelect.onchange = () => {
    const val = recentSelect.value;
    if (!val) return;
    const opt = recentSelect.options[recentSelect.selectedIndex];
    id.value = val;
    if (opt && opt.dataset.entry) route.value = opt.dataset.entry;
    recentSelect.value = '';
    id.oninput();
    hint.textContent = '已载入历史目标 · ' + val + '，请确认测试授权后再操作。';
  };
  releaseWarmBtn.onclick = async () => {
    releaseWarmBtn.disabled = true;
    try {
      await desktop.ReleaseWarmHost();
      status('已释放 WMPF 热宿主，现在可正常打开桌面版微信', 'ok');
    } catch (e) { status(String(e), 'bad'); }
    finally { await refreshWarmAndRecent(); }
  };
  clearCacheBtn.onclick = async () => {
    clearCacheBtn.disabled = true;
    try {
      const freed = await desktop.ClearReleaseCache();
      status('已清理正式版缓存 · 释放 ' + freed, 'ok');
    } catch (e) { status(String(e), 'bad'); }
    finally { await refreshWarmAndRecent(); }
  };
  function sync() {
    for (const field of [id, route, consent, capture, current, recentSelect, releaseWarmBtn, clearCacheBtn, $('onlineTemporary'), $('onlineLogin'), $('onlineTest')]) field.disabled = busy;
    download.disabled = launch.disabled = busy || !consent.checked || !id.value.trim();
    stop.disabled = !busy;
  }
  consent.onchange = sync;
  id.oninput = () => { consent.checked = false; sync(); };
  current.onclick = async () => {
    const project = await desktop.DisplayProject();
    if (!/^wx[0-9a-f]{16}$/.test(project.AppID)) {
      hint.textContent = '当前项目没有正式 AppID，请手动填写或切换项目。';
      return;
    }
    id.value = project.AppID;
    route.value = project.Entry || '';
    id.oninput();
    hint.textContent = '已填入当前项目，请核对 AppID 和入口页。';
  };
  function makeRow(row, fields) {
    const tr = document.createElement('tr');
    for (const field of fields) {
      const td = document.createElement('td');
      if (field === 'Direction') td.textContent = row[field] === 'in' ? '接收' : '发送';
      else if (field === 'Rate') td.textContent = ((row.RxRateKB || 0) + (row.TxRateKB || 0)).toFixed(1);
      else td.textContent = row[field] ?? '';
      tr.append(td);
    }
    return tr;
  }
  function renderRows(target, rows, fields) {
    $(target).replaceChildren(...rows.map(row => makeRow(row, fields)));
  }
  $('onlineExport').onclick = async () => {
    const message = $('onlineExportHint');
    message.hidden = true;
    try {
      const dest = await desktop.ExportNetworkSamples();
      if (!dest) return;
      message.textContent = '已保存至 ' + dest;
    } catch (e) { message.textContent = String(e); }
    message.hidden = false;
  };
  let lastPacketSeq = 0, lastFlowRev = 0, hasFlowRows = false, shownPackets = 0;
  let onlineTimer = null, onlineInFlight = false, refreshAgain = false;
  function scheduleOnlineRefresh(delay) {
    if (!busy || starting || !macPageVisible(page)) return;
    if (onlineInFlight) { refreshAgain = true; return; }
    clearTimeout(onlineTimer);
    onlineTimer = setTimeout(refresh, delay);
  }
  async function refresh() {
    if (!busy || !macPageVisible(page)) return;
    if (onlineInFlight) { refreshAgain = true; return; }
    clearTimeout(onlineTimer);
    onlineInFlight = true;
    let delay = 2000;
    try {
      const delta = typeof desktop.OnlineStatusDelta === 'function'
        ? await desktop.OnlineStatusDelta(lastPacketSeq, lastFlowRev)
        : Object.assign(await desktop.OnlineStatus(), {FlowsUpdated: true, PacketsReset: true});
      // Keep the last rendered cursors when hidden; resume from those on return.
      if (!macPageVisible(page)) return;
      busy = delta.Busy;
      sync();
      show.hidden = !delta.Folder;
      unpackAudit.hidden = !delta.Folder || busy;
      hint.textContent = [delta.AppID, delta.Stage, delta.Folder].filter(Boolean).join(' · ');
      $('onlineStats').textContent = delta.Capture || '未启用采样';
      const packetFields = ['Time', 'PID', 'Protocol', 'Direction', 'Remote', 'PayloadBytes'];
      const flowFields = ['Time', 'PID', 'Protocol', 'Remote', 'Received', 'Sent', 'Rate', 'Samples'];
      const pktBody = $('onlinePackets');
      const incomingPackets = delta.Packets || [];
      if (delta.PacketsReset) {
        renderRows('onlinePackets', incomingPackets.slice().reverse(), packetFields);
        shownPackets = incomingPackets.length;
      } else if (incomingPackets.length) {
        const frag = document.createDocumentFragment();
        for (let i = incomingPackets.length - 1; i >= 0; i--) {
          frag.append(makeRow(incomingPackets[i], packetFields));
        }
        pktBody.prepend(frag);
        while (pktBody.children.length > 128) pktBody.lastElementChild.remove();
        shownPackets = pktBody.children.length;
      }
      if (delta.PacketCount >= lastPacketSeq || delta.PacketsReset) lastPacketSeq = delta.PacketCount;
      if (delta.FlowsUpdated) {
        const flows = delta.Connections || [];
        renderRows('onlineFlows', flows, flowFields);
        hasFlowRows = flows.length > 0;
        lastFlowRev = delta.FlowRev || 0;
      }
      $('onlineExport').disabled = !shownPackets && !hasFlowRows;
      $('onlinePacketTable').hidden = !shownPackets;
      $('onlinePacketStatus').textContent = (delta.PacketStatus || '未启用抓包') +
        (delta.PacketCount ? ' · 共 ' + delta.PacketCount + ' 个包 · 显示最近 ' + shownPackets + ' 个' : '');
      if (!busy) refreshWarmAndRecent();
    } catch (e) {
      hint.textContent = String(e);
      delay = 3000;
    } finally {
      onlineInFlight = false;
      scheduleOnlineRefresh(refreshAgain ? 80 : delay);
      refreshAgain = false;
    }
  }
  if (window.runtime && typeof window.runtime.EventsOn === 'function') {
    window.runtime.EventsOn('mac:online-dirty', () => scheduleOnlineRefresh(80));
  }
  async function start(action) {
    $('onlineExportHint').hidden = true;
    lastPacketSeq = 0; lastFlowRev = 0; hasFlowRows = false; shownPackets = 0;
    busy = starting = true;
    sync();
    stop.disabled = true;
    try {
      const temporary = $('onlineTemporary').checked;
      if (action === 'test' || (action !== 'download' && capture.checked)) $('onlineTemporary').checked = false;
      if (action === 'test') await desktop.NetworkSelfCheck(temporary);
      else if (action === 'login-check') await desktop.CheckHostLogin(capture.checked, temporary);
      else await desktop.StartOnline(id.value, route.value, action, consent.checked, capture.checked, temporary);
    } catch (e) {
      busy = false;
      sync();
      hint.textContent = String(e);
      return;
    } finally {
      starting = false;
    }
    await refresh();
  }
  $('onlineLogin').onclick = () => start('login-check');
  $('onlineTest').onclick = () => start('test');
  launch.onclick = () => start('launch');
  download.onclick = () => start('download');
  stop.onclick = async () => {
    stop.disabled = true;
    try { await desktop.StopOnline(); } catch (e) { hint.textContent = String(e); }
  };
  show.onclick = async () => {
    try { await desktop.ShowPackages(); } catch (e) { hint.textContent = String(e); }
  };
  unpackAudit.onclick = async () => {
    unpackAudit.disabled = true;
    try {
      const res = await desktop.UnpackLatestOnlineRelease();
      status('已解包 ' + res.file_count + ' 个文件，切换至静态分析', 'ok');
      document.querySelector('.nav[data-page="dynamic"]')?.click();
    } catch (e) {
      hint.textContent = String(e);
      status(String(e), 'bad');
    } finally {
      unpackAudit.disabled = false;
    }
  };
  return {
    fill(appid, name) {
      id.value = appid;
      id.oninput();
      hint.textContent = '已填入 ' + name + '（' + appid + '），请确认测试授权后再拉包或启动。';
    },
    show() {
      if (busy) scheduleOnlineRefresh(0);
      else refreshWarmAndRecent();
    },
    hide() {
      warmGeneration++;
      clearTimeout(onlineTimer);
    },
  };
}
