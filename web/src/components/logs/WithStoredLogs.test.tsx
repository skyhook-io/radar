// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { StoredLogsAction, WithStoredLogs } from './WithStoredLogs'

it('shows the link once: above logs, or inside the view that has none', () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const element = document.createElement('div')
  const root = createRoot(element)
  const render = (href: string | undefined, empty: boolean) => act(() => root.render(
    <WithStoredLogs href={href}><main>{empty ? <StoredLogsAction /> : 'log lines'}</main></WithStoredLogs>))
  const links = () => [...element.querySelectorAll('a')].map((a) => (a.closest('main') ? 'inside' : 'above'))

  render('https://oo.example/web/logs', false)
  expect(links()).toEqual(['above'])
  render('https://oo.example/web/logs', true)
  expect(links()).toEqual(['inside'])
  render(undefined, true)
  expect(links()).toEqual([])
  render('https://oo.example/web/logs', false)
  expect(links()).toEqual(['above'])
  act(() => root.unmount())
})
