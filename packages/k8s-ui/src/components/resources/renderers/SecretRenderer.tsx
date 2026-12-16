import { useState, useCallback, useRef, useEffect, type ReactNode } from 'react'
import { AlertTriangle, Copy, Check, Shield, Pencil, Save, XCircle, RefreshCw, Eye, EyeOff } from 'lucide-react'
import { clsx } from 'clsx'
import { stringify as yamlStringify } from 'yaml'
import { Section, PropertyList, Property, AlertBanner } from '../../ui/drawer-components'
import { ConfirmDialog } from '../../ui/ConfirmDialog'
import { showApiError } from '../../ui/Toast'
import { ReflectorSummary, ReflectorSection, isReflectorMirror, reflectorEditNotice } from './ReflectorSection'
import type { SecretCertificateInfo, CertificateInfo, Relationships, ResourceRef, SecretValuesWithheld } from '../../../types'
import { formatDuration } from '../resource-utils'
import { cleanResourceForYaml } from '../../../utils/yaml'
import { hasMaskedSecretData, secretRevisionKey, useSecretReveal } from '../../shared/SecretReveal'
import { copyText } from '../../../utils/clipboard'
import { isFetchError } from '../../../types/fetch-error'

interface SecretRendererProps {
  data: any
  relationships?: Relationships
  onNavigate?: (ref: ResourceRef) => void
  certificateInfo?: SecretCertificateInfo
  /** Why the server sent the keys without their values. */
  valuesWithheld?: SecretValuesWithheld
  resourceData?: any
  onSaveSecretValue?: (yaml: string) => Promise<void>
  isSaving?: boolean
}

const DAY = 24 * 60 * 60 * 1000

function formatDate(dateStr: string): string {
  if (!dateStr) return '-'
  const d = new Date(dateStr)
  return d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

export function SecretRenderer(props: SecretRendererProps) {
  return <SecretDetails key={props.valuesWithheld ? "withheld" : secretRevisionKey(props.data)} {...props} />
}

function SecretDetails({ data, relationships, onNavigate, certificateInfo, valuesWithheld, resourceData, onSaveSecretValue, isSaving }: SecretRendererProps) {
  const [revealed, setRevealed] = useState(new Map<string, string | null>())
  const { load, busy, error } = useSecretReveal()
  const masked = hasMaskedSecretData(data)
  const [editData, setEditData] = useState<Record<string, string> | null>(null)
  const [copied, setCopied] = useState<string | null>(null)
  const copyTimer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(copyTimer.current), [])
  const [editingKey, setEditingKey] = useState<string | null>(null)
  const [editValue, setEditValue] = useState('')
  const [showSaveConfirm, setShowSaveConfirm] = useState(false)
  const [saveError, setSaveError] = useState<{ reason?: string } | null>(null)
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const dataKeys = Object.keys(data.data || {})
  const isImmutable = data.immutable === true

  async function readKey(key: string, copyId?: string) {
    if (!copyId && revealed.has(key)) {
      setRevealed(prev => {
        const next = new Map(prev)
        next.delete(key)
        return next
      })
      return
    }
    const visible = revealed.get(key)
    if (copyId && typeof visible === 'string') {
      await copyValue(copyId, visible)
      return
    }
    if (masked && copyId && navigator.clipboard?.write && typeof ClipboardItem !== 'undefined') {
      // Start writing during the click. Safari drops user activation across the fetch.
      const content = load(data.metadata, { key }).then(values => {
        if (!values) throw new Error('Reveal cancelled')
        const text = decodeBase64(values[key])
        if (text === null) {
          showApiError('Cannot copy binary data', 'This key does not contain text.')
          throw new Error('Binary data')
        }
        return new Blob([text], { type: 'text/plain' })
      })
      try {
        await navigator.clipboard.write([new ClipboardItem({ 'text/plain': content })])
        markCopied(copyId)
      } catch {
        // A denied clipboard write may reject before the reveal has finished.
        if (await content.catch(() => null)) copyFailed()
      }
      return
    }
    const values = masked ? await load(data.metadata, { key }) : data.data
    if (!values) return
    const value = decodeBase64(values[key])
    if (copyId) {
      if (value === null) showApiError('Cannot copy binary data', 'This key does not contain text.')
      else await copyValue(copyId, value)
      return
    }
    setRevealed(prev => new Map(prev).set(key, value))
  }

  function decodeBase64(value: string): string | null {
    try {
      return decodeURIComponent(escape(atob(value)))
    } catch {
      return null
    }
  }

  async function copyValue(copyId: string, decodedValue: string): Promise<void> {
    if (await copyText(decodedValue)) markCopied(copyId)
    else copyFailed()
  }

  function copyFailed() {
    showApiError("Couldn't copy the value", "Reveal the value and click Copy again, or copy it manually.")
  }

  function markCopied(copyId: string) {
    setCopied(copyId)
    clearTimeout(copyTimer.current)
    copyTimer.current = setTimeout(() => setCopied(null), 2000)
  }

  async function startEdit(key: string, decoded: string) {
    // This editor submits the entire manifest. Never save null placeholders.
    if (masked) {
      const values = await load(data.metadata, { all: true })
      if (!values) return
      setEditData(values)
    }
    setEditingKey(key)
    setEditValue(decoded)
    setSaveError(null)
  }

  function cancelEdit() {
    setEditingKey(null)
    setEditData(null)
    setEditValue('')
    setShowSaveConfirm(false)
    setSaveError(null)
  }

  const handleSave = useCallback(async (key: string, newValue: string) => {
    if (!onSaveSecretValue || !resourceData || (masked && !editData)) return
    const cleaned = cleanResourceForYaml(resourceData)
    if (editData) cleaned.data = { ...editData }
    // btoa is byte-only; round-trip through encodeURIComponent/unescape so non-ASCII secret values survive base64 encoding.
    cleaned.data[key] = btoa(unescape(encodeURIComponent(newValue)))
    const yaml = yamlStringify(cleaned, { lineWidth: 0, indent: 2 })
    setSaveError(null)
    try {
      await onSaveSecretValue(yaml)
      setEditingKey(null)
      setEditData(null)
      setEditValue('')
      setShowSaveConfirm(false)
    } catch (error) {
      // The edit stays open with the value as typed, so it can be saved again.
      setShowSaveConfirm(false)
      setSaveError(secretSaveErrorMessage(error))
    }
  }, [onSaveSecretValue, resourceData, masked, editData])

  // Auto-resize textarea
  useEffect(() => {
    if (textareaRef.current) {
      textareaRef.current.style.height = 'auto'
      textareaRef.current.style.height = textareaRef.current.scrollHeight + 'px'
    }
  }, [editValue])

  const reflectionSummary = <ReflectorSummary data={data} reflection={relationships?.reflection} onNavigate={onNavigate} />
  return (
    <>
      <Section title="Secret">
        <PropertyList>
          <Property label="Type" value={data.type || 'Opaque'} />
          <Property label="Keys" value={String(dataKeys.length)} />
          {data.immutable && <Property label="Immutable" value="Yes" />}
        </PropertyList>
      </Section>

      {certificateInfo ? (
        <SecretCertificates key={data.metadata?.uid ?? `${data.metadata?.namespace}/${data.metadata?.name}`} info={certificateInfo}>
          {reflectionSummary}
        </SecretCertificates>
      ) : reflectionSummary}

      {valuesWithheld ? (
        <AlertBanner variant="warning" title="Values not shown" message={valuesWithheld.error} />
      ) : dataKeys.length > 0 && (
        <div className="flex items-center gap-2 p-3 bg-amber-500/10 border border-amber-500/30 rounded text-amber-400 text-sm">
          <AlertTriangle className="w-4 h-4 flex-shrink-0" />
          <span>
            Secret values are sensitive. Reveal carefully — anyone who can see your
            screen will see the plaintext.{masked && ' Access is logged. Editing loads all values.'}
          </span>
        </div>
      )}

      <Section title="Data" defaultExpanded contentClassName="">
        <div className="space-y-2 ph-no-capture">
          {error && <div role="alert"><AlertBanner variant="error" title="Cannot reveal Secret" message={error} /></div>}
          {dataKeys.map((key) => {
            if (valuesWithheld) {
              return (
                <div key={key} className="card-inner">
                  <span className="text-sm text-theme-text-primary truncate">{key}</span>
                </div>
              )
            }
            const decoded = revealed.has(key) ? revealed.get(key) : masked ? undefined : decodeBase64(data.data[key])
            const isBinary = decoded === null
            // A refresh can rotate the value while a clipboard write is pending.
            const copyId = JSON.stringify([data.metadata?.uid, data.metadata?.resourceVersion, key])
            const isCopied = copied === copyId
            const canEdit = onSaveSecretValue && !isImmutable && !isBinary
            // Without a save handler (the Secret was deleted, say) an open
            // editor would have a Save button that does nothing.
            const isEditing = editingKey === key && Boolean(canEdit)

            return (
              <div key={key} className="card-inner">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm text-theme-text-primary truncate">{key}</span>
                  <div className="flex items-center gap-1 shrink-0">
                    {revealed.has(key) && !isBinary && !isEditing && canEdit && (
                      <button
                        disabled={busy}
                        onClick={() => startEdit(key, decoded!)}
                        className="p-1 text-theme-text-tertiary hover:text-blue-400 transition-colors"
                        title={masked ? 'Load all values to edit this key' : 'Edit value'}
                      >
                        <Pencil className="w-3.5 h-3.5" />
                        {masked && <span className="text-xs">Load all to edit</span>}
                      </button>
                    )}
                    {!isBinary && !isEditing && (
                      <button
                        disabled={busy}
                        onClick={() => readKey(key, copyId)}
                        className="p-1 text-theme-text-tertiary hover:text-theme-text-primary transition-colors"
                        title={isCopied ? 'Copied' : 'Copy value'}
                        aria-label={isCopied ? `Copied value for ${key}` : `Copy value for ${key}`}
                      >
                        {isCopied ? (
                          <Check className="w-3.5 h-3.5 text-green-400" />
                        ) : (
                          <Copy className="w-3.5 h-3.5" />
                        )}
                      </button>
                    )}
                    {!isEditing && (
                      <button
                        disabled={busy}
                        onClick={() => readKey(key)}
                        className="inline-flex items-center gap-1 text-xs text-theme-text-secondary hover:text-theme-text-primary px-1.5 py-0.5 rounded hover:bg-theme-elevated transition-colors"
                      >
                        {revealed.has(key) ? (
                          <EyeOff className="w-3.5 h-3.5" />
                        ) : (
                          <Eye className="w-3.5 h-3.5" />
                        )}
                        {revealed.has(key) ? 'Hide' : 'Reveal'}
                      </button>
                    )}
                  </div>
                </div>
                {isEditing ? (
                  <div className="mt-2">
                    <textarea
                      ref={textareaRef}
                      value={editValue}
                      onChange={(e) => {
                        setEditValue(e.target.value)
                        setSaveError(null)
                      }}
                      autoCorrect="off"
                      autoCapitalize="off"
                      className="w-full bg-theme-field rounded p-2 text-xs text-theme-text-secondary font-mono border border-blue-500/50 focus:border-blue-500 focus:outline-none resize-none overflow-hidden whitespace-pre-wrap"
                      style={{ minHeight: '60px' }}
                      disabled={isSaving}
                    />
                    <p className="mt-1 text-xs text-theme-text-secondary">If this Secret changes in the cluster, Radar clears your unsaved edit.</p>
                    {saveError && (
                      <div role="alert" className="mt-2">
                        <AlertBanner variant="error" title="Not saved" message={saveError.reason} />
                      </div>
                    )}
                    <div className="flex items-center gap-2 mt-2">
                      <button
                        onClick={() => setShowSaveConfirm(true)}
                        disabled={isSaving}
                        className="flex items-center gap-1 px-2.5 py-1 text-xs btn-brand rounded"
                      >
                        {isSaving ? (
                          <RefreshCw className="w-3 h-3 animate-spin" />
                        ) : (
                          <Save className="w-3 h-3" />
                        )}
                        {isSaving ? 'Saving...' : 'Save'}
                      </button>
                      <button
                        onClick={cancelEdit}
                        disabled={isSaving}
                        className="flex items-center gap-1 px-2.5 py-1 text-xs text-theme-text-secondary hover:text-theme-text-primary rounded hover:bg-theme-elevated transition-colors disabled:opacity-50"
                      >
                        <XCircle className="w-3 h-3" />
                        Cancel
                      </button>
                    </div>
                  </div>
                ) : revealed.has(key) ? (
                  <pre className="mt-2 bg-theme-well rounded p-2 text-xs text-theme-text-secondary overflow-x-auto max-h-40 whitespace-pre-wrap">
                    {decoded ?? '[binary data]'}
                  </pre>
                ) : null}
              </div>
            )
          })}
          {dataKeys.length === 0 && (
            <div className="text-sm text-theme-text-tertiary">No data</div>
          )}
        </div>
      </Section>

      <ReflectorSection data={data} reflection={relationships?.reflection} onNavigate={onNavigate} />

      {editingKey && onSaveSecretValue && (
        <ConfirmDialog
          open={showSaveConfirm}
          onClose={() => setShowSaveConfirm(false)}
          onConfirm={() => handleSave(editingKey, editValue)}
          title="Update Secret"
          message={`Update key "${editingKey}" in secret "${data.metadata?.name || 'unknown'}"?`}
          details={isReflectorMirror(data) ? `This will modify the secret value immediately. ${reflectorEditNotice}` : "This will modify the secret value in the cluster immediately."}
          confirmLabel="Update"
          variant="warning"
          isLoading={isSaving}
        />
      )}
    </>
  )
}

function secretSaveErrorMessage(error: unknown): { reason?: string } {
  if (isFetchError(error) && error.status === 404) {
    return { reason: 'This Secret no longer exists in the cluster.' }
  }
  // The view reloads the Secret after a failed save, but that read can trail
  // the cluster by a moment, so the message can't promise it already shows
  // the change.
  if (isFetchError(error) && error.status === 409) {
    return { reason: 'This Secret changed after it loaded. Once the view reloads it, save again to apply your value to the latest version.' }
  }
  return { reason: error instanceof Error && error.message ? error.message : undefined }
}

function SecretCertificates({ info, children }: { info: SecretCertificateInfo; children: ReactNode }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [])

  const primary = info.certificates
  const leafCert = primary?.[0]
  const leafRemaining = leafCert ? Date.parse(leafCert.notAfter) - now : Infinity
  const chains = Object.entries(info.additionalKeys ?? {}).sort(([a], [b]) => a.localeCompare(b))
  if (primary?.length) chains.unshift(['tls.crt', primary])

  const certificateCount = chains.reduce((total, [, chain]) => total + chain.length, 0)
  let expiredCount = 0
  let expiringCount = 0
  const certificateSections = chains.flatMap(([key, chain], groupIndex) => chain.map((cert, index) => {
    const remaining = Date.parse(cert.notAfter) - now
    if (remaining <= 0) expiredCount++
    else if (remaining <= 30 * DAY) expiringCount++
    const position = chain.length > 1 ? ` (${index + 1}/${chain.length}) · ${cert.subject}` : ''
    const status = remaining <= 0 ? ' · Expired' : remaining <= 30 * DAY ? ` · Expires in ${formatDuration(remaining)}` : ''
    return (
      <CertificateInfoSection
        key={`${key}/${index}`}
        cert={cert}
        index={index}
        total={chain.length}
        expanded={groupIndex === 0 && index === 0}
        title={`Certificate · ${key}${position}${status}`}
        remaining={remaining}
      >
        {cert.organizations?.length ? <Property label="Organization" value={cert.organizations.join(', ')} /> : null}
      </CertificateInfoSection>
    )
  }))

  const summary = [`Certificates (${certificateCount})`, expiredCount && `${expiredCount} expired`, expiringCount && `${expiringCount} expiring`].filter(Boolean).join(' · ')
  return (
    <>
      {leafCert && leafRemaining <= 30 * DAY && (
        <AlertBanner
          variant={leafRemaining <= 7 * DAY ? 'error' : 'warning'}
          title={leafRemaining <= 0 ? 'Certificate has expired' : `Certificate expires in ${formatDuration(leafRemaining)}`}
          message={`${leafRemaining <= 0 ? 'Expired' : 'Expires'} ${formatDate(leafCert.notAfter)} · tls.crt`}
        />
      )}

      {children}
      {certificateCount > 6 ? <Section title={summary} defaultExpanded={false} contentClassName="pl-6 space-y-4" mountLazily>{certificateSections}</Section> : certificateSections}
    </>
  )
}

export function CertificateInfoSection({ cert, index, total, title: titleOverride, expanded, remaining = Date.parse(cert.notAfter) - Date.now(), children }: {
  cert: CertificateInfo
  index: number
  total: number
  title?: string
  expanded?: boolean
  remaining?: number
  /** Extra properties shown after the subject. */
  children?: ReactNode
}) {
  const expired = remaining <= 0
  const daysLeft = remaining / DAY
  const expiryTextColor = expired || daysLeft <= 7
    ? 'text-semantic-error'
    : daysLeft <= 30 ? 'text-warning-text' : 'text-theme-text-secondary'
  const duration = formatDuration(Math.abs(remaining))

  const title = titleOverride ?? (total > 1
    ? `Certificate ${index + 1} of ${total}`
    : 'Certificate Info')

  return (
    <Section title={title} icon={Shield} defaultExpanded={expanded ?? index === 0} mountLazily={expanded === false}>
      <PropertyList>
        <Property label="Subject (CN)" value={cert.subject} />
        {children}
        {cert.sans && cert.sans.length > 0 && (
          <Property label="SANs" value={
            <div className="flex flex-wrap gap-1">
              {cert.sans.map(san => (
                <span key={san} className="badge bg-theme-elevated text-theme-text-secondary">
                  {san}
                </span>
              ))}
            </div>
          } />
        )}
        <Property label="Issuer" value={
          <span>
            {cert.issuer}
            {cert.selfSigned && (
              <span className="ml-2 text-[10px] px-1 py-0.5 bg-yellow-500/10 text-yellow-400 rounded">self-signed</span>
            )}
          </span>
        } />
        <Property label="Key Type" value={cert.keyType} />
        <Property label="Serial" value={
          <span className="font-mono text-xs">{cert.serialNumber}</span>
        } />
        <Property label="Not Before" value={formatDate(cert.notBefore)} />
        <Property label="Expires" value={
          <span>
            {formatDate(cert.notAfter)}
            <span className={clsx('ml-2 text-xs', expiryTextColor)}>
              {expired ? `(expired ${duration} ago)` : `(${duration} remaining)`}
            </span>
          </span>
        } />
      </PropertyList>
    </Section>
  )
}
