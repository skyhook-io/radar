import { stripTrailingSlashes } from './url-path'

type ParsedRepo =
  | { provider: 'github' | 'gitlab' | 'bitbucket'; owner: string; repo: string }
  | { provider: 'azure-devops'; org: string; project: string; repo: string }
  | { provider: 'unknown' }

const SHA_RE = /^[0-9a-f]{40}$/i
const COMMIT_REVISION_RE = /^(?:[0-9a-f]{7,40}|[0-9a-f]{64})$/i

type KnownForge = {
  provider: 'github' | 'gitlab' | 'bitbucket'
  hostname: string
  owner: string
  repo: string
}

function stripDotGit(s: string): string {
  return s.replace(/\.git$/i, '')
}

function encodePath(path: string): string {
  return path
    .split('/')
    .filter(seg => seg.length > 0)
    .map(encodeURIComponent)
    .join('/')
}

// Refs (branches) can contain slashes — feature/foo — which providers serve as
// literal path segments. encodeURIComponent would turn those into %2F and 404.
function encodeRef(ref: string): string {
  return ref.split('/').map(encodeURIComponent).join('/')
}

// Validate `repoURL` is a well-formed http(s) URL and return the URL object.
// SCP-form (git@host:o/r), ssh://, git+ssh://, oci://, file://, etc. all
// return null — we don't manipulate user-supplied URLs to make them linkable.
function parseHttpRepoUrl(repoURL: string | undefined | null): URL | null {
  if (!repoURL) return null
  const trimmed = repoURL.trim()
  if (!trimmed) return null
  let url: URL
  try {
    url = new URL(trimmed)
  } catch {
    return null
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return null
  return url
}

function detectProvider(url: URL): ParsedRepo {
  const hostname = url.hostname.toLowerCase()
  const pathParts = stripTrailingSlashes(url.pathname.replace(/^\/+/, '')).split('/')

  if (hostname === 'github.com' || hostname === 'bitbucket.org') {
    if (pathParts.length < 2) return { provider: 'unknown' }
    return {
      provider: hostname === 'github.com' ? 'github' : 'bitbucket',
      owner: pathParts[0],
      repo: stripDotGit(pathParts[1]),
    }
  }

  if (hostname === 'gitlab.com') {
    // GitLab supports nested groups: the owner segment may itself be a slash-joined path.
    if (pathParts.length < 2) return { provider: 'unknown' }
    return {
      provider: 'gitlab',
      owner: pathParts.slice(0, -1).join('/'),
      repo: stripDotGit(pathParts[pathParts.length - 1]),
    }
  }

  // Azure DevOps URL shape: /{org}/{project}/_git/{repo} (dev.azure.com)
  // or {org}.visualstudio.com/{project}/_git/{repo} (legacy).
  if (hostname === 'dev.azure.com') {
    const gitIdx = pathParts.indexOf('_git')
    if (gitIdx < 2 || gitIdx + 1 >= pathParts.length) {
      return { provider: 'unknown' }
    }
    return {
      provider: 'azure-devops',
      org: pathParts.slice(0, gitIdx - 1).join('/'),
      project: pathParts[gitIdx - 1],
      repo: pathParts[gitIdx + 1],
    }
  }

  if (hostname.endsWith('.visualstudio.com')) {
    const gitIdx = pathParts.indexOf('_git')
    if (gitIdx < 1 || gitIdx + 1 >= pathParts.length) {
      return { provider: 'unknown' }
    }
    return {
      provider: 'azure-devops',
      org: hostname.slice(0, -'.visualstudio.com'.length),
      project: pathParts.slice(0, gitIdx).join('/'),
      repo: pathParts[gitIdx + 1],
    }
  }

  return { provider: 'unknown' }
}

// Pass-through linkability check: link the user's repoURL as-is iff it parses
// as http(s); never rewrite SCP/SSH forms.
export function buildRepoBrowseUrl(repoURL: string | undefined | null): string | null {
  return parseHttpRepoUrl(repoURL) ? repoURL!.trim() : null
}

export function buildPathBrowseUrl(
  repoURL: string | undefined | null,
  path: string | undefined | null,
  targetRevision: string | undefined | null
): string | null {
  if (!path || !path.trim()) return null
  const url = parseHttpRepoUrl(repoURL)
  if (!url) return null
  const parsed = detectProvider(url)
  if (parsed.provider === 'unknown') return null

  const rawRef = (targetRevision ?? '').trim()
  // GitHub and GitLab browse URLs accept "HEAD" as a ref token that resolves
  // to the default branch. Bitbucket Cloud's /src/ path does not — see the
  // bitbucket case below.
  const hasExplicitRef = rawRef !== '' && rawRef.toUpperCase() !== 'HEAD'
  const ref = hasExplicitRef ? rawRef : 'HEAD'
  const encodedPath = encodePath(path)
  if (!encodedPath) return null

  switch (parsed.provider) {
    case 'github':
      return `https://github.com/${parsed.owner}/${parsed.repo}/tree/${encodeRef(ref)}/${encodedPath}`
    case 'gitlab':
      return `https://gitlab.com/${parsed.owner}/${parsed.repo}/-/tree/${encodeRef(ref)}/${encodedPath}`
    case 'bitbucket':
      // Bitbucket Cloud's /src/{ref}/... endpoint requires a real branch name
      // or commit hash; HEAD 404s. Without an explicit ref we can't build a
      // working deep link, so fall through to plain text.
      if (!hasExplicitRef) return null
      return `https://bitbucket.org/${parsed.owner}/${parsed.repo}/src/${encodeRef(ref)}/${encodedPath}`
    case 'azure-devops': {
      const isSha = hasExplicitRef && SHA_RE.test(rawRef)
      const versionParam = hasExplicitRef ? `&version=${isSha ? 'GC' : 'GB'}${encodeURIComponent(rawRef)}` : ''
      // org/project/repo are taken straight from url.pathname segments, which the URL
      // parser leaves percent-encoded — re-encoding would double-encode (My%20X → My%2520X).
      return `https://dev.azure.com/${parsed.org}/${parsed.project}/_git/${parsed.repo}?path=/${encodedPath}${versionParam}`
    }
  }
}

function parseKnownForge(repoURL: string | undefined | null): KnownForge | null {
  const url = parseHttpRepoUrl(repoURL)
  if (!url || url.port) return null
  const hostname = url.hostname.toLowerCase()
  if (hostname !== 'github.com' && hostname !== 'gitlab.com' && hostname !== 'bitbucket.org') {
    return null
  }
  const rawParts = stripTrailingSlashes(url.pathname.replace(/^\/+/, '')).split('/')
  if (rawParts.some((seg) => !seg || seg === '.' || seg === '..')) return null

  const last = stripDotGit(rawParts[rawParts.length - 1])
  if (!last || last === '.' || last === '..') return null

  if (hostname === 'github.com' || hostname === 'bitbucket.org') {
    if (rawParts.length !== 2) return null
    return {
      provider: hostname === 'github.com' ? 'github' : 'bitbucket',
      hostname,
      owner: rawParts[0],
      repo: last,
    }
  }

  if (rawParts.length < 2 || rawParts.includes('-')) return null
  return {
    provider: 'gitlab',
    hostname,
    owner: rawParts.slice(0, -1).join('/'),
    repo: last,
  }
}

// Canonical https browse URL for GitHub, GitLab, and Bitbucket only.
// Refuses SCP/SSH forms, Azure DevOps, and unknown hosts.
export function buildForgeRepoBrowseUrl(repoURL: string | undefined | null): string | null {
  const forge = parseKnownForge(repoURL)
  if (!forge) return null
  return `https://${forge.hostname}/${forge.owner}/${forge.repo}`
}

// Path browse URL for GitHub, GitLab, and Bitbucket only.
// Refuses SCP/SSH forms, Azure DevOps, unknown hosts, and malformed paths.
export function buildForgePathBrowseUrl(
  repoURL: string | undefined | null,
  path: string | undefined | null,
  revision?: string | undefined | null,
): string | null {
  const forge = parseKnownForge(repoURL)
  if (!forge || !path) return null
  const cleaned = stripTrailingSlashes(path.trim().replace(/^\.\/+/, '').replace(/^\/+/, ''))
  if (!cleaned || cleaned === '.') return null
  const segments = cleaned.split('/').filter((seg) => seg.length > 0 && seg !== '.')
  if (segments.length === 0 || segments.some((seg) => seg === '..')) return null
  const encodedPath = segments.map(encodeURIComponent).join('/')

  const rawRef = (revision ?? '').trim()
  const hasExplicitRef = rawRef !== '' && rawRef.toUpperCase() !== 'HEAD'
  const ref = hasExplicitRef ? rawRef : 'HEAD'
  const base = `https://${forge.hostname}/${forge.owner}/${forge.repo}`

  switch (forge.provider) {
    case 'github':
      return `${base}/tree/${encodeRef(ref)}/${encodedPath}`
    case 'gitlab':
      return `${base}/-/tree/${encodeRef(ref)}/${encodedPath}`
    case 'bitbucket':
      if (!hasExplicitRef) return null
      return `${base}/src/${encodeRef(ref)}/${encodedPath}`
  }
}

// Commit browse URL for GitHub, GitLab, and Bitbucket only.
// Refuses SCP/SSH forms, Azure DevOps, unknown hosts, and non-commit revisions.
export function buildCommitBrowseUrl(
  repoURL: string | undefined | null,
  revision: string | undefined | null,
): string | null {
  const forge = parseKnownForge(repoURL)
  if (!forge || !revision) return null
  const sha = revision.trim().toLowerCase()
  if (!COMMIT_REVISION_RE.test(sha)) return null
  const base = `https://${forge.hostname}/${forge.owner}/${forge.repo}`
  switch (forge.provider) {
    case 'github':
      return `${base}/commit/${sha}`
    case 'gitlab':
      return `${base}/-/commit/${sha}`
    case 'bitbucket':
      return `${base}/commits/${sha}`
  }
}

export function formatRepoDisplayName(repoURL: string | undefined | null): string {
  if (!repoURL) return ''
  const forge = parseKnownForge(repoURL)
  if (forge) return `${forge.owner}/${forge.repo}`
  const url = parseHttpRepoUrl(repoURL)
  if (!url) return repoURL.trim()
  const path = stripDotGit(stripTrailingSlashes(url.pathname.replace(/^\/+/, '')))
  const host = url.port ? `${url.hostname}:${url.port}` : url.hostname
  return path ? `${host}/${path}` : host
}

export function shortCommitSha(revision: string | undefined | null): string {
  if (!revision) return ''
  const trimmed = revision.trim()
  if (COMMIT_REVISION_RE.test(trimmed)) return trimmed.slice(0, 7)
  return trimmed
}
