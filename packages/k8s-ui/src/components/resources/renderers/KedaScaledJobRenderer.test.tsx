import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { KedaScaledJobRenderer } from './KedaScaledJobRenderer'

const render = (jobTargetRef: object) => renderToStaticMarkup(<KedaScaledJobRenderer data={{ kind: 'ScaledJob', spec: { jobTargetRef } }} />)

it.each([[3600, '3600s'], [0, '0s']])('shows how long finished Jobs are kept: %s', (ttlSecondsAfterFinished, shown) => {
  const html = render({ ttlSecondsAfterFinished })
  expect(html).toContain('TTL After Finish')
  expect(html).toContain(`>${shown}<`)
})

it('shows no cleanup TTL when none is set', () => {
  expect(render({})).not.toContain('TTL After Finish')
})
