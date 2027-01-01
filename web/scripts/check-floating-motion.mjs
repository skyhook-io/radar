#!/usr/bin/env node
// Guard: no floating panel that appears and vanishes with no motion.
// `{open && <div className="absolute … bg-theme-raised …">` mounts and unmounts
// in one frame. Use <PopoverSurface open={open}> (DESIGN.md §7 Motion), or a
// shared menu: SelectMenu, RowActionMenu.
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import ts from 'typescript'

const ROOTS = ['src', '../packages/k8s-ui/src']
// Readouts that follow the pointer across a chart: a fade would trail it.
const FOLLOWS_POINTER = ['charts/AreaChart.tsx', 'ui/MetricsChart.tsx', 'cost/CostTrendChart.tsx']
const offenders = []

function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) walk(p)
    else if (p.endsWith('.tsx') && !p.includes('.test.') && !FOLLOWS_POINTER.some((f) => p.endsWith(f))) scan(p)
  }
}

function unwrap(node) {
  while (ts.isParenthesizedExpression(node)) node = node.expression
  if (ts.isCallExpression(node) && /createPortal$/.test(node.expression.getText())) return unwrap(node.arguments[0])
  return node
}

function scan(file) {
  const src = ts.createSourceFile(file, readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const visit = (node) => {
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
      const shown = unwrap(node.right)
      const tag = ts.isJsxElement(shown) ? shown.openingElement : null
      if (tag && /^[a-z]/.test(tag.tagName.getText(src))) {
        const attrs = tag.attributes.getText(src)
        const floats = /\b(absolute|fixed)\b/.test(attrs) && /\bbg-theme-raised\b|\bdialog\b/.test(attrs) && /\bshadow-/.test(attrs)
        // Driven by a presence hook: the condition only says whether it is in the DOM.
        const animated = /TRANSITION_|animate-/.test(attrs)
        if (floats && !animated) {
          const { line } = src.getLineAndCharacterOfPosition(tag.getStart(src))
          offenders.push(`${file}:${line + 1}  {${node.left.getText(src).slice(0, 50)} && <${tag.tagName.getText(src)}>}`)
        }
      }
    }
    ts.forEachChild(node, visit)
  }
  visit(src)
}

ROOTS.forEach(walk)
if (offenders.length) {
  console.error(`\n✖ Found ${offenders.length} floating panel(s) that open and close with no motion.`)
  console.error('  Use <PopoverSurface open={…}> instead of {open && <div …>}.\n')
  for (const o of offenders) console.error('  ' + o)
  console.error('')
  process.exit(1)
}
console.log('✓ floating panels ease in and out')
