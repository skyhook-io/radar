package imageid

import "strings"

// NormalizeImageRef canonicalizes an OCI image reference for equality checks:
// Docker Hub short names expand to docker.io/library/<name>, Docker Hub host
// aliases collapse to docker.io, missing tags default to :latest when no
// digest is present, and registry/repo/digest components are lowercased while
// tag casing is preserved.
func NormalizeImageRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	namePart := ref
	digestPart := ""
	if at := strings.LastIndex(ref, "@"); at >= 0 {
		namePart = ref[:at]
		digestPart = strings.ToLower(ref[at+1:])
	}

	repoPart := namePart
	tagPart := ""
	if slash, colon := strings.LastIndex(namePart, "/"), strings.LastIndex(namePart, ":"); colon > slash {
		repoPart = namePart[:colon]
		tagPart = namePart[colon+1:]
	}
	if tagPart == "" && digestPart == "" {
		tagPart = "latest"
	}

	var registry, repo string
	if idx := strings.Index(repoPart, "/"); idx < 0 {
		registry = "docker.io"
		repo = "library/" + strings.ToLower(repoPart)
	} else {
		first := strings.ToLower(repoPart[:idx])
		rest := strings.ToLower(repoPart[idx+1:])
		if first == "localhost" || strings.ContainsAny(first, ".:") {
			registry = first
			repo = rest
			switch registry {
			case "docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
				registry = "docker.io"
				if !strings.Contains(repo, "/") {
					repo = "library/" + repo
				}
			}
		} else {
			registry = "docker.io"
			repo = first + "/" + rest
		}
	}

	out := registry + "/" + repo
	if tagPart != "" {
		out += ":" + tagPart
	}
	if digestPart != "" {
		out += "@" + digestPart
	}
	return out
}

func sha256Digest(ref string) string {
	if at := strings.LastIndex(ref, "@"); at >= 0 {
		ref = ref[at+1:]
	}
	tail := strings.ToLower(strings.TrimSpace(ref))
	if strings.HasPrefix(tail, "sha256:") {
		return tail
	}
	return ""
}

// MatchesTemplateImage reports whether a running container's image/digest
// matches a workload template's declared image reference. When the template
// specifies a digest, comparison matches by digest (or normalized ref). When
// the template has no digest, a trailing @sha256:... pinned onto the Pod image
// by an admission webhook is stripped before comparing normalized references.
func MatchesTemplateImage(podImage, podDigest, templateImage string) bool {
	tmpl := strings.TrimSpace(templateImage)
	if tmpl == "" {
		return false
	}
	pod := strings.TrimSpace(podImage)
	if strings.Contains(tmpl, "@") {
		if podDigest != "" {
			if td, pd := sha256Digest(tmpl), sha256Digest(podDigest); td != "" && td == pd {
				return true
			}
		}
		return pod != "" && NormalizeImageRef(pod) == NormalizeImageRef(tmpl)
	}
	if pod == "" {
		return false
	}
	if at := strings.LastIndex(pod, "@"); at >= 0 && strings.HasPrefix(strings.ToLower(pod[at+1:]), "sha256:") {
		pod = pod[:at]
	}
	return NormalizeImageRef(pod) == NormalizeImageRef(tmpl)
}
