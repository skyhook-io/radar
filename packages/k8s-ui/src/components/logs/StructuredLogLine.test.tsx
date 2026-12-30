// @vitest-environment jsdom
import { act } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { detectLevel } from '../../utils/log-level'
import { StructuredLogLine } from './StructuredLogLine'

const render = (content: string) => renderToStaticMarkup(<StructuredLogLine content={content} level="info" wordWrap={false} />)

describe('StructuredLogLine summary', () => {
  it('shows a CloudNativePG PostgreSQL record by its own message and severity', () => {
    const html = render(
      JSON.stringify({
        level: 'info',
        logger: 'postgres',
        msg: 'record',
        record: { error_severity: 'FATAL', message: 'terminating connection due to administrator command' },
      }),
    )
    expect(html).toContain('terminating connection due to administrator command')
    expect(html).toContain('FATAL')
    expect(html).not.toContain('>record<')
  })

  it('keeps msg for ordinary structured lines', () => {
    const html = render(JSON.stringify({ level: 'info', msg: 'Fencing status changed', record: 'not an object' }))
    expect(html).toContain('Fencing status changed')
  })

  it.each([
    { msg: 'record' },
    { logger: 'worker', msg: 'record' },
    { logger: 'postgres', msg: 'wrapper message' },
  ])('keeps unrelated record fields out of the summary: %j', (fields) => {
    const html = render(JSON.stringify({ level: 'info', ...fields, record: { error_severity: 'FATAL', message: 'unrelated nested text' } }))
    expect(html).toContain(`>${fields.msg}<`)
    expect(html).toContain('INFO')
    expect(html).not.toContain('unrelated nested text')
    expect(html).not.toContain('FATAL')
  })

  it('requires PostgreSQL record evidence before selecting a nested message', () => {
    const html = render(JSON.stringify({ level: 'info', logger: 'postgres', msg: 'record', record: { message: 'unverified nested text' } }))
    expect(html).toContain('>record<')
    expect(html).not.toContain('unverified nested text')
  })

  it.each([
    { line: 'level=40 levelname=ERROR msg="startup failed"', wantLevel: 'error', wantBadge: 'ERROR' },
    { line: 'severity=17 severityText=ERROR msg="cannot open WAL"', wantLevel: 'error', wantBadge: 'ERROR' },
    { line: 'ts=now severity=error level=info msg="failed"', wantLevel: 'info', wantBadge: 'INFO' },
    { line: 'level=INFO msg="client log level set" level=error', wantLevel: 'info', wantBadge: 'INFO' },
    { line: 'ts=now level=error, severity=info msg="failed"', wantLevel: 'error', wantBadge: 'ERROR' },
    { line: 'ts=now host=svc-error:8080 level=info msg="connected"', wantLevel: 'info', wantBadge: 'INFO' },
    { line: 'ts=now msg=Error: level=info', wantLevel: 'info', wantBadge: 'INFO' },
    { line: 'ts=now msg=[log] level=error', wantLevel: 'error', wantBadge: 'ERROR' },
    { line: 'ts=now msg=[INFO] level=error', wantLevel: 'error', wantBadge: 'ERROR' },
    { line: 'ts=now msg=java.lang.IllegalStateException: level=info', wantLevel: 'info', wantBadge: 'INFO' },
    { line: 'ts=now level=info "upstream level=error ok" status=200', wantLevel: 'info', wantBadge: 'INFO' },
  ])('matches detectLevel severity and rendered badge on mixed logfmt: $line', ({ line, wantLevel, wantBadge }) => {
    const detected = detectLevel(line)
    expect(detected.level).toBe(wantLevel)
    expect(detected.source).toBe('structured')
    const html = renderToStaticMarkup(<StructuredLogLine content={line} level={detected.level} isLogfmt wordWrap={false} />)
    expect(html).toContain(`>${wantBadge}<`)
  })
})

it.each([false, true])('keeps annotations intact with word wrapping, expanded=%s', (expanded) => {
  const html = renderToStaticMarkup(<StructuredLogLine content={JSON.stringify({ level: 'info', msg: 'normal words', token: 'x'.repeat(400) })} level="info" wordWrap defaultExpanded={expanded} />)
  expect(html).toMatch(/inline-block whitespace-nowrap[^>]*>\{3 fields\}/)
  expect(html).toContain('[overflow-wrap:anywhere]')
  expect(html).not.toContain('break-all')
})

it('filters expanded strings, numbers and booleans by their displayed value', () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const filter = vi.fn()
  const message = 'true null 123 "quoted"\nnext'
  const host = document.createElement('div')
  const root = createRoot(host)
  try {
    act(() => root.render(<StructuredLogLine content={JSON.stringify({ msg: message, number: -12.5, ready: true, empty: null, html: '<script>unsafe</script>' })} level="info" wordWrap defaultExpanded onFilterValue={filter} />))
    const buttons = [...host.querySelectorAll('button')]
    for (const value of [message, '-12.5', 'true', '<script>unsafe</script>']) {
      const button = buttons.find((button) => button.getAttribute('aria-label') === `Filter to lines containing ${value}`)
      expect(button).toBeDefined()
      act(() => button!.click())
      expect(filter).toHaveBeenLastCalledWith(value)
    }
    expect(host.querySelector('script')).toBeNull()
    expect(buttons.some((button) => button.getAttribute('aria-label') === 'Filter to lines containing null')).toBe(false)
  } finally {
    act(() => root.unmount())
  }
})

describe('StructuredLogLine without summary fields', () => {
  it('shows the line itself instead of only a field count', () => {
    const line = '2026-11-04T10:25:18Z INFO northstar.train step=4280 loss=1.73 lr=0.00015 tokens_per_sec=48200'
    const html = renderToStaticMarkup(<StructuredLogLine content={line} level="info" wordWrap={false} isLogfmt />)
    expect(html).toContain('step=4280 loss=1.73')
    expect(html).toContain('northstar.train')
  })

  it('treats a blank message as no summary', () => {
    const html = render(JSON.stringify({ level: 'info', msg: '', step: 4280 }))
    expect(html).toContain('4280')
    const logfmt = renderToStaticMarkup(<StructuredLogLine content={'level=info msg="" step=4280 loss=1.73'} level="info" wordWrap={false} isLogfmt />)
    expect(logfmt).toContain('step=4280 loss=1.73')
  })

  it('keeps msg-only summaries free of the raw line', () => {
    const html = render(JSON.stringify({ level: 'info', msg: 'ready', extra: 'hidden-detail' }))
    expect(html).toContain('ready')
    expect(html).not.toContain('hidden-detail')
  })
})
