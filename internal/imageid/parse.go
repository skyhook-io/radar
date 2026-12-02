// Package imageid parses kubelet-reported container status imageIDs.
package imageid

import "strings"

// ParsePullable extracts the repository and sha256 digest from a pullable
// kubelet container status imageID (e.g.
// "docker-pullable://ghcr.io/acme/api@sha256:..."). Bare local "sha256:..."
// IDs without a repository prefix return ok=false.
func ParsePullable(imageID string) (repo, digest string, ok bool) {
	id := strings.TrimPrefix(imageID, "docker-pullable://")
	repo, digest, ok = strings.Cut(id, "@")
	if !ok || repo == "" || !strings.HasPrefix(digest, "sha256:") {
		return "", "", false
	}
	hex := strings.TrimPrefix(digest, "sha256:")
	if len(hex) != 64 {
		return "", "", false
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", "", false
		}
	}
	return repo, digest, true
}
