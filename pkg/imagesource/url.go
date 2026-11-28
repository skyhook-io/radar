package imagesource

import (
	"net/url"
	"strconv"
	"strings"
)

// NormalizeRepositoryURL converts http(s), ssh, git, and SCP repository URLs into
// a redacted display form ("https://host/path") with userinfo, query, fragment,
// trailing slashes, and ".git" stripped. Path case is preserved.
func NormalizeRepositoryURL(raw string) (string, bool) {
	if !isSafeValue(raw) {
		return "", false
	}
	if strings.ContainsAny(raw, " \\") {
		return "", false
	}

	var host, port, escapedPath string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "https", "http", "ssh", "git":
		default:
			return "", false
		}

		host = strings.ToLower(u.Hostname())
		if !isValidHost(host) {
			return "", false
		}

		if p := u.Port(); p != "" {
			num, err := strconv.ParseUint(p, 10, 16)
			if err != nil || num == 0 {
				return "", false
			}
			// SSH and git ports do not apply to the https display URL; drop them along with default HTTP(S) ports.
			if (scheme == "https" && num != 443) || (scheme == "http" && num != 80) {
				port = strconv.FormatUint(num, 10)
			}
		}

		if !isSafePath(u.Path) {
			return "", false
		}
		escapedPath = u.EscapedPath()
	} else {
		var ok bool
		host, escapedPath, ok = parseSCPRepo(raw)
		if !ok {
			return "", false
		}
	}

	cleanedPath, ok := cleanRepoPath(escapedPath)
	if !ok {
		return "", false
	}

	hostPart := host
	if strings.Contains(hostPart, ":") {
		hostPart = "[" + hostPart + "]"
	}
	if port != "" {
		hostPart += ":" + port
	}

	display := "https://" + hostPart + "/" + cleanedPath
	if !isSafeValue(display) {
		return "", false
	}
	return display, true
}

// BrowseURL returns an https browse URL only for github.com, gitlab.com, and bitbucket.org.
func BrowseURL(display string) (string, bool) {
	norm, ok := NormalizeRepositoryURL(display)
	if !ok {
		return "", false
	}
	u, err := url.Parse(norm)
	if err != nil || u.Port() != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	path := strings.TrimPrefix(u.EscapedPath(), "/")
	segs := strings.Split(path, "/")

	switch host {
	case "github.com", "bitbucket.org":
		if len(segs) != 2 {
			return "", false
		}
	case "gitlab.com":
		if len(segs) < 2 {
			return "", false
		}
	default:
		return "", false
	}
	return norm, true
}

// CommitURL returns a commit browse URL for github.com, gitlab.com, or bitbucket.org.
func CommitURL(display, revision string) (string, bool) {
	browse, ok := BrowseURL(display)
	if !ok {
		return "", false
	}
	sha, ok := parseCommitRevision(revision)
	if !ok {
		return "", false
	}
	u, err := url.Parse(browse)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Hostname()) {
	case "github.com":
		return browse + "/commit/" + sha, true
	case "gitlab.com":
		return browse + "/-/commit/" + sha, true
	case "bitbucket.org":
		return browse + "/commits/" + sha, true
	default:
		return "", false
	}
}

func parseSCPRepo(raw string) (host, path string, ok bool) {
	atIdx := strings.IndexByte(raw, '@')
	if atIdx <= 0 {
		return "", "", false
	}
	user := raw[:atIdx]
	if strings.ContainsAny(user, ":/") {
		return "", "", false
	}
	rest := raw[atIdx+1:]
	colonIdx := strings.IndexByte(rest, ':')
	if colonIdx <= 0 {
		return "", "", false
	}
	host = strings.ToLower(rest[:colonIdx])
	if !isValidHost(host) {
		return "", "", false
	}
	rawPath := rest[colonIdx+1:]
	if idx := strings.IndexAny(rawPath, "?#"); idx >= 0 {
		rawPath = rawPath[:idx]
	}
	if !isSafePath(rawPath) {
		return "", "", false
	}
	return host, rawPath, true
}

func isValidHost(host string) bool {
	if host == "" || strings.ContainsAny(host, "/@?#\\ ") {
		return false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	return true
}

func isSafePath(p string) bool {
	if strings.ContainsAny(p, "\\ ") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func cleanRepoPath(rawPath string) (string, bool) {
	p := strings.TrimLeft(rawPath, "/")
	p = strings.TrimRight(p, "/")
	if strings.HasSuffix(strings.ToLower(p), ".git") {
		p = p[:len(p)-4]
		p = strings.TrimRight(p, "/")
	}
	if p == "" {
		return "", false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return p, true
}

func repoMatchesBaseImage(normalizedRepo, baseName string) bool {
	if normalizedRepo == "" || !isSafeValue(baseName) {
		return false
	}
	repoURL, err := url.Parse(normalizedRepo)
	if err != nil || repoURL.Port() != "" {
		return false
	}
	repoHost := strings.ToLower(repoURL.Hostname())
	repoPath := strings.Trim(repoURL.EscapedPath(), "/")
	if strings.Count(repoPath, "/") < 1 {
		return false
	}

	baseHost, basePath, ok := parseBaseImageRef(baseName)
	if !ok {
		return false
	}
	if canonicalForge(repoHost) != canonicalForge(baseHost) {
		return false
	}
	return strings.EqualFold(repoPath, basePath)
}

func parseBaseImageRef(ref string) (host, path string, ok bool) {
	if strings.ContainsAny(ref, " \\?#") {
		return "", "", false
	}
	ref, _, _ = strings.Cut(ref, "@")
	first, rest, found := strings.Cut(ref, "/")
	if !found || rest == "" {
		return "", "", false
	}
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return "", "", false
	}
	if strings.Contains(first, ":") {
		return "", "", false
	}
	host = strings.ToLower(first)
	if !isValidHost(host) {
		return "", "", false
	}
	// Strip optional :tag on the last path component.
	lastSlash := strings.LastIndexByte(rest, '/')
	if colon := strings.LastIndexByte(rest, ':'); colon > lastSlash {
		rest = rest[:colon]
	}
	path = strings.Trim(rest, "/")
	if path == "" || strings.Count(path, "/") < 1 {
		return "", "", false
	}
	return host, path, true
}

func canonicalForge(host string) string {
	switch host {
	case "github.com", "ghcr.io":
		return "github.com"
	case "gitlab.com", "registry.gitlab.com":
		return "gitlab.com"
	default:
		return host
	}
}
