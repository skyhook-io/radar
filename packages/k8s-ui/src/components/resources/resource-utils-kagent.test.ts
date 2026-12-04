import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  getKagentAgentColumnValue,
  getKagentAgentRevisions,
  getKagentDiscoveredTools,
  getKagentHarnessDeclarations,
  getKagentStatus,
  getKagentTemplateDeclarations,
  kagentReference,
  readKagent,
  redactKagentArgs,
  redactKagentPrinterCell,
  redactKagentLiterals,
  redactKagentURLsInText,
  stripKagentURLCredentials,
} from './resource-utils-kagent'

// Shared with pkg/kagent's status_test.go, which also checks the Issues each
// reading raises.
const vectors = JSON.parse(readFileSync(new URL('../../../../../pkg/kagent/testdata/status.json', import.meta.url), 'utf8'))

describe('kagent readings match pkg/kagent', () => {
  it('has vectors', () => expect(vectors.length).toBeGreaterThan(20))
  for (const v of vectors) {
    it(v.name, () => {
      const r = readKagent(v.object, Date.parse(v.now))
      if (!v.want.reads) {
        expect(r).toBeNull()
        return
      }
      expect(r).not.toBeNull()
      expect({ state: r!.state, tone: r!.tone, text: r!.text, summary: r!.summary, egress: r!.egress?.summary ?? '' })
        .toEqual({ state: v.want.state, tone: v.want.tone, text: v.want.text, summary: v.want.summary, egress: v.want.egress ?? '' })
    })
  }
})

describe('getKagentStatus', () => {
  const find = (name: string) => vectors.find((v: any) => v.name === name)
  it('carries the egress summary on a Ready agent whose grants are not applied', () => {
    const v = find('agent ready with an egress policy not found')
    const s = getKagentStatus(v.object, Date.parse(v.now))
    expect(s).toMatchObject({ text: 'Egress not applied', level: 'alert' })
    expect(s?.message).toContain('agents/github')
  })
  it('has no message when healthy', () => {
    const v = find('agent ready')
    expect(getKagentStatus(v.object, Date.parse(v.now))?.message).toBeUndefined()
  })
  it('returns null for spec-only kinds and other groups', () => {
    expect(getKagentStatus(find('harness is spec-only').object)).toBeNull()
    expect(getKagentStatus(find('elastic agent is not kagent\'s').object)).toBeNull()
  })
})

describe('declared references', () => {
  it('defaults kind and namespace, and keeps a foreign group', () => {
    expect(kagentReference({ name: 'gpt' }, 'ModelConfig', 'agents')).toEqual({ kind: 'ModelConfig', group: 'api.kagent.dev', namespace: 'agents', name: 'gpt' })
    expect(kagentReference({ name: 'gh', apiGroup: 'example.com', kind: 'Server', namespace: 'mcp' }, 'RemoteMCPServer', 'agents')).toEqual({ kind: 'Server', group: 'example.com', namespace: 'mcp', name: 'gh' })
    expect(kagentReference({}, 'ModelConfig', 'agents')).toBeUndefined()
  })
  it('reads a template spec', () => {
    const d = getKagentTemplateDeclarations({
      modelConfig: { name: 'gpt', namespace: 'shared' },
      tools: [
        { mcp: { server: { kind: 'RemoteMCPServer', name: 'github' }, tools: ['list_issues'], requireApproval: true } },
        { subAgent: { name: 'reviewer', description: 'Reviews', templateRef: { name: 'reviewer' } } },
      ],
      skills: [{ name: 'triage', source: { oci: 'x' } }],
    }, 'agents')
    expect(d.model).toMatchObject({ namespace: 'shared', name: 'gpt' })
    expect(d.tools[0]).toMatchObject({ kind: 'mcp', server: { name: 'github', namespace: 'agents' }, tools: ['list_issues'], requireApproval: true })
    expect(d.tools[1]).toEqual({ kind: 'subAgent', name: 'reviewer', template: 'reviewer' })
    // A binding that names no server names nothing.
    expect(getKagentTemplateDeclarations({ tools: [{ mcp: { server: {} } }] }, 'agents').tools).toEqual([])
    expect(d.skills).toEqual(['triage'])
  })
  it('reads a Harness', () => {
    const h = getKagentHarnessDeclarations({
      metadata: { namespace: 'agents' },
      spec: { kagent: { memory: { modelConfigRef: { name: 'embed' } }, compaction: { summarizer: { modelConfigRef: { name: 'small' } } } }, substrate: { workerPoolRef: { name: 'pool' } }, env: [{ name: 'MODE', value: 'x' }] },
    })
    expect(h).toMatchObject({ type: 'kagent', workerPool: 'pool', env: ['MODE'] })
    expect(h.memoryModel?.name).toBe('embed')
    expect(h.summarizerModel?.name).toBe('small')
  })
})

describe('redactKagentLiterals', () => {
  it('blanks literal header and environment values, keeping names and Secret references', () => {
    const server = redactKagentLiterals({ apiVersion: 'api.kagent.dev/v1alpha3', kind: 'RemoteMCPServer', spec: { headersFrom: [{ name: 'X-Key', value: 's3cret' }, { name: 'Authorization', valueFrom: { type: 'Secret', name: 'gh', key: 't' } }] } })
    expect(JSON.stringify(server)).not.toContain('s3cret')
    expect(JSON.stringify(server)).toContain('"gh"')
    const model = redactKagentLiterals({ apiVersion: 'api.kagent.dev/v1alpha3', kind: 'ModelConfig', spec: { defaultHeaders: { 'X-Key': 's3cret' }, azureOpenAI: { azureAdToken: 's3cret' } } })
    expect(JSON.stringify(model)).not.toContain('s3cret')
    const harness = redactKagentLiterals({ apiVersion: 'api.kagent.dev/v1alpha3', kind: 'Harness', spec: { env: [{ name: 'MODE', value: 's3cret' }] } })
    expect(JSON.stringify(harness)).not.toContain('s3cret')
  })
  it('leaves other groups alone', () => {
    const foreign = { apiVersion: 'example.com/v1', kind: 'ModelConfig', spec: { defaultHeaders: { k: 'v' } } }
    expect(redactKagentLiterals(foreign)).toBe(foreign)
  })
})

describe('getKagentAgentColumnValue', () => {
  it('reads the template, harness, model and revision', () => {
    const agent = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'Agent', metadata: { namespace: 'agents' }, spec: { template: { inline: { modelConfig: { name: 'gpt' } } }, harnessRef: { name: 'default' } }, status: { latestSuccessfulRevision: 'a1b2c3d4e5f60000' } }
    expect(getKagentAgentColumnValue(agent, 'kagentTemplate')).toBe('Inline')
    expect(getKagentAgentColumnValue(agent, 'kagentHarness')).toBe('default')
    expect(getKagentAgentColumnValue(agent, 'kagentModel')).toBe('gpt')
    expect(getKagentAgentColumnValue(agent, 'kagentRevision')).toBe('a1b2c3d4e5f6')
    expect(getKagentAgentColumnValue({ ...agent, apiVersion: 'agent.k8s.elastic.co/v1alpha1' }, 'kagentHarness')).toBeUndefined()
  })
})

// Shared with pkg/kagent's redact_test.go.
const redaction = JSON.parse(readFileSync(new URL('../../../../../pkg/kagent/testdata/redaction.json', import.meta.url), 'utf8'))

describe('kagent URL and argument redaction match pkg/kagent', () => {
  for (const c of redaction) {
    it(`${c.fn} ${JSON.stringify(c.in)}`, () => {
      const got = c.fn === 'url' ? stripKagentURLCredentials(c.in) : c.fn === 'text' ? redactKagentURLsInText(c.in) : c.fn === 'cell' ? redactKagentPrinterCell(c.path, c.in) : redactKagentArgs(c.in)
      expect(got).toEqual(c.want)
    })
  }
})

// Cluster text can be crafted; these inputs made the earlier patterns backtrack.
describe('kagent redaction stays linear on crafted text', () => {
  const n = 100_000
  it('scheme-less user info', () => {
    expect(redactKagentURLsInText(`${'!:'.repeat(n)}@x`)).toContain('[REDACTED]@')
    expect(redactKagentURLsInText('(!:'.repeat(n))).toHaveLength(3 * n)
  })
  it('URLs with long trailing punctuation and queries', () => {
    const text = `see https://h/p?${';'.repeat(n)}token=1${'!'.repeat(n)} now`
    expect(redactKagentURLsInText(text)).toContain('https://h/p?[REDACTED]')
  })
  it('does not restart URL matching at every boundary in a long non-URL token', () => {
    const prefix = 'a.'.repeat(n)
    expect(redactKagentURLsInText(`${prefix} https://h/p?code=example-only`)).toBe(`${prefix} https://h/p?[REDACTED]`)
  })
  it('credential flags', () => {
    const notAFlag = `-${'key'.repeat(n)}x!`
    expect(redactKagentArgs([`-${'key'.repeat(n)}`, 'v', notAFlag])).toEqual([`-${'key'.repeat(n)}`, '[redacted: may hold a credential]', notAFlag])
  })
})

describe('redactKagentLiterals beyond literal values', () => {
  it('redacts strings projected from individually read dependencies and compares tool names consistently', () => {
    const url = 'https://user:PRIVATE_PASSWORD@tools.example.com/path?token=PRIVATE_TOKEN'
    const discovered = getKagentDiscoveredTools({ status: { discoveredTools: [{ name: url }] } })
    const declared = getKagentTemplateDeclarations({ tools: [{ mcp: { server: { name: 'server' }, tools: [url] } }] }, 'agents')
    const harness = getKagentHarnessDeclarations({ spec: { workload: { image: url } } })
    const revisions = getKagentAgentRevisions({ status: { workloadImage: url } })
    expect(JSON.stringify({ discovered, declared, harness, revisions })).not.toContain('PRIVATE_PASSWORD')
    expect(JSON.stringify({ discovered, declared, harness, revisions })).not.toContain('PRIVATE_TOKEN')
    expect(declared.tools[0]).toMatchObject({ tools: discovered })
  })
  it('strips URL fields and artifact sources, credential args and secretHash, without touching the original', () => {
    const model = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'ModelConfig', spec: { openAI: { baseUrl: 'https://u:s3cret@llm.example.com/v1' } }, status: { secretHash: 's3cret' } }
    const out = redactKagentLiterals(model)
    expect(JSON.stringify(out)).not.toContain('s3cret')
    expect(out.spec.openAI.baseUrl).toBe('https://[REDACTED]@llm.example.com/v1')
    expect(model.spec.openAI.baseUrl).toContain('s3cret')
    const harness = redactKagentLiterals({ apiVersion: 'api.kagent.dev/v1alpha3', kind: 'Harness', spec: { workload: { args: ['--token', 's3cret'] }, substrate: { snapshotPolicy: { location: 's3://k:s3cret@b/x' } } } })
    expect(JSON.stringify(harness)).not.toContain('s3cret')
    const template = redactKagentLiterals({ apiVersion: 'api.kagent.dev/v1alpha3', kind: 'AgentTemplate', spec: { skills: [{ name: 's', source: { git: { url: 'https://s3cret@git.example.com/x.git' } } }] } })
    expect(JSON.stringify(template)).not.toContain('s3cret')
  })
})
