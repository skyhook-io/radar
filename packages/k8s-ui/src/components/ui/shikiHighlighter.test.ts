import { describe, it, expect } from 'vitest'
import { highlightCode, type HighlightCodeLang, type HighlightCodeTheme } from './shikiHighlighter'

describe('highlightCode', () => {
  const samples: Record<HighlightCodeLang, string> = {
    yaml: 'apiVersion: v1\nkind: Pod\nmetadata:\n  name: web',
    json: '{"apiVersion": "v1", "replicas": 3}',
    bash: 'kubectl get pods -n kube-system | grep coredns',
    text: 'plain log line without syntax tokens',
  }

  for (const theme of ['github-dark', 'github-light'] as HighlightCodeTheme[]) {
    for (const [lang, sample] of Object.entries(samples) as [HighlightCodeLang, string][]) {
      it(`highlights ${lang} with ${theme}`, async () => {
        const html = await highlightCode(sample, { lang, theme })
        expect(html).toContain('<pre')
        expect(html).toContain('shiki')
        expect(html).toContain(theme)
        if (lang !== 'text') {
          expect(html).toContain('style="color:')
        }
        expect(html).toContain(lang === 'yaml' ? 'apiVersion' : lang === 'json' ? 'replicas' : lang === 'bash' ? 'kubectl' : 'plain log line')
      })
    }
  }
})
