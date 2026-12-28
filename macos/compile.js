// The compiler never evaluates the project's JS. The signed native host loads
// the generated document into its sandboxed WMPF preview renderer.
'use strict'
function normalizeWXML(source) {
  return source.replace(/<([A-Za-z][\w:-]*)((?:"[^"]*"|'[^']*'|[^>"'])*)>/g, (_, tag, body) =>
    '<' + tag + body.replace(/"[^"]*"|'[^']*'|(\s)(capture-bind|capture-catch|mut-bind|bind|catch)([A-Za-z][A-Za-z0-9_-]*)(\s*=)/g,
      (m, ws, prefix, event, eq) => ws ? ws + prefix + ':' + event + eq : m) + '>'
  )
}

function withTemplates(templates, collect) {
  const group = new exports.TmplGroup()
  try {
    for (const [path, source] of Object.entries(templates)) {
      const failure = group.addTmpl(path, normalizeWXML(source)).find(issue => issue.isError)
      if (failure) {
        throw new Error(`${path}.wxml:${failure.startLine + 1}:${failure.startColumn + 1} ${failure.message}`)
      }
    }
    return collect(group)
  } finally {
    group.free()
  }
}

// Discover literal references without executing any project code.
function dependencies(json) {
  const input = JSON.parse(json)
  const Scripts = Object.create(null), Templates = Object.create(null)
  for (const [name, source] of Object.entries(input.Scripts)) {
    const refs = new Set()
    let tree
    try {
      tree = acorn.parse(source, { ecmaVersion: 'latest', locations: true })
    } catch (err) {
      throw new Error(`${name}:${err.loc?.line || 1}:${(err.loc?.column || 0) + 1} ${err.message}`)
    }
    const pending = [tree]
    while (pending.length) {
      const node = pending.pop()
      if (node.type === 'CallExpression' && node.callee.type === 'Identifier' && node.callee.name === 'require') {
        const [arg] = node.arguments
        if (node.arguments.length !== 1 || arg.type !== 'Literal' || typeof arg.value !== 'string') {
          throw new Error(`${name}:${node.loc.start.line}:${node.loc.start.column + 1} require 需要本地路径字符串常量`)
        }
        refs.add(arg.value)
      }
      for (const child of Object.values(node)) {
        if (Array.isArray(child)) {
          for (const item of child) if (item?.type) pending.push(item)
        } else if (child?.type) pending.push(child)
      }
    }
    Scripts[name] = [...refs]
  }
  const names = Object.keys(input.Templates)
  if (names.length) {
    withTemplates(input.Templates, group => {
      for (const name of names) Templates[name] = group.getDirectDependencies(name)
    })
  }
  return JSON.stringify({ Scripts, Templates })
}

function compilePage(page) {
  return `{
    route: ${JSON.stringify(page.Route)},
    style: ${JSON.stringify(css(page.Style))},
    config: ${JSON.stringify(page.Config)},
    register(Page, wx, getApp, getCurrentPages, require, Component, Behavior) {
      ${page.Script}
    }
  }`
}

function compileModule([filename, source]) {
  const code = filename.endsWith('.json') ? `module.exports = JSON.parse(${JSON.stringify(source)})` : source
  return `[${JSON.stringify(filename)}, function(module, exports, require, wx, getApp, getCurrentPages, Behavior) {
    ${code}
  }]`
}

const css = s => s.replace(/(-?\d+(?:\.\d+)?)rpx/g, (_, n) => Number(n)/7.5 + 'vw')
const script = s => s.replace(/<\/script/gi, '<\\/script')
function compileProject(json, engine, adapter, runtime) {
  const input = JSON.parse(json)
  const start = `startProject({
  entry: ${JSON.stringify(input.Entry)},
  tabBar: ${JSON.stringify(input.TabBar)},
  query: ${JSON.stringify(input.Query || {})},
  global: ${JSON.stringify(input.Global || {})},
  templates: ${withTemplates(input.Templates, group => group.getTmplGenObjectGroups())},
  requires: JSON.parse(${JSON.stringify(JSON.stringify(input.Requires))}),
  modules: new Map([${Object.entries(input.Modules || {}).map(compileModule).join(',\n')}]),
  components: [${(input.Components || []).map(compilePage).join(',\n')}],
  register(App, wx, getApp, getCurrentPages, require) {
    ${input.Script}
  },
  pages: [${input.Pages.map(compilePage).join(',\n')}]
})`

  return `<!doctype html><html><head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<style>body{margin:0;font:16px system-ui,sans-serif;background:#f4f6f8}
page,view{display:block}button{font:inherit;width:100%;padding:12px;border:0;cursor:pointer}
${css(input.Style).replace(/<\/style/gi, '<\\/style')}</style>
<style id="page-style"></style></head>
<body>
<script>window.onerror=()=>{document.title='WorkbenchError'}</script>
<script>${engine}</script>
<script>
const adapter={}
;((require,exports)=>{${adapter}
})(()=>glassEasel,adapter)
${runtime}
${script(start)}
</script></body></html>`
}
