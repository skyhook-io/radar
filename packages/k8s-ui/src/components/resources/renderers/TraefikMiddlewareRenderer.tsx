import { SlidersHorizontal, Layers, ShieldCheck } from 'lucide-react'
import { Section, PropertyList, Property, AlertBanner, ResourceLink } from '../../ui/drawer-components'
import { Badge } from '../../ui/Badge'
import { RefLink } from '../../ui/RefLink'
import { CertaintyGlyph } from '../../facts/certainty'
import { getMiddlewareType } from '../resource-utils-traefik'

interface TraefikMiddlewareRendererProps {
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  /** Host-fetched IngressRoute rules that use this Middleware; undefined keeps the drawer as before. */
  usedBy?: TraefikMiddlewareUsers | null
  /** Host-read Gateway API routes running it through an ExtensionRef filter.
   *  Undefined when the host doesn't read them; null when the read is
   *  unfinished or failed, so the count is a lower bound. */
  gatewayRoutes?: GatewayRouteUser[] | null
}

export interface TraefikMiddlewareUsers {
  /** group is the route's API group; absent means the Middleware's own. */
  routes: { group?: string; namespace: string; name: string }[]
  /** The answer stopped at its cap: the count is a lower bound. */
  truncated: boolean
  /** The caller could list IngressRoutes in some namespaces only. */
  partial: boolean
}

/** A Gateway API route whose ExtensionRef filter runs the Middleware. */
export interface GatewayRouteUser { kind: string; namespace: string; name: string }

function UsedBy({ usedBy, gatewayRoutes, group, onNavigate }: { usedBy: TraefikMiddlewareUsers | null | undefined; gatewayRoutes: GatewayRouteUser[] | null | undefined; group: string; onNavigate?: TraefikMiddlewareRendererProps['onNavigate'] }) {
  const seen = new Set<string>()
  const routes = (usedBy?.routes ?? []).filter((r) => {
    const key = `${r.namespace}/${r.name}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
  const gateway = gatewayRoutes ?? []
  const total = routes.length + gateway.length
  // Either half unread (IngressRoutes loading or failed, Gateway routes not
  // yet read) makes what is shown a lower bound, never "unused".
  const incomplete = !usedBy || gatewayRoutes === null
  const scope = usedBy?.partial ? ' in namespaces you can view' : ''
  let headline: React.ReactNode = null
  if (total === 0) {
    // With partial coverage an empty list proves nothing.
    if (usedBy && !incomplete) headline = usedBy.partial ? `No route found${scope}` : gatewayRoutes ? 'No IngressRoute or Gateway API route references this Middleware directly' : 'No IngressRoute references this Middleware directly'
  } else {
    headline = (
      <span className="inline-flex items-center gap-1">
        Used by {incomplete ? 'at least ' : ''}{total} route{total === 1 ? '' : 's'}{scope}
        {usedBy?.truncated && <CertaintyGlyph certainty="lower_bound" title="At least this many; the list stopped at its cap" />}
      </span>
    )
  }
  return (
    <Section title="Used by" defaultExpanded={true}>
      {usedBy === null && <AlertBanner variant="warning" title="Could not read which IngressRoutes use this Middleware" className={total > 0 ? 'mb-2' : 'mb-0'} />}
      {headline && <div className="mb-1 text-sm text-theme-text-primary">{headline}</div>}
      {total > 0 && (
        <ul className="space-y-0.5 text-sm">
          {routes.map((r) => (
            <li key={`${r.namespace}/${r.name}`}>
              <RefLink refTo={{ kind: 'ingressroutes', group: r.group || group, namespace: r.namespace, name: r.name }} onNavigate={onNavigate}>{r.namespace}/{r.name}</RefLink>
            </li>
          ))}
          {gateway.map((r) => (
            <li key={`${r.kind}/${r.namespace}/${r.name}`}>
              <RefLink refTo={{ kind: `${r.kind.toLowerCase()}s`, group: 'gateway.networking.k8s.io', namespace: r.namespace, name: r.name }} onNavigate={onNavigate}>{r.kind} {r.namespace}/{r.name}</RefLink>
            </li>
          ))}
        </ul>
      )}
      {usedBy !== null && <div className="mt-1 text-xs text-theme-text-tertiary">Routes that reach it through chain Middlewares, a provider-qualified name (name@provider) or an entry point's Middlewares aren't counted. A legacy traefik.containo.us route counts toward a traefik.io Middleware of the same name.</div>}
    </Section>
  )
}

// Keys whose value is inline credential MATERIAL — redacted in the generic
// config view. Mirrors the backend's value-key set (pkg/ai/context/redact.go)
// plus `users` (basicAuth htpasswd). Deliberately excludes reference keys like
// `secret`/`secretName` (the NAME of a Secret, which is safe and useful to show).
const SECRET_VALUE_KEYS = new Set([
  'password', 'passwd', 'passphrase', 'token', 'clientsecret', 'privatekey',
  'apikey', 'apitoken', 'accesstoken', 'sessiontoken', 'secretaccesskey',
  'secretkey', 'authtoken', 'bearertoken', 'users', 'akeylessaccesskey',
])

function isSecretKey(key: string): boolean {
  return SECRET_VALUE_KEYS.has(key.toLowerCase().replace(/[-_]/g, ''))
}

function formatScalar(v: any): string {
  if (Array.isArray(v)) return v.length === 0 ? '[]' : v.join(', ')
  if (typeof v === 'object' && v !== null) return JSON.stringify(v)
  return String(v)
}

// Deep-redact: replace any credential-keyed value with "(hidden)" at EVERY
// depth, so a secret under e.g. plugin.config.clientSecret can't survive a
// later JSON.stringify of a nested object. Non-secret values are kept — the
// drawer is not a secrecy boundary (the YAML tab shows the full spec the user
// already has RBAC to read); hiding only credential KEYS keeps the generic
// config legible for unknown/plugin middleware types.
function redactConfig(v: any): any {
  if (Array.isArray(v)) return v.map(redactConfig)
  if (v && typeof v === 'object') {
    const out: Record<string, any> = {}
    for (const [k, val] of Object.entries(v)) {
      out[k] = isSecretKey(k) ? '(hidden)' : redactConfig(val)
    }
    return out
  }
  return v
}

// Renders a middleware config object as a property list, collapsing nested
// objects/arrays to a compact one-line summary. Credential keys are redacted
// at every depth (redactConfig) before rendering.
function ConfigProperties({ config }: { config: Record<string, any> }) {
  const safe = redactConfig(config) as Record<string, any>
  const entries = Object.entries(safe)
  if (entries.length === 0) {
    return <Property label="Config" value="(empty)" />
  }
  return (
    <>
      {entries.map(([key, value]) => {
        if (Array.isArray(value)) {
          return <Property key={key} label={key} value={value.length === 0 ? '[]' : value.map(formatScalar).join(', ')} />
        }
        if (typeof value === 'object' && value !== null) {
          const inner = Object.entries(value)
            .map(([k, v]) => `${k}: ${formatScalar(v)}`)
            .join('  ·  ')
          return <Property key={key} label={key} value={inner || '{}'} />
        }
        return <Property key={key} label={key} value={formatScalar(value)} />
      })}
    </>
  )
}

export function TraefikMiddlewareRenderer({ data, onNavigate, usedBy, gatewayRoutes }: TraefikMiddlewareRendererProps) {
  const spec = data.spec || {}
  const type = getMiddlewareType(data)
  const ns = data.metadata?.namespace || ''
  const kindLabel = data.kind || 'Middleware'
  // A middleware spec carries exactly one top-level key (its type). For known
  // types that's `type`; for unrecognized ones fall back to whatever key the
  // spec actually has, so the generic config section isn't rendered empty.
  const typeKey = type === 'unknown' ? Object.keys(spec)[0] : type
  const config = (typeKey && spec[typeKey]) || {}

  const isChain = type === 'chain'
  // A MiddlewareTCP chain references MiddlewareTCP members, not Middleware.
  const chainMemberKind = data.kind === 'MiddlewareTCP' ? 'middlewaretcps' : 'middlewares'
  const isAuth = type === 'basicAuth' || type === 'digestAuth'
  const isForwardAuth = type === 'forwardAuth'
  const isErrors = type === 'errors'

  return (
    <>
      {(usedBy !== undefined || (gatewayRoutes?.length ?? 0) > 0) && <UsedBy usedBy={usedBy} gatewayRoutes={gatewayRoutes} group={(data.apiVersion || '').split('/')[0] || 'traefik.io'} onNavigate={onNavigate} />}
      {type === 'unknown' && (
        <AlertBanner
          variant="info"
          title="Unrecognized middleware type"
          message="This middleware uses a type Radar doesn't render specially (e.g. a plugin or a newer/commercial middleware). The raw configuration is shown below."
        />
      )}

      <Section title={kindLabel} icon={SlidersHorizontal} defaultExpanded>
        <PropertyList>
          <Property label="Type" value={type === 'unknown' ? Object.keys(spec)[0] || 'unknown' : type} />
        </PropertyList>
      </Section>

      {isChain ? (
        <Section title="Chain" icon={Layers} defaultExpanded>
          <div className="space-y-1">
            {(config.middlewares || []).map((m: any, i: number) => (
              <div key={i} className="flex items-center gap-2 text-xs">
                <span className="text-theme-text-tertiary w-4 text-right">{i + 1}.</span>
                <ResourceLink
                  name={m.name}
                  kind={chainMemberKind}
                  namespace={m.namespace || ns}
                  onNavigate={onNavigate}
                />
                {m.namespace && m.namespace !== ns && (
                  <Badge tone="note" size="sm">{m.namespace}</Badge>
                )}
              </div>
            ))}
            {(config.middlewares || []).length === 0 && (
              <span className="text-xs text-theme-text-tertiary">No middlewares in chain</span>
            )}
          </div>
        </Section>
      ) : isAuth ? (
        <Section title="Authentication" icon={ShieldCheck} defaultExpanded>
          <PropertyList>
            {config.secret && (
              <Property label="Secret" value={
                <ResourceLink name={config.secret} kind="secrets" namespace={ns} onNavigate={onNavigate} />
              } />
            )}
            {Array.isArray(config.users) && (
              <Property label="Inline users" value={<span className="text-theme-text-tertiary italic">{config.users.length} — hidden</span>} />
            )}
            {config.usersFile && <Property label="Users file" value={config.usersFile} />}
            {config.realm && <Property label="Realm" value={config.realm} />}
            {config.removeHeader !== undefined && <Property label="Remove header" value={String(config.removeHeader)} />}
          </PropertyList>
        </Section>
      ) : isForwardAuth ? (
        <Section title="Forward Auth" icon={ShieldCheck} defaultExpanded>
          <PropertyList>
            {config.address && <Property label="Address" value={config.address} />}
            {config.trustForwardHeader !== undefined && <Property label="Trust forward header" value={String(config.trustForwardHeader)} />}
            {Array.isArray(config.authResponseHeaders) && config.authResponseHeaders.length > 0 && (
              <Property label="Auth response headers" value={config.authResponseHeaders.join(', ')} />
            )}
            {config.authResponseHeadersRegex && <Property label="Headers regex" value={config.authResponseHeadersRegex} />}
            {config.tls?.caSecret && (
              <Property label="CA secret" value={
                <ResourceLink name={config.tls.caSecret} kind="secrets" namespace={ns} onNavigate={onNavigate} />
              } />
            )}
          </PropertyList>
        </Section>
      ) : isErrors ? (
        <Section title="Errors" defaultExpanded>
          <PropertyList>
            {config.status && <Property label="Status" value={Array.isArray(config.status) ? config.status.join(', ') : String(config.status)} />}
            {config.service?.name && (
              <Property label="Service" value={
                <ResourceLink name={config.service.name} kind="services" namespace={config.service.namespace || ns} onNavigate={onNavigate} />
              } />
            )}
            {config.query && <Property label="Query" value={config.query} />}
          </PropertyList>
        </Section>
      ) : (
        <Section title="Configuration" defaultExpanded>
          <PropertyList>
            <ConfigProperties config={config} />
          </PropertyList>
        </Section>
      )}
    </>
  )
}
