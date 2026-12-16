package imageid

import (
	"strings"
	"testing"
)

func TestParsePullable(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	cases := []struct {
		name       string
		in         string
		wantRepo   string
		wantDigest string
		wantOK     bool
	}{
		{
			name:       "docker-pullable repo digest",
			in:         "docker-pullable://ghcr.io/acme/api@sha256:" + hex64,
			wantRepo:   "ghcr.io/acme/api",
			wantDigest: "sha256:" + hex64,
			wantOK:     true,
		},
		{
			name:       "plain repo digest",
			in:         "ghcr.io/acme/api@sha256:" + hex64,
			wantRepo:   "ghcr.io/acme/api",
			wantDigest: "sha256:" + hex64,
			wantOK:     true,
		},
		{
			name:   "empty rejected",
			in:     "",
			wantOK: false,
		},
		{
			name:   "bare local sha256 rejected",
			in:     "sha256:" + hex64,
			wantOK: false,
		},
		{
			name:   "empty repo rejected",
			in:     "@sha256:" + hex64,
			wantOK: false,
		},
		{
			name:   "short digest rejected",
			in:     "docker-pullable://ghcr.io/acme/api@sha256:abcdef",
			wantOK: false,
		},
		{
			name:   "non-hex digest rejected",
			in:     "docker-pullable://ghcr.io/acme/api@sha256:" + strings.Repeat("g", 64),
			wantOK: false,
		},
		{
			name:   "uppercase hex rejected",
			in:     "docker-pullable://ghcr.io/acme/api@sha256:" + strings.Repeat("A", 64),
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, digest, ok := ParsePullable(tc.in)
			if ok != tc.wantOK || repo != tc.wantRepo || digest != tc.wantDigest {
				t.Fatalf("ParsePullable(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.in, repo, digest, ok, tc.wantRepo, tc.wantDigest, tc.wantOK)
			}
		})
	}
}
