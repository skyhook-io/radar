import type { CNPGClusterHA } from './ha'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Check, Copy } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'
import { CNPG_GROUP } from '../resources/resource-utils-cnpg'
import { CNPG_DEFAULT_PORT, cnpgEndpointAvailability, cnpgConnectionURI, cnpgConnectInfo, cnpgPsqlCommand, cnpgPortForwardCommand, cnpgPasswordCommand, type CNPGConnectEndpoint } from './connect'
import { type NavigateToRef, RefLink } from '../ui/RefLink'
import { FactGrid, FactRow } from '../facts'
import { SectionHeading } from '../ui/FoldSection'
import { copyText } from '../../utils/clipboard'

function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const copy = () => {
    void copyText(text).then((ok) => {
      if (!ok) return
      setCopied(true)
      clearTimeout(timer.current)
      timer.current = setTimeout(() => setCopied(false), 2000)
    })
  }
  return (
    <Tooltip content={copied ? 'Copied' : `Copy ${label}`} position="top">
      <button
        type="button"
        onClick={copy}
        aria-label={`Copy ${label}`}
        className="rounded p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
      >
        {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      </button>
    </Tooltip>
  )
}

function Snippet({ text, label }: { text: string; label: string }) {
  return (
    <div className="flex items-center gap-1 rounded-md bg-theme-elevated px-2 py-1">
      <code className="min-w-0 flex-1 break-all font-mono text-xs text-theme-text-primary">{text}</code>
      <CopyButton text={text} label={label} />
    </div>
  )
}

const ROLE_LABEL: Record<CNPGConnectEndpoint['role'], string> = {
  rw: 'Read-write',
  ro: 'Read-only',
  r: 'Any instance',
  pooler: 'Pooler',
  additional: 'Additional',
}

/**
 * How applications reach the cluster: Services, application database and
 * owner, and the credentials Secret by name. Never reads the Secret.
 */

/**
 * Selects the Connect heading inside one summary. A data attribute, not an
 * id: a drawer summary can sit over a page summary of the same kind, so a host
 * scrolls to it within its own summary's element.
 */
export function CNPGConnectSection({
  cluster,
  poolers,
  poolersKnown,
  onNavigate,
  onOpenReachability,
  showHeading = true,
  kubeconfigContext,
  kubeconfigSource,
  ha,
  haUnavailableReason,
}: {
  cluster: any
  kubeconfigContext?: string
  kubeconfigSource?: string
  ha?: CNPGClusterHA
  haUnavailableReason?: string
  poolers?: any[]
  /** False when Poolers could not be listed, so a Pooler may exist that is not shown. */
  poolersKnown?: boolean
  onNavigate?: NavigateToRef
  /** Opens a host's Service on its Reachability tab; the link shows only when given. */
  onOpenReachability?: (service: { namespace: string; name: string }) => void
  /** False where the host already titles it (e.g. the Connect dialog). */
  showHeading?: boolean
}) {
  const info = cnpgConnectInfo(cluster, poolers)
  const ns: string = cluster?.metadata?.namespace ?? ''
  const primary = info.endpoints[0]
  const local = { ...primary, host: '127.0.0.1', port: CNPG_DEFAULT_PORT }
  const [from, setFrom] = useState<'computer' | 'cluster'>('computer')
  const passwordStep = (n: number) => (
    <Step n={n} title="Get the password">
      <Snippet text={cnpgPasswordCommand(info.secret.name, ns, kubeconfigContext)} label="password command" />
      <StepNote>
        From Secret{' '}
        <RefLink refTo={{ kind: 'Secret', group: '', namespace: ns, name: info.secret.name }} onNavigate={onNavigate} mono>{info.secret.name}</RefLink>
        , key <span className="font-mono">password</span>. Needs access to that Secret; Radar never reads it.
      </StepNote>
    </Step>
  )
  return (
    <>
      {showHeading && <SectionHeading hint="addresses from the Cluster spec · hosts resolve inside Kubernetes">Connect</SectionHeading>}
      {info.database.value ? (
        <div className="space-y-3">
          <div role="tablist" aria-label="Connect from" className="inline-flex rounded-lg border border-theme-border-light p-0.5 text-xs">
            {([['computer', 'From this computer'], ['cluster', 'From inside the cluster']] as const).map(([id, label]) => (
              <button
                key={id}
                type="button"
                role="tab"
                aria-selected={from === id}
                onClick={() => setFrom(id)}
                className={from === id ? 'rounded-md bg-theme-elevated px-2.5 py-1 font-medium text-theme-text-primary' : 'rounded-md px-2.5 py-1 text-theme-text-secondary hover:text-theme-text-primary'}
              >
                {label}
              </button>
            ))}
          </div>
          {from === 'computer' ? (
            <ol className="space-y-3">
              <Step n={1} title="Forward the database to this computer">
                <Snippet text={cnpgPortForwardCommand(primary, ns, CNPG_DEFAULT_PORT, kubeconfigContext)} label="port-forward command" />
                <StepNote>
                  Keep it running; local port {CNPG_DEFAULT_PORT} must be free.{' '}
                  {kubeconfigContext ? `Context as named in your kubeconfig${kubeconfigSource ? ` (${kubeconfigSource})` : ''}; kubectl must read the same kubeconfig file.` : 'Uses your current kubectl context.'}
                </StepNote>
              </Step>
              {passwordStep(2)}
              <Step n={3} title="Connect, in another terminal">
                <Snippet text={cnpgPsqlCommand(local, info)} label="local psql command" />
                <Snippet text={cnpgConnectionURI(local, info)} label="local connection string" />
                <StepNote>psql asks for the password. In the connection string, replace <span className="font-mono">{'<password>'}</span>.</StepNote>
              </Step>
            </ol>
          ) : (
            <ol className="space-y-3">
              {passwordStep(1)}
              <Step n={2} title="Connect">
                <Snippet text={cnpgConnectionURI(primary, info)} label="connection string" />
                <Snippet text={cnpgPsqlCommand(primary, info)} label="psql command" />
                <StepNote>
                  {info.replicaCluster
                    ? <><span className="font-mono">{primary.name}</span> reaches the designated primary, which only replays and refuses writes until this replica cluster is promoted.</>
                    : <><span className="font-mono">{primary.name}</span> always reaches the primary, for reads and writes.</>}
                  {info.endpoints.some((ep) => ep.role === 'ro') && <> Read-only traffic can use <span className="font-mono">{`${cluster?.metadata?.name}-ro`}</span>.</>}
                  {' '}Applications usually read the password from the Secret rather than a command.
                </StepNote>
              </Step>
            </ol>
          )}
        </div>
      ) : (
        <div className="text-sm text-theme-text-secondary">The Cluster declares no application database (spec.bootstrap.initdb), so Radar can’t write the commands. The addresses below still apply.</div>
      )}
      <div className="mt-5">
        <SectionHeading hint="from the Cluster spec · availability from HA evidence">Addresses and credentials</SectionHeading>
      </div>
      <FactGrid>
        <FactRow label="Services">
          <ul className="grid grid-cols-[5rem_minmax(0,1fr)_auto] items-baseline gap-x-2 gap-y-2">
            {info.endpoints.map((ep) => {
              const availability = cnpgEndpointAvailability(ep, ha, haUnavailableReason)
              return (
              <li key={`${ep.role}/${ep.name}`} className="contents">
                <span className="w-20 shrink-0 text-xs text-theme-text-tertiary">{ROLE_LABEL[ep.role]}</span>
                <div className="min-w-0 text-xs [overflow-wrap:anywhere]">
                  <RefLink refTo={{ kind: ep.role === 'pooler' ? 'Pooler' : 'Service', group: ep.role === 'pooler' ? CNPG_GROUP : '', namespace: ns, name: ep.name }} onNavigate={onNavigate} mono>
                    {`${ep.host}:${ep.port}`}
                  </RefLink>
                  <div className="mt-0.5 text-xs text-theme-text-secondary">{ep.selects}</div>
                  {/* "Not checked" carries its reason in line; a known answer keeps its source on hover. */}
                  {availability.text === 'Not checked' || !availability.source ? (
                    <div className="text-xs text-theme-text-secondary">{availability.text}{availability.source ? ` · ${availability.source}` : ''}</div>
                  ) : (
                    <div className="text-xs text-theme-text-secondary"><Tooltip content={availability.source} position="top"><span tabIndex={0}>{availability.text}</span></Tooltip></div>
                  )}
                  {ep.portFromTemplate && <div className="text-xs text-theme-text-tertiary">port from serviceTemplate</div>}
                </div>
                {onOpenReachability ? (
                  <Tooltip
                    content="Radar's check of this Service's path: endpoints, ready Pods and the NetworkPolicy rules in the way. It does not log in to PostgreSQL."
                    position="top"
                  >
                    <button type="button" onClick={() => onOpenReachability({ namespace: ns, name: ep.name })} className="whitespace-nowrap text-xs text-accent-text hover:underline">
                      Reachability →
                    </button>
                  </Tooltip>
                ) : <span />}
              </li>
              )
            })}
          </ul>
          {info.disabled.length > 0 && (
            <div className="mt-1 text-[11.5px] text-theme-text-tertiary">
              Disabled in spec.managed.services: {info.disabled.map((t) => `${cluster?.metadata?.name}-${t}`).join(', ')}
            </div>
          )}
          {poolersKnown === false && <div className="mt-1 text-[11.5px] text-theme-text-tertiary">No access to Poolers: one may also front this cluster.</div>}
          {info.replicaCluster && (
            <div className="mt-1 text-[11.5px] text-theme-text-tertiary">A replica cluster: every Service reaches instances that only replay until it is promoted.</div>
          )}
        </FactRow>
        <FactRow label="Database">
          <Sourced source={info.database.source}>{info.database.value}</Sourced>
        </FactRow>
        <FactRow label="Owner">
          <Sourced source={info.owner.source}>{info.owner.value}</Sourced>
        </FactRow>
        <FactRow label="Credentials">
          <Tooltip content={`${info.secret.source}; Radar does not read it`} position="top">
            <span className="text-xs">
              <RefLink refTo={{ kind: 'Secret', group: '', namespace: ns, name: info.secret.name }} onNavigate={onNavigate} mono>
                {info.secret.name}
              </RefLink>
            </span>
          </Tooltip>
        </FactRow>
      </FactGrid>
    </>
  )
}

function Step({ n, title, children }: { n: number; title: string; children: ReactNode }) {
  return (
    <li className="flex gap-3">
      <span aria-hidden className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-theme-elevated text-[11px] font-medium text-theme-text-secondary">{n}</span>
      <div className="min-w-0 flex-1 space-y-1">
        <div className="text-sm font-medium text-theme-text-primary">{title}</div>
        {children}
      </div>
    </li>
  )
}

function StepNote({ children }: { children: ReactNode }) {
  return <div className="text-xs text-theme-text-tertiary">{children}</div>
}

/** A value whose source (a spec path) is there on hover, not printed under it. */
function Sourced({ source, children }: { source: string; children?: string }) {
  if (!children) return <span className="text-theme-text-tertiary">Unknown <span className="text-[11.5px]">· {source}</span></span>
  return (
    <Tooltip content={source} position="top">
      <span tabIndex={0} className="font-mono text-xs">{children}</span>
    </Tooltip>
  )
}
