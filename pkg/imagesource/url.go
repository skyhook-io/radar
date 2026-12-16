package imagesource

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// NormalizeRepositoryURL converts http(s), ssh, git, and SCP repository URLs into
// a redacted display form with userinfo, query, fragment, trailing slashes, and
// ".git" stripped. Path case is preserved.
//
// Input http:// stays http:// (preserving non-default ports). SCP and ssh://
// URLs are rewritten to https:// only for github.com, gitlab.com, and
// bitbucket.org; other hosts keep an ssh://host/path display form.
func NormalizeRepositoryURL(raw string) (string, bool) {
	if !isSafeValue(raw) {
		return "", false
	}
	if strings.ContainsAny(raw, " \\") {
		return "", false
	}

	toParse := raw
	if !strings.Contains(raw, "://") {
		var ok bool
		toParse, ok = scpToSSHURL(raw)
		if !ok {
			return "", false
		}
	}

	u, err := url.Parse(toParse)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https", "http", "ssh", "git":
	default:
		return "", false
	}

	host := strings.ToLower(u.Hostname())
	if !isValidHost(host) && !(u.Port() != "" && isValidDNSHost(host)) {
		return "", false
	}

	publicForge := isPublicForge(host)
	var outScheme string
	var defaultPort uint64
	switch scheme {
	case "https":
		outScheme = "https"
		defaultPort = 443
	case "http":
		outScheme = "http"
		defaultPort = 80
	case "ssh":
		if publicForge {
			outScheme = "https"
		} else {
			outScheme = "ssh"
			defaultPort = 22
		}
	case "git":
		if publicForge {
			outScheme = "https"
		} else {
			outScheme = "git"
			defaultPort = 9418
		}
	}

	var port string
	if p := u.Port(); p != "" {
		num, err := strconv.ParseUint(p, 10, 16)
		if err != nil || num == 0 {
			return "", false
		}
		// Drop ports when rewriting ssh/git to https, and drop each scheme's
		// default port, except on a dotless host, which is only valid with one.
		if defaultPort != 0 && (num != defaultPort || !strings.Contains(host, ".")) {
			port = strconv.FormatUint(num, 10)
		}
	}

	if !isSafePath(u.Path) {
		return "", false
	}
	cleanedPath, ok := cleanRepoPath(u.EscapedPath())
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

	display := outScheme + "://" + hostPart + "/" + cleanedPath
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
	if u.Scheme != "https" && u.Scheme != "http" {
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
		if len(segs) < 2 || slices.Contains(segs, "-") {
			return "", false
		}
	default:
		return "", false
	}
	return "https://" + host + "/" + path, true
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

func isPublicForge(host string) bool {
	return host == "github.com" || host == "gitlab.com" || host == "bitbucket.org"
}

func scpToSSHURL(raw string) (string, bool) {
	atIdx := strings.IndexByte(raw, '@')
	if atIdx <= 0 {
		return "", false
	}
	user := raw[:atIdx]
	if strings.ContainsAny(user, ":/") {
		return "", false
	}
	rest := raw[atIdx+1:]
	colonIdx := strings.IndexByte(rest, ':')
	if colonIdx <= 0 {
		return "", false
	}
	host := rest[:colonIdx]
	if !isValidHost(host) {
		return "", false
	}
	rawPath := rest[colonIdx+1:]
	if rawPath == "" {
		return "", false
	}
	return "ssh://" + host + "/" + strings.TrimLeft(rawPath, "/"), true
}

func isValidHost(host string) bool {
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		addr, err := netip.ParseAddr(host[1 : len(host)-1])
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		num, err := strconv.ParseUint(p, 10, 16)
		if err != nil || num == 0 {
			return false
		}
		if addr, err := netip.ParseAddr(h); err == nil {
			return addr.Zone() == ""
		}
		return isValidDNSHost(h)
	}
	// A bare word without a port isn't accepted as a host: it is what a
	// credential with an unescaped slash ("https://token/rest@host/repo")
	// parses into.
	return strings.Contains(host, ".") && isValidDNSHost(host)
}

func isValidDNSHost(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func isSafePath(p string) bool {
	if strings.Contains(p, "\\") {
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

func repoOwnerMatchesImageRef(normalizedRepo, imageRef string) bool {
	if normalizedRepo == "" || imageRef == "" {
		return false
	}
	repoOwner, repoLeaf, ok := repoURLOwnerAndLeaf(normalizedRepo)
	if !ok {
		return false
	}
	imgOwner, imgLeaf, ok := imageRefOwnerAndLeaf(imageRef)
	if !ok {
		return false
	}
	if !strings.EqualFold(repoOwner, imgOwner) {
		return false
	}
	normRepoLeaf := normalizeLeafName(repoLeaf)
	return normRepoLeaf != "" && normRepoLeaf == normalizeLeafName(imgLeaf)
}

func normalizeLeafName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' || c == '_' || c == '.' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func repoURLOwnerAndLeaf(normalizedRepo string) (owner, leaf string, ok bool) {
	u, err := url.Parse(normalizedRepo)
	if err != nil {
		return "", "", false
	}
	p := strings.Trim(u.EscapedPath(), "/")
	segs := strings.Split(p, "/")
	if len(segs) < 2 || segs[0] == "" || segs[len(segs)-1] == "" {
		return "", "", false
	}
	return segs[0], segs[len(segs)-1], true
}

func imageRefOwnerAndLeaf(ref string) (owner, leaf string, ok bool) {
	if !isSafeValue(ref) || strings.ContainsAny(ref, " \\?#") || strings.Contains(ref, "://") {
		return "", "", false
	}
	ref, _, _ = strings.Cut(ref, "@")
	first, rest, found := strings.Cut(ref, "/")
	if !found || first == "" || rest == "" {
		return "", "", false
	}
	var path string
	if strings.ContainsAny(first, ".:") || strings.EqualFold(first, "localhost") {
		host := first
		if strings.Contains(first, ":") {
			var err error
			host, _, err = net.SplitHostPort(first)
			if err != nil {
				return "", "", false
			}
		}
		if !isValidHost(strings.ToLower(host)) && !(host != first && isValidDNSHost(strings.ToLower(host))) {
			return "", "", false
		}
		path = rest
	} else {
		path = ref
	}
	// Strip optional :tag on the last path component.
	lastSlash := strings.LastIndexByte(path, '/')
	if colon := strings.LastIndexByte(path, ':'); colon > lastSlash {
		path = path[:colon]
	}
	segs := strings.Split(path, "/")
	if len(segs) < 2 {
		return "", "", false
	}
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", false
		}
	}
	return segs[0], segs[len(segs)-1], true
}
