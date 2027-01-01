#!/usr/bin/env node
// Guards for DESIGN.md §7 Motion, each with one right answer:
//
// No floating panel that appears and vanishes with no motion.
// `{open && <div className="absolute … bg-theme-raised …">` mounts and unmounts
// in one frame. Use <PopoverSurface open={open}> (DESIGN.md §7 Motion), or a
// shared menu: SelectMenu, RowActionMenu.
//
// No native <details>: it snaps open. Use <Disclosure>, or <Collapse>.
//
// No literal `behavior: 'smooth'`: it ignores reduced motion. Use scrollBehavior().
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import ts from 'typescript'

const ROOTS = ['src', '../packages/k8s-ui/src']
// Readouts that follow the pointer across a chart: a fade would trail it.
const FOLLOWS_POINTER = ['charts/AreaChart.tsx', 'ui/MetricsChart.tsx', 'cost/CostTrendChart.tsx']
const offenders = []
const details = []
const smoothScrolls = []

function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) walk(p)
    else if (/\.tsx?$/.test(p) && !p.includes('.test.')) scan(p)
  }
}

function unwrap(node) {
  while (ts.isParenthesizedExpression(node)) node = node.expression
  if (ts.isCallExpression(node) && /createPortal$/.test(node.expression.getText())) return unwrap(node.arguments[0])
  return node
}

// 'smooth' itself, cast or in parentheses, or as either result of a ternary, ?? or ||.
function canBeSmooth(value) {
  if (ts.isConditionalExpression(value)) return canBeSmooth(value.whenTrue) || canBeSmooth(value.whenFalse)
  if (ts.isBinaryExpression(value)) return /^(\?\?|\|\|)$/.test(value.operatorToken.getText()) && (canBeSmooth(value.left) || canBeSmooth(value.right))
  if (ts.isParenthesizedExpression(value) || ts.isAsExpression(value) || ts.isSatisfiesExpression(value)) return canBeSmooth(value.expression)
  return ts.isStringLiteralLike(value) && value.text === 'smooth'
}

function scan(file) {
  const followsPointer = FOLLOWS_POINTER.some((f) => file.endsWith(f))
  const src = ts.createSourceFile(file, readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true, file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS)
  const at = (node) => `${file}:${src.getLineAndCharacterOfPosition(node.getStart(src)).line + 1}`
  const check = (condition, branch) => {
    const shown = unwrap(branch)
    const tag = ts.isJsxElement(shown) ? shown.openingElement : ts.isJsxSelfClosingElement(shown) ? shown : null
    if (!tag) return
    const name = tag.tagName.getText(src)
    const attrs = tag.attributes.getText(src)
    const floats = /^[a-z]/.test(name) && /\b(absolute|fixed)\b/.test(attrs) && /\bbg-theme-raised\b|\bdialog\b/.test(attrs) && /\bshadow-/.test(attrs)
    // Driven by a presence hook: the condition only says whether it is in the DOM.
    const animated = /TRANSITION_|animate-/.test(attrs)
    // `{open && <PopoverSurface open={open}>}` takes the popover away before its exit.
    const open = /\bopen=\{([^}]*)\}/.exec(attrs)?.[1]
    const shownWhen = condition.getText(src)
    const cutShort = name === 'PopoverSurface' && [shownWhen, ...shownWhen.split(/\s*&&\s*/)].includes(open)
    if ((floats && !animated) || cutShort) {
      offenders.push(`${at(tag)}  {${condition.getText(src).slice(0, 50)} && <${name}>}`)
    }
  }
  const visit = (node) => {
    if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && node.tagName.getText(src) === 'details') details.push(at(node))
    if (ts.isPropertyAssignment(node) && node.name.text === 'behavior' && canBeSmooth(node.initializer)) smoothScrolls.push(at(node))
    if (!followsPointer && ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) check(node.left, node.right)
    if (!followsPointer && ts.isConditionalExpression(node)) { check(node.condition, node.whenTrue); check(node.condition, node.whenFalse) }
    ts.forEachChild(node, visit)
  }
  visit(src)
}

ROOTS.forEach(walk)
const report = (found, problem, fix) => {
  if (!found.length) return
  process.exitCode = 1
  console.error(`\n✖ Found ${found.length} ${problem}.\n  ${fix}\n`)
  for (const o of found) console.error('  ' + o)
  console.error('')
}
report(offenders, 'floating panel(s) that open and close with no motion', 'Use <PopoverSurface open={…}> instead of {open && <div …>}.')
report(details, 'native <details> element(s), which snap open', 'Use <Disclosure>, or <Collapse> with <CollapseChevron>.')
report(smoothScrolls, "literal behavior: 'smooth' scroll(s), which ignore reduced motion", 'Use behavior: scrollBehavior() from utils/animation.')
if (!process.exitCode) console.log('✓ motion goes through the shared pieces')
