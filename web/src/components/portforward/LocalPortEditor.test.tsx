// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { LocalPortEditor } from './LocalPortEditor'

let container: HTMLDivElement
let root: Root
const interaction = vi.fn()
const invalid = vi.fn()
const apply = vi.fn()
const cancel = vi.fn()

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.clearAllMocks()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() =>
    root.render(
      <LocalPortEditor
        listenAddress="127.0.0.1"
        initialPort={8080}
        onInteraction={interaction}
        onInvalid={invalid}
        onApply={apply}
        onCancel={cancel}
      />,
    ),
  )
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.unstubAllGlobals()
})

const input = () => container.querySelector<HTMLInputElement>('input')!
const button = (label: string) =>
  container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!

function type(value: string) {
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(
      HTMLInputElement.prototype,
      'value',
    )!.set!
    setter.call(input(), value)
    input().dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function key(name: string) {
  act(() => {
    input().dispatchEvent(
      new KeyboardEvent('keydown', {
        key: name,
        bubbles: true,
        cancelable: true,
      }),
    )
  })
}

test('applies the typed port when focus leaves the editor', () => {
  type('18080')
  act(() => {
    input().focus()
    input().blur()
  })
  expect(apply).toHaveBeenCalledWith(18080)
  expect(cancel).not.toHaveBeenCalled()
})

test('applies the typed port with Enter', () => {
  type('18080')
  act(() => input().focus())
  key('Enter')
  expect(apply).toHaveBeenCalledWith(18080)
  expect(interaction).toHaveBeenCalled()
})

test('the check button applies the typed port', () => {
  type('18080')
  act(() => button('Apply local port').click())
  expect(apply).toHaveBeenCalledWith(18080)
})

test('the cancel button discards the typed port', () => {
  type('18080')
  act(() => button('Cancel local port edit').click())
  expect(cancel).toHaveBeenCalledOnce()
  expect(apply).not.toHaveBeenCalled()
})

test('Escape discards the typed port', () => {
  type('18080')
  key('Escape')
  expect(cancel).toHaveBeenCalledOnce()
  expect(apply).not.toHaveBeenCalled()
})

test('an invalid port on Enter reports it and keeps the editor open', () => {
  type('70000')
  key('Enter')
  expect(invalid).toHaveBeenCalledOnce()
  expect(cancel).not.toHaveBeenCalled()
  expect(apply).not.toHaveBeenCalled()
  expect(container.contains(input())).toBe(true)
})

test('an invalid port on blur reports it and closes the editor', () => {
  type('0')
  act(() => {
    input().focus()
    input().blur()
  })
  expect(invalid).toHaveBeenCalledOnce()
  expect(cancel).toHaveBeenCalledOnce()
  expect(apply).not.toHaveBeenCalled()
})

test('a port is applied only once if blur follows Enter', () => {
  type('18080')
  act(() => input().focus())
  key('Enter')
  act(() => input().blur())
  expect(apply).toHaveBeenCalledOnce()
  expect(apply).toHaveBeenCalledWith(18080)
})

test('moving focus to the editor buttons does not apply before a button is pressed', () => {
  type('18080')
  act(() => {
    input().focus()
    button('Apply local port').focus()
  })
  expect(apply).not.toHaveBeenCalled()
  expect(cancel).not.toHaveBeenCalled()

  act(() => button('Apply local port').click())
  expect(apply).toHaveBeenCalledWith(18080)
})

test('moving focus to another control keeps the edit open until the user applies it', () => {
  const other = document.createElement('button')
  document.body.appendChild(other)
  try {
    type('18080')
    act(() => {
      input().focus()
      other.focus()
    })
    expect(apply).not.toHaveBeenCalled()
    expect(cancel).not.toHaveBeenCalled()
    expect(input().value).toBe('18080')

    act(() => button('Apply local port').click())
    expect(apply).toHaveBeenCalledWith(18080)
  } finally {
    other.remove()
  }
})
