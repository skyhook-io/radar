import { createHighlighterCore, type HighlighterCore } from 'shiki/core'
import { createJavaScriptRegexEngine } from 'shiki/engine/javascript'
import langYaml from 'shiki/langs/yaml.mjs'
import langJson from 'shiki/langs/json.mjs'
import langBash from 'shiki/langs/bash.mjs'
import themeGithubDark from 'shiki/themes/github-dark.mjs'
import themeGithubLight from 'shiki/themes/github-light.mjs'
import type { HighlightCodeOptions } from './shikiHighlighter'

let highlighterPromise: Promise<HighlighterCore> | null = null

function getHighlighter(): Promise<HighlighterCore> {
  if (!highlighterPromise) {
    highlighterPromise = createHighlighterCore({
      themes: [themeGithubDark, themeGithubLight],
      langs: [langYaml, langJson, langBash],
      engine: createJavaScriptRegexEngine(),
    }).catch((err) => {
      highlighterPromise = null
      throw err
    })
  }
  return highlighterPromise
}

export async function highlightCode(code: string, options: HighlightCodeOptions): Promise<string> {
  const highlighter = await getHighlighter()
  return highlighter.codeToHtml(code, {
    lang: options.lang,
    theme: options.theme,
  })
}
