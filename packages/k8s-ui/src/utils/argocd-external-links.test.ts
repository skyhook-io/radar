import { describe, expect, it } from 'vitest'
import { argoCDExternalLinks } from './argocd-external-links'

const P = 'link.argocd.argoproj.io/'
const shown = (annotations: Record<string, string>) =>
  argoCDExternalLinks(annotations).map(l => [l.title ?? l.url.href, l.url.href])

describe('argoCDExternalLinks', () => {
  it('reads url and title|url under any key with the prefix', () => {
    expect(shown({
      [`${P}external-link`]: 'Grafana|https://grafana.example.com/d/1',
      [`${P}docs`]: 'https://docs.example.com/app',
      'argocd.argoproj.io/sync-wave': '1',
      'example.com/link': 'https://other.example.com/',
    })).toEqual([
      ['Grafana', 'https://grafana.example.com/d/1'],
      ['https://docs.example.com/app', 'https://docs.example.com/app'],
    ])
  })

  it('puts titled links first by title, then untitled ones by address', () => {
    expect(shown({
      [`${P}a`]: 'https://z.example.com/',
      [`${P}b`]: 'https://a.example.com/',
      [`${P}c`]: 'Runbook|https://r.example.com/',
      [`${P}d`]: 'Logs|https://l2.example.com/',
      [`${P}e`]: 'Logs|https://l1.example.com/',
    }).map(([, href]) => href)).toEqual([
      'https://l1.example.com/', 'https://l2.example.com/', 'https://r.example.com/',
      'https://a.example.com/', 'https://z.example.com/',
    ])
  })

  it.each([
    'javascript:alert(1)',
    'click me|javascript:alert(1)',
    ' JaVa\nScript:alert(1)',
    'data:text/html,<script>alert(1)</script>',
    'vbscript:msgbox(1)',
    'ftp://example.com/x',
    'example.com/foo',
    '/applications',
    'Title|',
    '',
  ])('drops %j', value => {
    expect(argoCDExternalLinks({ [`${P}x`]: value })).toEqual([])
  })

  it('treats an empty title as untitled', () => {
    expect(shown({ [`${P}x`]: '|https://example.com/a' })).toEqual([['https://example.com/a', 'https://example.com/a']])
  })

  it('keeps an address that contains a pipe', () => {
    expect(shown({
      [`${P}x`]: 'Logs|https://logs.example.com/?q=a|b',
      [`${P}y`]: 'https://logs.example.com/?q=c|d',
    })).toEqual([
      ['Logs', 'https://logs.example.com/?q=a|b'],
      ['https://logs.example.com/?q=c|d', 'https://logs.example.com/?q=c|d'],
    ])
  })

  it('reads two addresses joined by one pipe as a title and an address', () => {
    expect(shown({ [`${P}x`]: 'https://a.example.com/|https://b.example.com/' }))
      .toEqual([['https://a.example.com/', 'https://b.example.com/']])
  })

  it('opens the whole value when it is an address with several pipes', () => {
    const value = 'https://logs.example.com/?q=a|https://docs.example.com/|b'
    expect(shown({ [`${P}x`]: value })).toEqual([[value, value]])
  })

  it('sorts untitled links by the address as written', () => {
    expect(shown({
      [`${P}a`]: 'https://a.example.com:443/',
      [`${P}b`]: 'https://a.example.com/z',
    }).map(([, href]) => href)).toEqual(['https://a.example.com/z', 'https://a.example.com/'])
  })
})
