// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { NetworkPolicyRulesView } from './NetworkPolicyRulesView'
import { summarizeNetworkPolicy } from '../../../utils/network-policy-summary'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const pods = Array.from({ length: 13 }, (_, i) => ({ podSelector: { matchLabels: { app: `app-${i}` } } }))
const ips = Array.from({ length: 13 }, (_, i) => ({ ipBlock: { cidr: `10.0.${i * 2}.0/24` } }))
const view = (from: unknown[]) => <NetworkPolicyRulesView summary={summarizeNetworkPolicy({ podSelector: {}, ingress: [{ from }] }, 'ns')} />

describe('NetworkPolicyRulesView live updates', () => {
  it('keeps a filter on its own group when an earlier group disappears', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => root.render(view([...pods, ...ips])))
    const input = element.querySelector('input[type=search]') as HTMLInputElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'app-1')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => root.render(view(ips)))
    expect(element.textContent).not.toContain('No matches')
    expect(element.querySelectorAll('[data-chip]').length).toBeGreaterThan(0)
    await act(async () => root.unmount())
    element.remove()
  })

  it('does not move a filter onto the next rule when a rule is deleted', async () => {
    const rule = (prefix: string) => ({ from: Array.from({ length: 13 }, (_, i) => ({ podSelector: { matchLabels: { app: `${prefix}${i}` } } })) })
    const render = (rules: unknown[]) => <NetworkPolicyRulesView summary={summarizeNetworkPolicy({ podSelector: {}, ingress: rules }, 'ns')} />
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => root.render(render([rule('frontend'), rule('backend')])))
    const input = element.querySelector('input[type=search]') as HTMLInputElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'frontend1')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => root.render(render([rule('backend')])))
    expect(element.textContent).not.toContain('No matches')
    expect(element.textContent).toContain('backend0')
    await act(async () => root.unmount())
    element.remove()
  })

  it('does not move a filter onto a rule that differs only in its middle peers', async () => {
    const rule = (middle: string) => ({ from: Array.from({ length: 13 }, (_, i) => ({ podSelector: { matchLabels: { app: i === 6 ? middle : `app-${i}` } } })) })
    const render = (rules: unknown[]) => <NetworkPolicyRulesView summary={summarizeNetworkPolicy({ podSelector: {}, ingress: rules }, 'ns')} />
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => root.render(render([rule('frontend'), rule('backend')])))
    const input = element.querySelector('input[type=search]') as HTMLInputElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'frontend')
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => root.render(render([rule('backend')])))
    expect(element.textContent).not.toContain('No matches')
    expect((element.querySelector('input[type=search]') as HTMLInputElement).value).toBe('')
    await act(async () => root.unmount())
    element.remove()
  })

  it('keeps the filter on an unchanged group when another group in the rule changes', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => root.render(view([...pods, ...ips])))
    const ipInput = element.querySelectorAll('input[type=search]')[1] as HTMLInputElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(ipInput, '10.0.4.')
      ipInput.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => root.render(view([...pods.slice(1), ...ips])))
    const inputs = element.querySelectorAll('input[type=search]')
    expect((inputs[inputs.length - 1] as HTMLInputElement).value).toBe('10.0.4.')
    await act(async () => root.unmount())
    element.remove()
  })
})
