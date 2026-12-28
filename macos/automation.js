// Installed only inside the generated local preview. Keep references tied to
// live nodes, never map an expired reference to a different element.
function localAutomation(stack, bar, navigate, report, obs = {}) {
  const current = () => stack.at(-1)
  const route = () => current().entry.route
  let refs = new WeakMap(), nextRef = 1, generation = 0, active, outgoing, running
  function pageShown() {
    active = current()
    refs = new WeakMap()
    generation++
  }
  function visible(el) {
    if (el.checkVisibility) return el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })
    // Older WebKit on macOS 14.
    if (getComputedStyle(el).visibility !== 'visible') return false
    for (let node = el; node; node = node.parentElement) {
      if (getComputedStyle(node).opacity === '0') return false
    }
    return true
  }
  function elements() {
    const result = []
    const nodes = [...active.container.querySelectorAll('button,[role=button],text,view,wx-button,wx-text,wx-view'),
      ...bar.querySelectorAll('button')]
    for (const el of nodes) {
      const tag = el.localName
      const button = el.matches('button,[role=button],wx-button')
      if (!button && (el.childElementCount || el.closest('button,[role=button],wx-button'))) continue
      const r = el.getBoundingClientRect()
      if (r.width <= 0 || r.height <= 0 || r.bottom <= 0 || r.top >= innerHeight ||
          r.right <= 0 || r.left >= innerWidth || !visible(el)) continue
      const text = el.innerText.trim().replace(/\s+/g, ' ').slice(0, 160)
      if (!text && !button) continue
      if (!refs.has(el)) refs.set(el, '@e' + nextRef++)
      result.push({ el, info: {
        ref: refs.get(el), tag, role: button ? 'button' : 'text', text, in_viewport: true,
        disabled: !!el.disabled || el.getAttribute('aria-disabled') === 'true',
        rect: { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) }
      } })
    }
    return result
  }

  function inspect(depth, max) {
    const nodes = depth === 'light' ? null : elements()
    // Numeric counters and flags only. Do not serialize strings, storage,
    // input values, launch parameters or arbitrary nested page objects.
    const values = Object.entries(current().page.data || {}).filter(([k, v]) =>
      /^[a-zA-Z][a-zA-Z0-9_]{0,48}$/.test(k) && !/token|pass|secret|key|phone|uin|account|session|auth|code|id$/i.test(k) &&
      (typeof v === 'boolean' || Number.isFinite(v)))
    const preview = values.slice(0, depth === 'full' ? 60 : 6)
    const data = {
      ok: true, depth, renderer_type: 'webview', framework: 'glass-easel', window_hidden: false,
      page_stack: stack.map((item, index) => ({ index, route: item.entry.route, active: item === current() })),
      active_page: { route: route(), data_keys: preview.map(([k]) => k),
        data_preview: Object.fromEntries(preview), data_truncated: Object.keys(current().page.data || {}).length > preview.length },
      capabilities: { dom_ui: true, tap_xy: false, screenshot_window: false, network_capture: false,
        recommended_flow: 'inspect(ui)+tap' }
    }
    if (nodes) {
      data.page_generation = generation
      data.ui = {
        viewport: { width: innerWidth, height: innerHeight }, scroll: { x: scrollX, y: scrollY },
        total_matched: nodes.length, truncated: nodes.length > max,
        elements: nodes.slice(0, max).map(n => n.info)
      }
    }
    return data
  }

  function tap(step) {
    const nodes = elements()
    let node
    if (step.ref) node = nodes.find(n => n.info.ref === step.ref)
    else {
      const candidates = nodes.filter(n => n.info.role === 'button' && n.info.text.includes(step.text))
      const matches = candidates.filter(n => n.info.text === step.text)
      if (step.match_mode !== 'exact') matches.push(...candidates.filter(n => n.info.text !== step.text))
      node = matches[step.index || 0]
    }
    if (!node) return step.ref ? 'stale_ref' : 'not_found'
    const { el, info } = node
    if (info.role !== 'button') return 'not_a_button'
    if (info.disabled) return 'disabled'
    const r = el.getBoundingClientRect()
    const clientX = (Math.max(0, r.left) + Math.min(innerWidth, r.right)) / 2
    const clientY = (Math.max(0, r.top) + Math.min(innerHeight, r.bottom)) / 2
    const hit = document.elementFromPoint(clientX, clientY)
    if (!hit || !el.contains(hit)) return 'obscured'
    if (bar.contains(el)) el.click()
    else {
      // GlassEasel turns a paired mouse down/up into a tap.
      for (const type of ['mousedown', 'mouseup', 'click']) {
        el.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, clientX, clientY,
          view: window, buttons: type === 'mousedown' ? 1 : 0 }))
      }
    }
  }

  const tick = () => new Promise(resolve => setTimeout(resolve, 20))
  async function act(step) {
    const before = route(), started = Date.now()
    let code
    if (step.action === 'tap') code = tap(step)
    else if (step.action === 'back') code = navigate('navigateBack', { delta: step.delta || 1 })
    else if (step.action === 'navigate') code = navigate(step.method, { url: step.path })
    else if (step.action === 'scroll') window.scrollBy(0, (step.direction === 'up' ? -1 : 1) * (step.distance || 420))
    else code = 'unknown_action'
    if (!code) {
      await tick()
      while (!current()?.ready && Date.now() - started < 1500) await tick()
      if (!current()?.ready) code = 'page_not_ready'
    }
    const after = route()
    return { ok: !code, action: step.action, elapsed_ms: Date.now() - started,
      ...(code ? { code, error: code } : {}),
      causal_trace: { route: { before, after, changed: before !== after } } }
  }

  async function execute(seq, task) {
    if (task.query === 'console') {
      const level = (task.filter || '').toLowerCase()
      const limit = Math.min(Math.max(Number(task.limit) || 50, 1), 100)
      let items = (obs.consoleLogs || []).slice()
      if (level && level !== 'all') items = items.filter(m => m.level === level)
      if (items.length > limit) items = items.slice(-limit)
      return { ok: true, count: items.length, level: level || 'all', messages: items }
    }
    if (task.query === 'wxapi') {
      const apiFilter = (task.filter || '').toLowerCase()
      const limit = Math.min(Math.max(Number(task.limit) || 50, 1), 100)
      let items = (obs.wxapiLogs || []).slice()
      if (apiFilter) items = items.filter(m => String(m.api || '').toLowerCase().includes(apiFilter))
      if (items.length > limit) items = items.slice(-limit)
      return { ok: true, count: items.length, filter: apiFilter, records: items }
    }
    if (!task.steps?.length) return inspect(task.depth, task.max_elements)
    const results = [], start = route(), started = Date.now()
    for (const step of task.steps) {
      if (running !== seq) return
      const result = await act(step)
      results.push(result)
      if (!result.ok && !task.continue) break
    }
    const out = task.batch ? {
      ok: results.every(r => r.ok), results, steps_total: task.steps.length,
      steps_executed: results.length, steps_succeeded: results.filter(r => r.ok).length,
      route: { start, end: route(), changed: start !== route() }, elapsed_ms: Date.now() - started
    } : results[0]
    if (task.depth !== 'none') out.after_inspect = inspect(task.depth, task.max_elements)
    return out
  }

  window.__workbenchNext = (seq, part) => {
    if (!outgoing || outgoing.seq !== seq) return
    const chunks = outgoing.chunks
    if (part >= chunks.length) {
      outgoing = null
      report()
    } else {
      document.title = ['WorkbenchUI', seq, part, chunks.length, chunks[part]].join('-')
    }
  }
  window.__workbenchCancel = seq => {
    if (running !== seq) return
    running = null
    outgoing = null
    report()
  }
  async function run(seq, task) {
    running = seq
    let result
    try { result = await execute(seq, task) }
    catch { result = { ok: false, code: 'observation_failed' } }
    if (running !== seq || document.title === 'WorkbenchError') return
    const encode = data => new TextEncoder().encode(JSON.stringify({ index: current().entry.index, depth: stack.length, data }))
    let bytes = encode(result)
    if (bytes.length > 32768 && (result.ui || result.after_inspect?.ui)) {
      const ui = result.ui || result.after_inspect.ui
      ui.truncated = true
      while (ui.elements.length && bytes.length > 32768) {
        ui.elements.length = Math.floor(ui.elements.length * 0.75)
        bytes = encode(result)
      }
    }
    if (bytes.length > 32768) bytes = encode({ ok: false, code: 'observation_too_large' })
    const b64 = btoa(String.fromCharCode(...bytes))
    const direct = window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.workbench
    if (direct && typeof direct.postMessage === 'function') {
      outgoing = null
      direct.postMessage({ seq, data: b64 })
      report()
      return
    }
    // WKWebView/WMPF fallback: 49 fragments cover the full 32 KiB response.
    outgoing = { seq, chunks: b64.match(/.{1,900}/g) }
    window.__workbenchNext(seq, 0)
  }
  return { run, pageShown, sending: () => !!outgoing }
}
