import { ShieldAlert } from 'lucide-react'
import { ApiError } from '../api/client'

// The older refusal, from a Radar that names no reason.
const DISALLOWED_PRINCIPAL = 'identity asserts a disallowed principal'
const SYSTEM_PRINCIPAL_COPY = "Radar won't act for Kubernetes system accounts or groups (names starting with system:). Sign in with a regular user account."

// Radar refuses every request from an account it won't act as (system:masters,
// or a service account in constrained mode), so the app would otherwise wait
// on "Connecting to cluster" forever. Returns the server's message.
export function identityRefusalMessage(error: unknown): string | undefined {
  if (!(error instanceof ApiError) || error.status !== 403) return undefined
  if (error.data?.error_code === 'impersonation_identity_unsupported') return error.message
  if (error.data?.error === DISALLOWED_PRINCIPAL) return SYSTEM_PRINCIPAL_COPY
  return undefined
}

export function IdentityRefusalView({ message }: { message: string }) {
  return (
    <div className="flex-1 flex items-start justify-center pt-12 px-8 bg-theme-base">
      <div className="max-w-xl w-full flex flex-col items-center text-center">
        <div className="w-14 h-14 rounded-full bg-amber-500/10 flex items-center justify-center mb-5">
          <ShieldAlert className="w-8 h-8 text-amber-500" />
        </div>
        <h2 className="text-xl font-semibold text-theme-text-primary mb-6">Radar can’t act for your account</h2>
        <div className="w-full bg-theme-surface border border-theme-border rounded-lg p-4 text-left">
          <p className="text-sm text-theme-text-secondary break-words">{message}</p>
        </div>
      </div>
    </div>
  )
}
