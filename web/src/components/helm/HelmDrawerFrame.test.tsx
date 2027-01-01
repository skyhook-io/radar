// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { DialogPortal } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { HelmDrawerFrame } from './HelmDrawerFrame'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('closes on Escape once, not again while it slides out', async () => {
  const onClose = vi.fn()
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const show = (isOpen: boolean) => act(async () => root.render(<HelmDrawerFrame isOpen={isOpen} isLeaving={!isOpen} onClose={onClose} rightInset={0}>release</HelmDrawerFrame>))
  const escape = () => act(async () => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  await show(true)
  await escape()
  expect(onClose).toHaveBeenCalledTimes(1)
  await show(false)
  await escape()
  expect(onClose).toHaveBeenCalledTimes(1)
  await act(async () => root.unmount())
  host.remove()
})

it('closes the dialogs opened from it along with it', async () => {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const show = (isLeaving: boolean) => act(async () => root.render(
    <HelmDrawerFrame isOpen={!isLeaving} isLeaving={isLeaving} onClose={() => {}} rightInset={0}>
      <DialogPortal open onClose={() => {}} ariaLabel="Uninstall"><button>Uninstall</button></DialogPortal>
    </HelmDrawerFrame>,
  ))
  await show(false)
  const dialog = document.querySelector('[role="dialog"]')!
  expect(dialog.closest('[inert]')).toBeNull()
  await show(true)
  expect(dialog.closest('[inert]')).not.toBeNull()
  await act(async () => root.unmount())
  host.remove()
})

it('starts its content over when it opens again before it has left', async () => {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const show = (release: string, isLeaving: boolean) => act(async () => root.render(
    <HelmDrawerFrame isOpen={!isLeaving} isLeaving={isLeaving} onClose={() => {}} rightInset={0}>
      <input aria-label="Values" defaultValue={release} />
    </HelmDrawerFrame>,
  ))
  const values = () => host.querySelector('input')!
  await show('cart', false)
  values().value = 'edited for cart'
  await show('cart', true)
  expect(values().value).toBe('edited for cart')
  await show('payments', false)
  expect(values().value).toBe('payments')
  await act(async () => root.unmount())
  host.remove()
})

it('resizes from the width on screen, in the page\'s own pixels, and takes the window when zoomed past the column', async () => {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const zoom = (value: number) => {
    Object.defineProperty(document.body, 'currentCSSZoom', { value, configurable: true })
    return act(async () => { window.dispatchEvent(new CustomEvent('radar:desktop-zoom', { detail: value })) })
  }
  vi.stubGlobal('innerWidth', 1600)
  await act(async () => root.render(<HelmDrawerFrame isOpen isLeaving={false} onClose={() => {}} rightInset={560}>release</HelmDrawerFrame>))
  const frame = host.firstElementChild as HTMLElement
  const drag = async (from: number, to: number) => {
    await act(async () => { frame.querySelector('.cursor-ew-resize')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, clientX: from })) })
    await act(async () => { document.dispatchEvent(new MouseEvent('mousemove', { clientX: to })) })
    await act(async () => { document.dispatchEvent(new MouseEvent('mouseup')) })
  }
  // The rail and the panel leave 864 of the 1000 it asks for.
  Object.defineProperty(frame, 'offsetWidth', { value: 864, configurable: true })
  await drag(176, 196)
  expect(frame.style.width).toBe('844px')
  expect(frame.classList).toContain('absolute')
  await zoom(1.25)
  await drag(100, 200)
  expect(frame.style.width).toBe('784px')
  await zoom(2)
  expect(frame.classList).toContain('fixed')
  await act(async () => root.unmount())
  host.remove()
  vi.unstubAllGlobals()
  Reflect.deleteProperty(document.body, 'currentCSSZoom')
})
