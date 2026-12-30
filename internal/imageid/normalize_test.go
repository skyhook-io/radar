package imageid

import (
	"strings"
	"testing"
)

func TestNormalizeImageRef(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"nginx:1.25", "docker.io/library/nginx:1.25"},
		{"docker.io/library/nginx:1.25", "docker.io/library/nginx:1.25"},
		{"index.docker.io/library/nginx:1.25", "docker.io/library/nginx:1.25"},
		{"registry-1.docker.io/library/nginx:1.25", "docker.io/library/nginx:1.25"},
		{"docker.io/nginx:1.25", "docker.io/library/nginx:1.25"},
		{"nginx", "docker.io/library/nginx:latest"},
		{"acme/web:v1.2-RC1", "docker.io/acme/web:v1.2-RC1"},
		{"docker.io/acme/web:v1.2-RC1", "docker.io/acme/web:v1.2-RC1"},
		{"index.docker.io/acme/web:v1.2-RC1", "docker.io/acme/web:v1.2-RC1"},
		{"ghcr.io/Acme/API:v2", "ghcr.io/acme/api:v2"},
		{"localhost:5000/app", "localhost:5000/app:latest"},
		{"localhost:5000/app:v3", "localhost:5000/app:v3"},
		{"nginx@sha256:ABC", "docker.io/library/nginx@sha256:abc"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeImageRef(tc.in); got != tc.want {
			t.Errorf("NormalizeImageRef(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMatchesTemplateImage(t *testing.T) {
	shaA := "sha256:" + strings.Repeat("a", 64)
	shaB := "sha256:" + strings.Repeat("b", 64)
	cases := []struct {
		name      string
		podImage  string
		podDigest string
		tmpl      string
		want      bool
	}{
		{"exact", "ghcr.io/acme/api:v2", "", "ghcr.io/acme/api:v2", true},
		{"webhook pinned digest", "ghcr.io/acme/api:v2@" + shaA, "", "ghcr.io/acme/api:v2", true},
		{"docker hub short vs canonical", "docker.io/library/nginx:1.25", "", "nginx:1.25", true},
		{"docker hub index alias", "index.docker.io/library/nginx:1.25", "", "nginx:1.25", true},
		{"docker hub canonical + webhook digest", "index.docker.io/library/nginx:1.25@" + shaA, "", "nginx:1.25", true},
		{"different tag", "nginx:1.24@" + shaA, "", "nginx:1.25", false},
		{"template digest matches podDigest", "ghcr.io/acme/api:v1", "ghcr.io/acme/api@" + shaA, "ghcr.io/acme/api@" + shaA, true},
		{"template digest mismatches", "ghcr.io/acme/api:v1@" + shaA, "ghcr.io/acme/api@" + shaA, "ghcr.io/acme/api@" + shaB, false},
		{"empty template", "nginx:1.25", "", "", false},
	}
	for _, tc := range cases {
		if got := MatchesTemplateImage(tc.podImage, tc.podDigest, tc.tmpl); got != tc.want {
			t.Errorf("%s: MatchesTemplateImage(%q, %q, %q) = %v, want %v", tc.name, tc.podImage, tc.podDigest, tc.tmpl, got, tc.want)
		}
	}
}

func TestSatisfiesImage(t *testing.T) {
	shaA := "@sha256:" + strings.Repeat("a", 64)
	shaB := "@sha256:" + strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, declared, expected string
		want                     bool
	}{
		{"short form", "docker.io/library/nginx:1.25", "nginx:1.25", true},
		{"other tag", "acme/web:v1", "acme/web:v2", false},
		{"tag case matters", "acme/web:V2", "acme/web:v2", false},
		{"registry port", "localhost:5000/web:v2", "localhost:5000/web:v2", true},
		{"registry port without tag", "localhost:5000/web", "localhost:5000/web:latest", true},
		{"declared digest ignored for a tag", "acme/web:v2" + shaA, "acme/web:v2", true},
		{"declared digest only can't prove a tag", "acme/web" + shaA, "acme/web:v2", false},
		{"declared digest only is not latest", "acme/web" + shaA, "acme/web", false},
		{"digest with declared tag", "acme/web:v2" + shaA, "acme/web" + shaA, true},
		{"digest with both tags", "acme/web:v2" + shaA, "acme/web:release" + shaA, true},
		{"other digest", "acme/web:v2" + shaA, "acme/web:v2" + shaB, false},
		{"digest in another repository", "mirror/web" + shaA, "acme/web" + shaA, false},
		{"digest against a tag", "acme/web:v2", "acme/web:v2" + shaA, false},
		{"empty declared", "", "acme/web:v2", false},
		{"empty both", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SatisfiesImage(tc.declared, tc.expected); got != tc.want {
				t.Fatalf("SatisfiesImage(%q, %q) = %v", tc.declared, tc.expected, got)
			}
		})
	}
	if !SameRepository("nginx:1", "docker.io/library/nginx"+shaA) || SameRepository("acme/web:v1", "acme/api:v1") {
		t.Fatal("SameRepository")
	}
}
