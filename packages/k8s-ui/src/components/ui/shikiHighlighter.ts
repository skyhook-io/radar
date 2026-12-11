export type HighlightCodeLang = 'yaml' | 'json' | 'bash' | 'text'
export type HighlightCodeTheme = 'github-dark' | 'github-light'

export interface HighlightCodeOptions {
  lang: HighlightCodeLang
  theme: HighlightCodeTheme
}

// Loads shiki/core, the JS regex engine (no Oniguruma WASM), and only the
// 3 languages + 2 themes Radar uses into a single lazy chunk on first use.
export function highlightCode(code: string, options: HighlightCodeOptions): Promise<string> {
  return import('./shikiRuntime').then(({ highlightCode: run }) => run(code, options))
}
