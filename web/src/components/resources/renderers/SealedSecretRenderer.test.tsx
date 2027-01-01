import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it, vi } from 'vitest'
import { OperationalIssuesShownContext } from '@skyhook-io/k8s-ui'

const state = vi.hoisted(() => ({ query: {} as any, namespace: undefined as string | undefined, issues: undefined as any }))
vi.mock('../../../api/sealedSecrets', () => ({ useSealedSecretsController: (ns: string) => { state.namespace = ns; return state.query } }))
vi.mock('../../../api/client', () => ({ useResourceIssues: () => ({ data: state.issues }) }))

import { SealedSecretRenderer } from './SealedSecretRenderer'
import { RadarFeatureUnsupportedError } from '../../../api/radarFeatures'

const data = { apiVersion: 'bitnami.com/v1alpha1', kind: 'SealedSecret', metadata: { name: 'db', namespace: 'team' }, status: { conditions: [{ type: 'Synced', status: 'False' }] } }
const draw = (issuesShown = false) => renderToStaticMarkup(<OperationalIssuesShownContext.Provider value={issuesShown}><SealedSecretRenderer data={data} /></OperationalIssuesShownContext.Provider>).replace(/<!-- -->/g, '')

it('passes the controller answer to the shared renderer', () => {
  state.query = { support: 'supported', data: { installed: true, controllerState: 'notFound', keysState: 'unknown' } }
  expect(draw()).toContain('Controller and sealing keys')
})

it('renders no section on a Radar without the endpoint', () => {
  state.query = { support: 'unsupported', isError: true }
  const html = draw()
  expect(html).not.toContain('Controller and sealing keys')
  expect(html).not.toContain('could not be loaded')
})

it('says the status could not be loaded when the request fails', () => {
  state.query = { support: 'supported', isError: true }
  expect(draw()).toContain('could not be loaded')
})

it('asks for the controller serving the SealedSecret namespace', () => {
  state.query = { support: 'supported', data: { installed: true, controllerState: 'notFound', keysState: 'unknown' } }
  draw()
  expect(state.namespace).toBe('team')
})

it('renders no section when an older Radar answers before capabilities load', () => {
  state.query = { support: 'unknown', isError: true, error: new RadarFeatureUnsupportedError('sealedSecretsController', {}) }
  const html = draw()
  expect(html).not.toContain('Controller and sealing keys')
  expect(html).not.toContain('could not be loaded')
})

it('drops the re-seal explanation only when a shown sync issue itself gives a repair', () => {
  state.query = { support: 'supported', data: { installed: true, controllerState: 'notFound', keysState: 'unknown' } }
  const withIssues = (issues: any, shown = true) => { state.issues = issues; return draw(shown) }
  expect(withIssues([{ reason: 'Synced=False', action: 'Re-seal API_TOKEN' }])).not.toContain('If it was sealed')
  expect(withIssues([{ reason: 'Synced=False', action: 'Re-seal API_TOKEN' }], false)).toContain('If it was sealed')
  expect(withIssues([{ reason: 'Synced=False' }])).toContain('If it was sealed')
  expect(withIssues([{ reason: 'Terminating', action: 'Check its finalizers' }])).toContain('If it was sealed')
  expect(withIssues(undefined)).toContain('If it was sealed')
})
