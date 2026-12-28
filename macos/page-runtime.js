// A small local Page runtime. Each stack entry owns a distinct GlassEasel root.
// Normal status reports contain only metrics. Observation requests are explicit.
function startProject(project) {
  const env = new adapter.MiniProgramEnv()
  const space = env.createCodeSpace('', true)
  const backend = new glassEasel.CurrentWindowBackendContext()
  backend.onEvent(glassEasel.Event.triggerBackendEvent)
  const renderer = env.associateBackend(backend)
  const entries = new Map(project.pages.map((p, index) => [p.route, { ...p, index }]))
  const style = document.getElementById('page-style')
  const stack = []
  const tabs = new Map((project.tabBar.List || []).map(tab => [tab.PagePath, tab]))
  const savedTabs = new Map()
  const bar = document.createElement('nav')
  const buttons = new Map()
  if (tabs.size) {
    bar.setAttribute('aria-label', '页面导航')
    bar.style.cssText = 'position:fixed;bottom:0;left:0;right:0;z-index:1000;display:flex;border-top:1px solid #0002'
    bar.style.backgroundColor = project.tabBar.BackgroundColor || '#fff'
    for (const [path, tab] of tabs) {
      const button = document.createElement('button')
      button.textContent = tab.Text || path
      button.style.cssText = 'border:0;background:none;padding:14px 4px;flex:1;font-size:14px'
      button.onclick = () => {
        if (current().entry.route !== path) open(entries.get(path), {}, 'switchTab')
        current().page.onTabItemTap?.({ pagePath: path, text: tab.Text, index: [...tabs.keys()].indexOf(path) })
      }
      bar.append(button)
      buttons.set(path, button)
    }
    document.body.append(bar)
  }
  const current = () => stack.at(-1)
  const getCurrentPages = () => stack.map(item => item.page)
  let app = {}
  const getApp = () => app
  let clicks = 0, sequence = 0

  // Bounded session-scoped console and wx API observability (never persists
  // across sessions and never records storage values or clipboard contents).
  const consoleLogs = []
  let consoleSeq = 0
  const maxObsEntries = 100
  function formatArg(v) {
    if (v === null) return 'null'
    if (v === undefined) return 'undefined'
    if (typeof v === 'string') return v.slice(0, 180)
    if (typeof v === 'number' || typeof v === 'boolean') return String(v)
    if (Array.isArray(v)) return '[Array(' + v.length + ')]'
    if (typeof v === 'object') {
      try { return '[Object(' + Object.keys(v).length + ')]' } catch { return '[Object]' }
    }
    return String(v).slice(0, 60)
  }
  for (const level of ['log', 'info', 'warn', 'error']) {
    const orig = console[level]?.bind(console)
    console[level] = (...args) => {
      const text = args.map(formatArg).join(' ').slice(0, 240)
      consoleLogs.push({ seq: ++consoleSeq, ts: Date.now(), level, route: current()?.entry.route || '', text })
      if (consoleLogs.length > maxObsEntries) consoleLogs.shift()
      orig?.(...args)
    }
  }
  const wxapiLogs = []
  let wxapiSeq = 0
  function recordWxAPI(api, ok, target, errMsg) {
    const entry = { seq: ++wxapiSeq, ts: Date.now(), api, route: current()?.entry.route || '', ok: !!ok }
    if (target) entry.target = String(target).slice(0, 160)
    if (errMsg) entry.errMsg = String(errMsg).slice(0, 160)
    wxapiLogs.push(entry)
    if (wxapiLogs.length > maxObsEntries) wxapiLogs.shift()
  }

  const automation = localAutomation(stack, bar, navigate, report, { consoleLogs, wxapiLogs })
  function report() {
    if (automation.sending() || !current()?.ready || document.title === 'WorkbenchError') return
    document.title = ['Workbench', innerWidth, innerHeight, clicks, current().entry.index, stack.length, sequence].join('-')
  }
  // A title notification can be lost while the WMPF widget is reparented.
  // The native host requests a new notification only while awaiting readiness.
  let frameReport = 0
  window.__workbenchSyncFrame = () => {
    const item = current()
    if (!item || automation.sending() || document.title === 'WorkbenchError') return
    if (!item.ready) {
      item.checkLayout?.()
      return
    }
    report()
    document.title += '-frame' + (++frameReport)
  }
  window.addEventListener('resize', report)
  document.addEventListener('click', event => {
    if (event.isTrusted) { clicks++; report() }
  }, true)

  const components = new Map(project.components.map(c => [c.route, c]))
  const cache = new Map()
  function requireFrom(file, Behavior) {
    return ref => {
      const key = project.requires[file]?.[ref]
      const factory = project.modules.get(key)
      if (!factory) throw new Error('Unknown local module ' + ref)
      if (cache.has(key)) return cache.get(key).exports
      // Insert before execution so circular references see partial exports.
      const module = { exports: {} }
      cache.set(key, module)
      try {
        factory.call(module.exports, module, module.exports, requireFrom(key, Behavior), wx, getApp, getCurrentPages, Behavior)
      } catch (error) {
        cache.delete(key)
        throw error
      }
      return module.exports
    }
  }

  // GlassEasel prefixes isolated component classes in the DOM.
  let nextScope = 0
  function scopeStyles(entry) {
    const isolation = entry.config.styleIsolation || (entry.config.component ? 'isolated' : 'shared')
    if (isolation === 'shared' || isolation === 'page-shared') return
    const scope = 'local' + (++nextScope)
    space.addStyleSheet(entry.route, undefined, scope)
    if (!entry.style) return
    const sheet = new CSSStyleSheet()
    sheet.replaceSync(entry.style)
    function rewrite(rules) {
      for (const rule of rules) {
        if (rule.selectorText) rule.selectorText = rule.selectorText.replace(/\.([a-zA-Z_][\w-]*)/g, '.' + scope + '--$1')
        if (rule.cssRules) rewrite(rule.cssRules)
      }
    }
    rewrite(sheet.cssRules)
    entry.style = Array.from(sheet.cssRules, rule => rule.cssText).join('\n')
  }

  function register(entry) {
    if (entry.registered) return
    entry.registered = true
    const usingComponents = { ...project.global, ...entry.config.usingComponents }
    for (const [tag, name] of Object.entries(usingComponents)) {
      if (name === '/' + entry.route && !entry.config.usingComponents?.[tag]) delete usingComponents[tag]
    }
    space.addComponentStaticConfig(entry.route, { ...entry.config, usingComponents })
    space.addCompiledTemplate(entry.route, { groupList: project.templates, content: project.templates[entry.route] })
    scopeStyles(entry)
    entry.children = Object.values(usingComponents).map(name => components.get(name.slice(1)))
    for (const child of entry.children) register(child)
    space.componentEnv(entry.route, ({ Page, Component, Behavior }) =>
      entry.register(Page, wx, getApp, getCurrentPages, requireFrom(entry.route + '.js', Behavior), Component, Behavior))
  }

  function pageStyles(entry) {
    const used = new Set([entry])
    for (const view of used) for (const child of view.children) used.add(child)
    return Array.from(used, view => view.style).join('\n')
  }

  function show(item) {
    automation.pageShown()
    const isTab = tabs.has(item.entry.route)
    bar.style.display = isTab ? 'flex' : 'none'
    item.container.style.paddingBottom = isTab ? '54px' : ''
    for (const [path, button] of buttons) {
      const selected = path === item.entry.route
      button.setAttribute('aria-pressed', String(selected))
      button.style.fontWeight = selected ? '600' : '400'
      button.style.color = selected ? project.tabBar.SelectedColor || '#087862' : project.tabBar.Color || '#53616a'
    }
    style.textContent = pageStyles(item.entry)
    item.container.hidden = false
    item.page.onShow?.()
    if (item.ready) return report()
    // An occluded WebView may suspend animation callbacks. After attachment,
    // layout can still be checked without waiting for a compositor frame.
    let finished = false
    function ready() {
      if (finished) return
      finished = true
      clearTimeout(fallback)
      item.checkLayout = null
      if (current() !== item || item.ready || !item.container.isConnected) return
      item.page.onReady?.()
      item.ready = true
      report()
    }
    item.checkLayout = () => {
      if (current() === item && !item.ready && item.container.getClientRects().length) ready()
    }
    const fallback = setTimeout(item.checkLayout, 500)
    requestAnimationFrame(ready)
  }

  function release(item) {
    item.page.onUnload?.()
    item.root.release()
    item.container.remove()
  }

  function closeTop() {
    const item = current()
    release(item)
    stack.pop()
  }

  function open(entry, query, action) {
    if (action === 'switchTab') {
      if (current()?.entry === entry) { report(); return }
      while (stack.length && !tabs.has(current().entry.route)) closeTop()
      if (current()?.entry === entry) { show(current()); return }
      if (current()) {
        const old = current()
        if (!old.container.hidden) old.page.onHide?.()
        old.container.hidden = true
        savedTabs.set(old.entry.route, stack.pop())
      }
      const saved = savedTabs.get(entry.route)
      if (saved) {
        savedTabs.delete(entry.route)
        stack.push(saved)
        show(saved)
        return
      }
    }
    register(entry)
    const root = renderer.createRoot('page', space, entry.route)
    const page = root.get()
    page.route = entry.route
    page.options = query
    if (action === 'reLaunch') {
      while (stack.length) closeTop()
      for (const saved of savedTabs.values()) release(saved)
      savedTabs.clear()
    } else if (action === 'redirectTo') {
      closeTop()
    } else if (current()) {
      current().page.onHide?.()
      current().container.hidden = true
    }
    const container = document.createElement('div')
    const placeholder = document.createElement('div')
    container.append(placeholder)
    document.body.append(container)
    const item = { entry, container, root, page, ready: false }
    stack.push(item)
    page.onLoad?.(query)
    root.attach(container, placeholder)
    show(item)
  }

  function routeError(action, entry, query) {
    if (!entry) return 'page not found'
    if (action === 'switchTab') {
      if (!tabs.has(entry.route)) return 'not a tab page'
      if (Object.keys(query).length) return 'tab URLs cannot include query parameters'
    } else if (action !== 'reLaunch' && tabs.has(entry.route)) return 'use switchTab for tab pages'
    if (action === 'navigateTo' && stack.length >= 10) return 'page stack limit reached'
  }

  function navigate(action, options) {
    if (action === 'navigateBack') {
      if (stack.length < 2) return 'already at first page'
      const delta = Number(options.delta ?? 1)
      if (!Number.isInteger(delta) || delta < 1) return 'invalid delta'
      for (let i = 0; i < delta && stack.length > 1; i++) closeTop()
      show(current())
      return
    }
    if (!options.url || typeof options.url !== 'string') return 'missing url'
    let url, route
    try {
      const base = new URL('https://preview.invalid/' + current().entry.route)
      url = new URL(options.url, base)
      if (url.origin !== base.origin) return 'external url'
      route = decodeURIComponent(url.pathname.slice(1))
    } catch { return 'invalid url' }
    const entry = entries.get(route)
    const query = Object.fromEntries(url.searchParams)
    const error = routeError(action, entry, query)
    if (error) return error
    open(entry, query, action)
  }

  window.__workbenchNavigate = payload => {
    const bytes = Uint8Array.from(atob(payload), ch => ch.charCodeAt(0))
    const { op, seq, index, query, task } = JSON.parse(new TextDecoder().decode(bytes))
    if (op === 'automation') return automation.run(seq, task)
    const entry = project.pages[index]
    if (!['navigateTo', 'redirectTo', 'reLaunch', 'switchTab'].includes(op) ||
        routeError(op, entry, query || {})) {
      sequence = -seq
      report()
      return
    }
    sequence = seq
    open(entries.get(entry.route), query || {}, op)
  }

  const storage = new Map()
  let clipboardText = ''
  let toastEl = null, toastTimer = null
  function hideToast() {
    if (toastTimer) { clearTimeout(toastTimer); toastTimer = null }
    if (toastEl) { toastEl.remove(); toastEl = null }
  }
  function showOverlay(text, duration) {
    hideToast()
    toastEl = document.createElement('div')
    toastEl.setAttribute('role', 'status')
    toastEl.textContent = String(text || '').slice(0, 120)
    toastEl.style.cssText = 'position:fixed;left:50%;top:45%;transform:translate(-50%,-50%);z-index:2000;background:rgba(0,0,0,.78);color:#fff;padding:10px 16px;border-radius:8px;font-size:14px;max-width:80%;text-align:center;pointer-events:none'
    document.body.append(toastEl)
    if (duration > 0) toastTimer = setTimeout(hideToast, duration)
  }
  function finishAsync(options, api, ok, extra, target) {
    const errMsg = api + (ok ? ':ok' : ':fail ' + (extra?.errMsg || 'failed'))
    const res = { ...(extra || {}), errMsg }
    recordWxAPI(api, ok, target, ok ? '' : errMsg)
    setTimeout(() => {
      if (ok) options?.success?.(res)
      else options?.fail?.(res)
      options?.complete?.(res)
    }, 0)
  }
  function cloneVal(v) {
    if (v === undefined || v === null || typeof v !== 'object') return v
    try { return JSON.parse(JSON.stringify(v)) } catch { return v }
  }
  function sysInfo() {
    return {
      brand: 'Apple', model: 'Mac', system: 'macOS', platform: 'mac',
      SDKVersion: '3.0.0', version: '4.2.2', language: navigator.language || 'zh_CN',
      pixelRatio: window.devicePixelRatio || 2,
      screenWidth: innerWidth, screenHeight: innerHeight,
      windowWidth: innerWidth, windowHeight: innerHeight, statusBarHeight: 0,
      safeArea: { left: 0, right: innerWidth, top: 0, bottom: innerHeight, width: innerWidth, height: innerHeight }
    }
  }

  const wx = {}
  for (const action of ['navigateTo', 'redirectTo', 'navigateBack', 'reLaunch', 'switchTab']) {
    wx[action] = (options = {}) => {
      // GlassEasel dispatches tap on mouseup. Wait for the native click before
      // removing the page that owns its target.
      setTimeout(() => {
        const error = navigate(action, options)
        const result = { errMsg: action + (error ? ':fail ' + error : ':ok') }
        recordWxAPI(action, !error, options.url || (options.delta ? 'delta=' + options.delta : ''), error || '')
        if (error) options.fail?.(result)
        else options.success?.(result)
        options.complete?.(result)
      }, 0)
    }
  }

  // Session-isolated Storage APIs (sync & async)
  wx.setStorageSync = (key, data) => {
    const k = String(key)
    storage.set(k, cloneVal(data))
    recordWxAPI('setStorageSync', true, k)
  }
  wx.getStorageSync = key => {
    const k = String(key)
    recordWxAPI('getStorageSync', true, k)
    return storage.has(k) ? cloneVal(storage.get(k)) : ''
  }
  wx.removeStorageSync = key => {
    const k = String(key)
    storage.delete(k)
    recordWxAPI('removeStorageSync', true, k)
  }
  wx.clearStorageSync = () => {
    storage.clear()
    recordWxAPI('clearStorageSync', true)
  }
  wx.getStorageInfoSync = () => {
    recordWxAPI('getStorageInfoSync', true)
    return { keys: [...storage.keys()], currentSize: storage.size, limitSize: 10240 }
  }
  wx.setStorage = (options = {}) => {
    const k = String(options.key || '')
    storage.set(k, cloneVal(options.data))
    finishAsync(options, 'setStorage', true, {}, k)
  }
  wx.getStorage = (options = {}) => {
    const k = String(options.key || '')
    if (!storage.has(k)) return finishAsync(options, 'getStorage', false, { errMsg: 'data not found' }, k)
    finishAsync(options, 'getStorage', true, { data: cloneVal(storage.get(k)) }, k)
  }
  wx.removeStorage = (options = {}) => {
    const k = String(options.key || '')
    storage.delete(k)
    finishAsync(options, 'removeStorage', true, {}, k)
  }
  wx.clearStorage = (options = {}) => {
    storage.clear()
    finishAsync(options, 'clearStorage', true)
  }
  wx.getStorageInfo = (options = {}) => {
    finishAsync(options, 'getStorageInfo', true, { keys: [...storage.keys()], currentSize: storage.size, limitSize: 10240 })
  }

  // UI feedback & layout APIs
  wx.showToast = (options = {}) => {
    showOverlay(options.title || '', options.duration ?? 1500)
    finishAsync(options, 'showToast', true, {}, options.title || '')
  }
  wx.hideToast = (options = {}) => {
    hideToast()
    finishAsync(options, 'hideToast', true)
  }
  wx.showLoading = (options = {}) => {
    showOverlay(options.title || '加载中…', 0)
    finishAsync(options, 'showLoading', true, {}, options.title || '')
  }
  wx.hideLoading = (options = {}) => {
    hideToast()
    finishAsync(options, 'hideLoading', true)
  }
  wx.showModal = (options = {}) => {
    const mask = document.createElement('div')
    mask.style.cssText = 'position:fixed;inset:0;z-index:2100;background:rgba(0,0,0,.45);display:flex;align-items:center;justify-content:center;padding:16px'
    const box = document.createElement('div')
    box.style.cssText = 'background:#fff;color:#111;border-radius:10px;padding:16px;width:100%;max-width:280px;box-shadow:0 8px 24px rgba(0,0,0,.2)'
    const h = document.createElement('div')
    h.style.cssText = 'font-weight:600;margin-bottom:8px'
    h.textContent = String(options.title || '')
    const p = document.createElement('div')
    p.style.cssText = 'font-size:13px;color:#444;margin-bottom:14px;white-space:pre-wrap'
    p.textContent = String(options.content || '')
    const row = document.createElement('div')
    row.style.cssText = 'display:flex;gap:8px;justify-content:flex-end'
    const done = confirm => {
      mask.remove()
      finishAsync(options, 'showModal', true, { confirm, cancel: !confirm }, options.title || '')
    }
    if (options.showCancel !== false) {
      const cancelBtn = document.createElement('button')
      cancelBtn.textContent = String(options.cancelText || '取消')
      cancelBtn.onclick = () => done(false)
      row.append(cancelBtn)
    }
    const okBtn = document.createElement('button')
    okBtn.textContent = String(options.confirmText || '确定')
    okBtn.onclick = () => done(true)
    row.append(okBtn)
    box.append(h, p, row)
    mask.append(box)
    document.body.append(mask)
  }
  wx.setNavigationBarTitle = (options = {}) => {
    finishAsync(options, 'setNavigationBarTitle', true, {}, options.title || '')
  }
  wx.pageScrollTo = (options = {}) => {
    window.scrollTo({ top: Number(options.scrollTop) || 0, behavior: 'auto' })
    finishAsync(options, 'pageScrollTo', true)
  }

  // System, clipboard & utility APIs
  wx.getSystemInfoSync = () => { recordWxAPI('getSystemInfoSync', true); return sysInfo() }
  wx.getSystemInfo = (options = {}) => finishAsync(options, 'getSystemInfo', true, sysInfo())
  wx.getWindowInfo = () => { recordWxAPI('getWindowInfo', true); return sysInfo() }
  wx.getAppBaseInfo = () => { recordWxAPI('getAppBaseInfo', true); return { SDKVersion: '3.0.0', version: '4.2.2', language: navigator.language || 'zh_CN', enableDebug: false } }
  wx.getDeviceInfo = () => { recordWxAPI('getDeviceInfo', true); return { brand: 'Apple', model: 'Mac', system: 'macOS', platform: 'mac' } }
  wx.canIUse = schema => {
    const key = String(schema || '').split('.')[0]
    const ok = typeof wx[key] === 'function' || (key === 'cloud' && typeof wx.cloud?.callFunction === 'function')
    recordWxAPI('canIUse', ok, schema)
    return ok
  }
  wx.nextTick = fn => { if (typeof fn === 'function') Promise.resolve().then(fn) }
  wx.setClipboardData = (options = {}) => {
    clipboardText = String(options.data ?? '')
    finishAsync(options, 'setClipboardData', true)
  }
  wx.getClipboardData = (options = {}) => {
    finishAsync(options, 'getClipboardData', true, { data: clipboardText })
  }

  // Sandbox network/cloud stubs: record attempted endpoint for local audit,
  // never perform outbound network requests from the sandboxed preview.
  for (const netApi of ['request', 'uploadFile', 'downloadFile', 'connectSocket']) {
    wx[netApi] = (options = {}) => {
      finishAsync(options, netApi, false, { errMsg: 'local preview sandbox disables network' }, options.url || '')
      return { abort() {} }
    }
  }
  wx.cloud = {
    init(options = {}) { recordWxAPI('cloud.init', true, options.env || '') },
    callFunction(options = {}) {
      finishAsync(options, 'cloud.callFunction', false, { errMsg: 'local preview sandbox disables cloud' }, options.name || '')
    }
  }
  project.register(definition => { app = definition }, wx, getApp, getCurrentPages, requireFrom('app.js'))
  const launch = { path: project.entry, query: project.query }
  app.onLaunch?.(launch)
  app.onShow?.(launch)
  open(entries.get(project.entry), project.query, 'reLaunch')
}
