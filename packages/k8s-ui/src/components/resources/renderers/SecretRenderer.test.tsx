// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { SecretRevealProvider } from '../../shared/SecretReveal'
import { SecretRenderer } from './SecretRenderer'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const secret = {
  apiVersion: 'v1',
  kind: 'Secret',
  metadata: { name: 'db', namespace: 'shop', resourceVersion: '7' },
  type: 'Opaque',
  data: { password: btoa('old') },
}

let element: HTMLDivElement
let root: Root

beforeEach(() => {
  element = document.createElement('div')
  document.body.append(element)
  root = createRoot(element)
})

afterEach(async () => {
  await act(async () => root.unmount())
  element.remove()
})

async function render(onSaveSecretValue?: (yaml: string) => Promise<void>) {
  await act(async () => root.render(<SecretRenderer data={secret} resourceData={secret} onSaveSecretValue={onSaveSecretValue} />))
}

function button(label: string): HTMLButtonElement {
  const match = [...document.querySelectorAll('button')].find(b => b.textContent?.trim() === label || b.title === label)
  if (!match) throw new Error(`no button "${label}"`)
  return match
}

describe('SecretRenderer value copy', () => {
  const writeText = vi.fn<(value: string) => Promise<void>>()
  let previous: PropertyDescriptor | undefined

  beforeEach(() => {
    writeText.mockReset().mockResolvedValue(undefined)
    previous = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
  })

  afterEach(() => {
    if (previous) Object.defineProperty(navigator, 'clipboard', previous)
    else Reflect.deleteProperty(navigator, 'clipboard')
  })

  it('initiates a clipboard write during the click and resolves it after authorization', async () => {
    let finish!: () => void
    const reveal = vi.fn(() => new Promise<Record<string, string>>(resolve => {
      finish = () => resolve({ password: btoa('current') })
    }))
    const row = { ...secret, metadata: { ...secret.metadata, uid: 'id' }, data: { password: null } }
    class Item {
      constructor(readonly data: Record<string, Promise<Blob>>) {}
    }
    const write = vi.fn(async ([item]: Item[]) => { await item.data['text/plain'] })
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { write } })
    vi.stubGlobal('ClipboardItem', Item)
    try {
      await act(async () => root.render(
        <SecretRevealProvider value={reveal}><SecretRenderer data={row} /></SecretRevealProvider>
      ))
      act(() => button('Copy value').click())
      expect(write).toHaveBeenCalledOnce()
      await act(async () => finish())
      expect((await write.mock.calls[0][0][0].data['text/plain']).size).toBe('current'.length)
      expect(element.querySelector('pre')).toBeNull()
    } finally {
      vi.unstubAllGlobals()
      vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    }
  })

  it('retrieves one key per action, drops hidden values and ignores a late copy after rotation', async () => {
    const reveal = vi.fn().mockResolvedValue({ password: btoa('current') })
    const row = { ...secret, metadata: { ...secret.metadata, uid: 'id' }, data: { password: null, other: null } }
    const show = (data: typeof row) => act(async () => root.render(
      <SecretRevealProvider value={reveal}><SecretRenderer data={data} /></SecretRevealProvider>
    ))
    await show(row)
    expect(reveal).not.toHaveBeenCalled()
    await act(async () => button('Copy value').click())
    expect(reveal).toHaveBeenCalledWith(row.metadata, { key: 'password' }, expect.any(AbortSignal))
    expect(writeText).toHaveBeenCalledWith('current')
    expect(element.querySelector('pre')).toBeNull()
    await act(async () => button('Reveal').click())
    expect(element.querySelector('pre')?.textContent).toBe('current')
    await act(async () => element.querySelector<HTMLButtonElement>('[aria-label="Copied value for password"]')!.click())
    expect(reveal).toHaveBeenCalledTimes(2)
    await act(async () => button('Hide').click())
    expect(element.querySelector('pre')).toBeNull()
    expect(row.data.password).toBeNull()
    let finish!: () => void
    reveal.mockImplementation(() => new Promise(resolve => { finish = () => resolve({ password: btoa('late') }) }))
    await act(async () => element.querySelector<HTMLButtonElement>('[aria-label="Copy value for other"]')!.click())
    await show({ ...row, metadata: { ...row.metadata, resourceVersion: '8' } })
    await act(async () => finish())
    expect(writeText).toHaveBeenCalledTimes(2)
  })

  it('keeps values hidden on a rate limit and retains other keys when editing', async () => {
    const reveal = vi.fn().mockRejectedValueOnce({ status: 429, message: 'failed' })
      .mockResolvedValueOnce({ password: btoa('old') })
      .mockResolvedValueOnce({ password: btoa('old'), other: btoa('untouched') })
    const row = { ...secret, metadata: { ...secret.metadata, uid: 'id' }, data: { password: null, other: null } }
    const save = vi.fn().mockResolvedValue(undefined)
    await act(async () => root.render(<SecretRevealProvider value={reveal}>
      <SecretRenderer data={row} resourceData={row} onSaveSecretValue={save} />
    </SecretRevealProvider>))
    await act(async () => button('Reveal').click())
    expect(element.textContent).toContain('Too many requests')
    expect(element.querySelector('pre')).toBeNull()
    await act(async () => button('Reveal').click())
    await act(async () => button('Load all to edit').click())
    expect(reveal).toHaveBeenLastCalledWith(row.metadata, { all: true }, expect.any(AbortSignal))
    const textarea = element.querySelector('textarea')!
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(textarea, 'changed')
      textarea.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => button('Save').click())
    await act(async () => button('Update').click())
    expect(save.mock.calls[0][0]).toContain(btoa('untouched'))
    expect(save.mock.calls[0][0]).toContain(btoa('changed'))
  })

  it('keeps a pending copy confirmation with the revision that was copied', async () => {
    let finish!: () => void
    writeText.mockImplementation(() => new Promise<void>(resolve => { finish = resolve }))
    await render()
    await act(async () => button('Copy value').click())
    const rotated = { ...secret, metadata: { ...secret.metadata, resourceVersion: '8' }, data: { password: btoa('new') } }
    await act(async () => root.render(<SecretRenderer data={rotated} />))
    await act(async () => finish())
    expect(writeText).toHaveBeenCalledWith('old')
    expect(button('Copy value').getAttribute('aria-label')).toBe('Copy value for password')
    expect(element.querySelector('[title="Copied"], pre')).toBeNull()
  })

  it.each(['café 🔑', '[binary data]', ''])('copies decoded text %j without revealing it', async value => {
    const encoded = btoa(String.fromCharCode(...new TextEncoder().encode(value)))
    await act(async () => root.render(
      <SecretRenderer data={{ ...secret, data: { password: encoded, binary: '/w==' } }} onSaveSecretValue={vi.fn()} />
    ))
    expect(element.querySelector('[aria-label="Copy value for binary"], [title="Edit value"]')).toBeNull()
    expect(element.querySelector('pre, textarea')).toBeNull()
    await act(async () => button('Copy value').click())
    expect(writeText).toHaveBeenCalledWith(value)
    expect(button('Copied').getAttribute('aria-label')).toBe('Copied value for password')
    expect(element.querySelector('pre, textarea')).toBeNull()
    expect(button('Reveal')).toBeTruthy()
    const binaryRow = [...element.querySelectorAll('.card-inner')].find(row => row.textContent?.includes('binary'))!
    await act(async () => binaryRow.querySelector('button')!.click())
    expect(binaryRow.querySelector('pre')?.textContent).toBe('[binary data]')
    expect(binaryRow.querySelector('[title="Edit value"], [title="Copy value"]')).toBeNull()
  })
})

async function editAndSave(value: string) {
  await act(async () => button('Reveal').click())
  await act(async () => button('Edit value').click())
  expect(element.querySelector('[title="Copy value"]')).toBeNull()
  const textarea = element.querySelector('textarea')!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(textarea, value)
    textarea.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await act(async () => button('Save').click())
  await act(async () => button('Update').click())
}

const httpError = (status: number, message: string) => Object.assign(new Error(message), { status })

describe('SecretRenderer value edit', () => {
  it('keeps the edit open and says why when the Secret changed since it loaded', async () => {
    await render(vi.fn().mockRejectedValue(httpError(409, 'resource changed after review')))
    await editAndSave('new')
    expect(element.textContent).toContain('Not saved')
    expect(element.textContent).toContain('This Secret changed after it loaded. Once the view reloads it, save again')
    expect(element.querySelector('textarea')?.value).toBe('new')
  })

  it('says the Secret is gone when the save finds it deleted', async () => {
    await render(vi.fn().mockRejectedValue(httpError(404, 'secrets "db" not found')))
    await editAndSave('new')
    expect(element.textContent).toContain('Not saved')
    expect(element.textContent).toContain('This Secret no longer exists in the cluster.')
  })

  it('shows the server message for any other failure', async () => {
    await render(vi.fn().mockRejectedValue(httpError(403, 'secrets "db" is forbidden')))
    await editAndSave('new')
    expect(element.textContent).toContain('Not saved')
    expect(element.textContent).toContain('secrets "db" is forbidden')
  })

  it('closes the editor once the save handler is taken away', async () => {
    await render(vi.fn().mockResolvedValue(undefined))
    await act(async () => button('Reveal').click())
    await act(async () => button('Edit value').click())
    expect(element.querySelector('textarea')).not.toBeNull()
    await render(undefined)
    expect(element.querySelector('textarea')).toBeNull()
    expect(element.textContent).not.toContain('Save')
  })
})

describe('Secret certificate bundles', () => {
  const leaf = {
    subject: 'demo.example', organizations: ['Demo'], issuer: 'Demo CA', serialNumber: '01', keyType: 'Ed25519',
    notBefore: '2025-01-01T00:00:00Z', notAfter: '2026-01-01T00:00:00Z', daysLeft: -2, expired: true,
  }

  it('identifies repeated certificates by key and bundle position while data stays masked', async () => {
    const info = { certificates: [], additionalKeys: { 'z.pem': [leaf], 'a.pem': [leaf, leaf] } }
    await act(async () => root.render(<SecretRenderer data={secret} certificateInfo={info} />))
    const text = element.textContent!
    expect(text).toContain('Certificate · a.pem (1/2)')
    expect(text).toContain('Certificate · a.pem (2/2)')
    expect(text.indexOf('Certificate · a.pem')).toBeLessThan(text.indexOf('Certificate · z.pem'))
    expect(text).toContain('OrganizationDemo')
    expect(text).toContain(' · Expired')
    expect(text).not.toContain('Certificate has expired')
    expect(button('Reveal')).toBeTruthy()
    expect(text).not.toContain('old')
  })

  it('keeps the TLS leaf warning and removes replaced bundle details after a refresh', async () => {
    const data = { ...secret, type: 'kubernetes.io/tls' }
    await act(async () => root.render(<SecretRenderer data={data} certificateInfo={{ certificates: [leaf] }} />))
    expect(element.textContent).toContain('Certificate has expired')
    expect(element.textContent).toContain('Certificate · tls.crt')
    await act(async () => root.render(<SecretRenderer data={data} />))
    expect(element.textContent).not.toContain('Certificate · tls.crt')
    expect(element.textContent).not.toContain('Certificate has expired')
  })

  it('keeps a large bundle behind one disclosure and leaves the data controls accessible', async () => {
    const cert = { subject: 'ca', issuer: 'ca', serialNumber: '1', keyType: 'Ed25519',
      notBefore: '2025-01-01T00:00:00Z', notAfter: '2035-01-01T00:00:00Z', daysLeft: 1000 }
    const info = { certificates: [], additionalKeys: { 'roots.pem': Array(100).fill(cert) } }
    await act(async () => root.render(<SecretRenderer data={secret} certificateInfo={info} />))
    expect(button('Certificates (100)').getAttribute('aria-expanded')).toBe('false')
    expect(element.textContent).not.toContain('roots.pem')
    expect(button('Reveal')).toBeTruthy()
    await act(async () => button('Certificates (100)').click())
    expect(element.textContent).toContain('Certificate · roots.pem (100/100)')
  })


  it('updates the expiry of an open bundle when its certificate expires', async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date('2025-12-31T23:59:45Z'))
      const info = { certificates: [], additionalKeys: { 'client.pem': [leaf] } }
      await act(async () => root.render(<SecretRenderer data={secret} certificateInfo={info} />))
      expect(element.textContent).toContain('client.pem · Expires in 15s')
      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect(element.textContent).toContain('client.pem · Expired')
      expect(element.textContent).not.toContain('Certificate has expired')
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('SecretRenderer withheld values', () => {
  it('lists the keys with the reason and offers no value actions', async () => {
    const withheld = { ...secret, data: { password: null } }
    const reason = 'Not enabled for Radar on this cluster: needs secrets in shop.'
    await act(async () => root.render(
      <SecretRenderer data={withheld} resourceData={withheld} onSaveSecretValue={vi.fn()} valuesWithheld={{ error_code: 'radar_ceiling', error: reason }} />
    ))
    expect(element.textContent).toContain(reason)
    expect(element.textContent).toContain('password')
    expect([...element.querySelectorAll('button')].map(b => b.textContent?.trim() || b.title)).not.toEqual(expect.arrayContaining(['Reveal']))
    expect(element.querySelector('[title="Copy value"], [title="Edit value"], pre')).toBeNull()
  })
})
