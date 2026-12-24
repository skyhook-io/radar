import { Shield, FileText, Info } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, useOperationalIssuesShown} from '../../ui/drawer-components'

interface CertificateRequestRendererProps {
  data: any
}

export function CertificateRequestRenderer({ data }: CertificateRequestRendererProps) {
  const spec = data.spec || {}
  const status = data.status || {}
  const conditions = status.conditions || []
  const issuerRef = spec.issuerRef || {}
  const usages = spec.usages || []
  const ownerRefs = data.metadata?.ownerReferences || []

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  const approvedCond = conditions.find((c: any) => c.type === 'Approved')
  const deniedCond = conditions.find((c: any) => c.type === 'Denied')

  const isReady = readyCond?.status === 'True'
  const operationalIssuesShown = useOperationalIssuesShown()
  const isApproved = approvedCond?.status === 'True'
  const isDenied = deniedCond?.status === 'True'
  const invalidCond = conditions.find((c: any) => c.type === 'InvalidRequest' && c.status === 'True')
  // Issuance in progress, not a failure.
  const isPending = !isReady && !isDenied && !invalidCond && (readyCond?.status !== 'False' || readyCond.reason === 'Pending')
  const failedCond = invalidCond ?? (readyCond?.status === 'False' && !isPending ? readyCond : undefined)

  const ownerCertificate = ownerRefs.find((ref: any) => ref.kind === 'Certificate')

  return (
    <>
      {/* Problem detection alerts */}
      {failedCond && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="Certificate Request Not Ready"
          message={<>{failedCond.reason && <span className="font-medium">{failedCond.reason}: </span>}{failedCond.message || 'The certificate request is not in a ready state.'}</>}
        />
      )}

      {/* The Certificate's Issue carries the denial's reason. A request without a
          Certificate gets an Issue only for Ready, whose message can leave it out. */}
      {isDenied && !(operationalIssuesShown && ownerCertificate) && (
        <AlertBanner
          variant="error"
          title="Certificate request was denied"
          message={<>{deniedCond.reason && <span className="font-medium">{deniedCond.reason}: </span>}{deniedCond.message || 'The certificate request has been denied by the approver.'}</>}
        />
      )}

      {/* Status */}
      <Section title="Status" icon={Shield}>
        <PropertyList>
          <Property
            label="Ready"
            value={
              <span className={clsx(
                'badge',
                isReady
                  ? 'status-green'
                  : isPending
                    ? 'status-amber'
                    : 'status-red'
              )}>
                {isReady ? 'Ready' : isPending ? 'Pending' : 'Not Ready'}
              </span>
            }
          />
          <Property
            label="Approved"
            value={
              <span className={clsx(
                'badge',
                isApproved
                  ? 'status-green'
                  : isDenied
                    ? 'status-red'
                    : 'status-amber'
              )}>
                {isApproved ? 'Yes' : isDenied ? 'No' : 'Pending'}
              </span>
            }
          />
          <Property label="Reason" value={readyCond?.reason} />
          {ownerCertificate && (
            <Property label="Owner Certificate" value={ownerCertificate.name} />
          )}
        </PropertyList>
      </Section>

      {/* Issuer */}
      <Section title="Issuer" icon={Info}>
        <PropertyList>
          <Property label="Kind" value={issuerRef.kind} />
          <Property label="Name" value={issuerRef.name} />
          <Property label="Group" value={issuerRef.group} />
        </PropertyList>
      </Section>

      {/* Request Details */}
      <Section title="Request Details" icon={FileText}>
        <PropertyList>
          <Property label="Duration" value={spec.duration} />
          {usages.length > 0 && (
            <Property
              label="Usages"
              value={
                <div className="flex flex-wrap gap-1">
                  {usages.map((usage: string) => (
                    <span
                      key={usage}
                      className="badge bg-theme-elevated text-theme-text-secondary"
                    >
                      {usage}
                    </span>
                  ))}
                </div>
              }
            />
          )}
          <Property label="Has Certificate" value={status.certificate ? 'Yes' : 'No'} />
        </PropertyList>
      </Section>

      {/* Conditions */}
      <ConditionsSection conditions={conditions} />
    </>
  )
}
