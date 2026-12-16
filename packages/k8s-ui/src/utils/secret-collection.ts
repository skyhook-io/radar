// The notice for clusters where an admin turned off Radar's Secret collection
// (chart value rbac.secretAccess: none). Distinct from a caller's own access:
// granting a person more RBAC doesn't bring these views back.

export const SECRETS_NOT_COLLECTED_TITLE = "Secrets aren't collected on this cluster"
export const SECRETS_NOT_COLLECTED_BODY =
  "A cluster admin turned off Radar's access to Secrets (rbac.secretAccess: none)."

/** True only when Radar says so; an older Radar sends nothing, which means collected. */
export function secretsNotCollectedByPolicy(secretCollection: string | undefined): boolean {
  return secretCollection === 'disabled-by-policy'
}

// The notice for clusters where an admin picks the namespaces Radar may read
// Secrets in (rbac.secretAccess: manual) and Radar can read them in none.
export const SECRETS_MANUAL_NO_ACCESS_TITLE = 'Radar has no access to Secrets here'
export const SECRETS_MANUAL_NO_ACCESS_BODY =
  "A cluster admin chooses the namespaces Radar may read Secrets in (rbac.secretAccess: manual), and it can't read them in any. To show them, grant Radar's ServiceAccount get, list and watch on Secrets in those namespaces. Radar picks the change up within 5 minutes."

/** True when the chart leaves Secret access to a cluster admin. */
export function secretsCollectedManually(secretCollection: string | undefined): boolean {
  return secretCollection === 'manual'
}

/** The note over a Secrets list Radar read live as the signed-in person, because it doesn't collect Secrets. */
export const SECRETS_LIVE_READ_NOTE =
  "Read live with your access. Refresh to see changes."

/** Radar answered that it doesn't collect the kind (error_code radar_kind_not_collected). */
export function isSecretsNotCollectedError(error: unknown): boolean {
  return (error as { data?: { error_code?: unknown } } | null | undefined)?.data?.error_code === 'radar_kind_not_collected'
}
