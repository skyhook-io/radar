#!/usr/bin/env node
// Guard: Monaco, ELK, Shiki, XYFlow, xterm, yaml, and Velero/CNPG helpers stay
// out of what the browser loads at startup. Each is loaded on first use (YAML
// editor/parser, traffic layout, syntax-highlighted code viewer, topology graph,
// bottom terminal/logs dock, or CRD-gated integration views); one static import
// of any from startup code would quietly put hundreds of kilobytes or megabytes
// back on every page load. Walks the built index.html's entry script,
// modulepreload links and stylesheets, follows each chunk's static imports
// (dynamic import() calls are the point and are not followed), and looks for
// content each library carries rather than chunk names alone.
//
// Usage: node scripts/check-startup-bundle.mjs [dist-dir]   (default: dist)
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'

const LIBRARIES = [
  { name: 'ELK', files: /^elk/i, markers: ['org.eclipse.elk'] },
  {
    name: 'Monaco',
    files: /^monaco/i,
    js: ['MonacoEnvironment', 'editor.action.formatDocument'],
    css: ['.monaco-scrollable-element', '.codicon'],
  },
  {
    name: 'Shiki',
    files: /^shiki/i,
    js: ['createHighlighterCore', 'vscode-oniguruma', 'createOnigurumaEngine', 'ShikiError'],
    css: [],
  },
  {
    name: 'XYFlow / xterm',
    files: /^(?:xyflow|xterm|ui)-/i,
    js: ['react-flow__renderer', 'xterm-helper-textarea'],
    css: ['.react-flow__edgelabel-renderer', '.xterm-helper-textarea'],
  },
  {
    name: 'yaml',
    files: /^yaml-/i,
    js: ['yaml.document', 'YAMLParseError'],
    css: [],
    verifyInAssets: true,
  },
  {
    name: 'Velero / CNPG / agent integration helpers',
    files: /^resource-utils-(?:velero|cnpg|kagent)-/i,
    js: [
      'WaitingForPluginOperationsPartiallyFailed',
      'The Velero server has no pods, so nothing submits backups.',
      'some Velero data could not be read, so nothing found does not mean nothing needs attention.',
      'Cluster is unrecoverable and needs manual intervention',
      'cnpgNoDeclarativeBackup',
      'ActorTemplateRetrying',
      'past Radar’s stuck threshold',
    ],
    css: [],
    verifyInAssets: true,
  },
]

// Markers that must not appear in ANY emitted dist/assets/ chunk — importing
// the top-level 'shiki' barrel pulls Oniguruma WASM and ~300 unused grammars.
const FORBIDDEN_DIST_MARKERS = [
  { name: 'Shiki Oniguruma WASM engine', markers: ['emscripten_resize_heap', 'onig.wasm'] },
  { name: 'Shiki full grammar bundle', markers: ['source.emacs.lisp', 'source.wolfram', 'source.fortran'] },
]

const dist = resolve(process.argv[2] ?? 'dist')
const indexPath = join(dist, 'index.html')
if (!existsSync(indexPath)) {
  console.error(`check-startup-bundle: ${relative(process.cwd(), indexPath)} not found; build the frontend first.`)
  process.exit(1)
}
const html = readFileSync(indexPath, 'utf8')

const attr = (tag, name) => tag.match(new RegExp(`\\s${name}\\s*=\\s*["']([^"']+)["']`, 'i'))?.[1]
const local = (href) => href && !/^([a-z]+:)?\/\//i.test(href) && !href.startsWith('data:')
const fromIndex = (href) => join(dist, href.replace(/^\.?\//, ''))

const roots = []
for (const tag of html.match(/<script\b[^>]*>/gi) ?? []) {
  const src = attr(tag, 'src')
  if (local(src) && /type\s*=\s*["']module["']/i.test(tag)) roots.push(fromIndex(src))
}
for (const tag of html.match(/<link\b[^>]*>/gi) ?? []) {
  const rel = attr(tag, 'rel')?.toLowerCase()
  const href = attr(tag, 'href')
  if (local(href) && (rel === 'modulepreload' || rel === 'stylesheet')) roots.push(fromIndex(href))
}
if (!roots.some((f) => f.endsWith('.js'))) {
  console.error('check-startup-bundle: index.html has no module entry script; the guard cannot check anything.')
  process.exit(1)
}

// Static `import … from "./x.js"`, `import "./x.js"` and `export … from "./x.js"`.
// The excluded characters keep a match inside one statement and away from
// import("./x.js").
const STATIC_IMPORT = /\b(?:import|export)\b[^'"`();]*?["'](\.\.?\/[^"']+)["']/g

const startup = new Set()
const queue = [...roots]
while (queue.length) {
  const file = queue.pop()
  if (startup.has(file)) continue
  if (!existsSync(file)) {
    console.error(`check-startup-bundle: ${relative(dist, file)} is referenced at startup but missing from the build.`)
    process.exit(1)
  }
  startup.add(file)
  if (!file.endsWith('.js')) continue
  for (const [, spec] of readFileSync(file, 'utf8').matchAll(STATIC_IMPORT)) {
    queue.push(resolve(dirname(file), spec))
  }
}

const offenders = []
for (const file of startup) {
  const base = file.slice(file.lastIndexOf('/') + 1)
  const content = readFileSync(file, 'utf8')
  const isCss = file.endsWith('.css')
  for (const lib of LIBRARIES) {
    if (lib.files.test(base)) offenders.push(`${relative(dist, file)}: named as a ${lib.name} chunk`)
    const markers = lib.markers ?? (isCss ? lib.css : lib.js)
    for (const marker of markers) {
      if (content.includes(marker)) offenders.push(`${relative(dist, file)}: contains ${lib.name} ("${marker}")`)
    }
  }
}

const requiredAssetMarkers = new Set(
  LIBRARIES.filter((lib) => lib.verifyInAssets).flatMap((lib) => lib.js ?? []),
)

const assetsDir = join(dist, 'assets')
if (existsSync(assetsDir)) {
  for (const name of readdirSync(assetsDir)) {
    if (name.endsWith('.wasm') && /onig/i.test(name)) {
      offenders.push(`assets/${name}: emitted Oniguruma WASM binary — use shiki/engine/javascript instead`)
      continue
    }
    if (!name.endsWith('.js')) continue
    const content = readFileSync(join(assetsDir, name), 'utf8')
    for (const marker of requiredAssetMarkers) {
      if (content.includes(marker)) requiredAssetMarkers.delete(marker)
    }
    for (const rule of FORBIDDEN_DIST_MARKERS) {
      for (const marker of rule.markers) {
        if (content.includes(marker)) {
          offenders.push(`assets/${name}: contains ${rule.name} ("${marker}") — import from shiki/core + explicit langs/themes instead of top-level 'shiki'`)
          break
        }
      }
    }
  }
}

for (const marker of requiredAssetMarkers) {
  offenders.push(`stale guard marker "${marker}" not found in any built dist/assets/*.js chunk — update check-startup-bundle.mjs so the guard cannot pass silently`)
}

const kb = (file) => `${(statSync(file).size / 1024).toFixed(0)} kB`
const listing = [...startup].sort().map((f) => `  ${relative(dist, f)}  ${kb(f)}`).join('\n')

if (offenders.length) {
  console.error('Heavy lazy-only modules (Monaco, ELK, Shiki, XYFlow, xterm, yaml, or Velero/CNPG helpers) regressed into the startup bundle (or emitted full Shiki grammars/WASM). Load via dynamic import() or leaf subpath.\n')
  console.error(offenders.map((o) => `  ${o}`).join('\n'))
  console.error(`\nStartup files:\n${listing}`)
  process.exit(1)
}
console.log(`Startup bundle is free of Monaco, ELK, Shiki, XYFlow, xterm, yaml, and Velero/CNPG helpers (${startup.size} files):\n${listing}`)
