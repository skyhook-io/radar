// Remediation commands are typed into an interactive terminal, so quoting is
// not a sufficient defense: the PTY line discipline acts on control bytes
// (^C cancels the line, newline submits it) before any shell parses the
// quotes, and the Windows cmd.exe fallback ignores POSIX quoting entirely.
// Values derived from a kubeconfig context name — which is routinely supplied
// by someone else — must therefore be checked, not escaped: anything outside
// this set means the command is not offered at all.
//
// The set covers every value real provider context names produce (cluster
// names, regions/zones, project and account IDs) and must start
// alphanumeric so a value can never lead with `-` (flag injection), `~`, or
// `=` (zsh path expansion).
const SHELL_SAFE_VALUE = /^[A-Za-z0-9][A-Za-z0-9._:@-]*$/

export function isShellSafeValue(value: string | null | undefined): value is string {
  return typeof value === 'string' && SHELL_SAFE_VALUE.test(value)
}

export function allShellSafe(...values: (string | null | undefined)[]): boolean {
  return values.every(isShellSafeValue)
}

// Kubeconfig context names may also contain `/`: OpenShift writes
// namespace/api-server:port/user. Like a path separator, it means nothing to
// the shell.
const SHELL_SAFE_CONTEXT_NAME = /^[A-Za-z0-9][A-Za-z0-9._:@/-]*$/

export function isShellSafeContextName(value: string | null | undefined): value is string {
  return typeof value === 'string' && SHELL_SAFE_CONTEXT_NAME.test(value)
}

// AWS SSO profile names may contain `/` as a path separator
// (e.g. "myorg/my-account/my-role") — safe in shell arguments since `/`
// has no special meaning to the shell itself.
const SHELL_SAFE_AWS_PROFILE = /^[A-Za-z0-9][A-Za-z0-9._:@/-]*$/

export function isShellSafeAWSProfile(value: string | null | undefined): value is string {
  return typeof value === 'string' && SHELL_SAFE_AWS_PROFILE.test(value)
}

// Returns ` --profile <name>` for embedding in an aws CLI hint, or '' when no
// profile is pinned or the name fails the allowlist — the hint then falls
// back to the ambient profile rather than offering nothing.
export function awsProfileFlag(profile: string | null | undefined): string {
  return isShellSafeAWSProfile(profile) ? ` --profile ${profile}` : ''
}
