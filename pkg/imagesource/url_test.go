package imagesource

import (
	"strings"
	"testing"
)

func TestNormalizeRepositoryURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{
			name: "scp github preserves path case and strips .git",
			raw:  "git@github.com:Acme/API.git",
			want: "https://github.com/Acme/API",
			ok:   true,
		},
		{
			name: "https strips userinfo query fragment and .git",
			raw:  "https://user:tok@github.com/a/b.git?x=1#f",
			want: "https://github.com/a/b",
			ok:   true,
		},
		{
			name: "ssh gitlab with default port 22 and subgroup",
			raw:  "ssh://git@gitlab.com:22/g/sub/r.git",
			want: "https://gitlab.com/g/sub/r",
			ok:   true,
		},
		{
			name: "azure devops display ok",
			raw:  "https://dev.azure.com/o/p/_git/r",
			want: "https://dev.azure.com/o/p/_git/r",
			ok:   true,
		},
		{
			name: "http and uppercase host normalized",
			raw:  "HTTP://GITHUB.COM:80/Org/Repo/",
			want: "https://github.com/Org/Repo",
			ok:   true,
		},
		{
			name: "git scheme normalized",
			raw:  "git://github.com:9418/org/repo.git/",
			want: "https://github.com/org/repo",
			ok:   true,
		},
		{
			name: "custom https port preserved",
			raw:  "https://git.internal:8443/team/service.git",
			want: "https://git.internal:8443/team/service",
			ok:   true,
		},
		{
			name: "file scheme rejected",
			raw:  "file:///x",
			ok:   false,
		},
		{
			name: "empty rejected",
			raw:  "",
			ok:   false,
		},
		{
			name: "relative path rejected",
			raw:  "/owner/repo",
			ok:   false,
		},
		{
			name: "schemeless rejected",
			raw:  "github.com/owner/repo",
			ok:   false,
		},
		{
			name: "control char newline rejected",
			raw:  "https://github.com/a/b\n",
			ok:   false,
		},
		{
			name: "control char null rejected",
			raw:  "https://github.com/a/\x00b",
			ok:   false,
		},
		{
			name: "ansi escape rejected",
			raw:  "https://github.com/a/\x1b[31mb",
			ok:   false,
		},
		{
			name: "encoded control char rejected",
			raw:  "https://github.com/a/%0ab",
			ok:   false,
		},
		{
			name: "path traversal rejected",
			raw:  "https://github.com/a/../b",
			ok:   false,
		},
		{
			name: "encoded path traversal rejected",
			raw:  "https://github.com/a/%2e%2e/b",
			ok:   false,
		},
		{
			name: "mailto not mistaken for scp",
			raw:  "mailto:git@github.com:a/b",
			ok:   false,
		},
		{
			name: "javascript scheme rejected",
			raw:  "javascript:alert(1)",
			ok:   false,
		},
		{
			name: "no path rejected",
			raw:  "https://github.com/",
			ok:   false,
		},
		{
			name: "only .git path rejected",
			raw:  "https://github.com/.git",
			ok:   false,
		},
		{
			name: "over 512 bytes rejected",
			raw:  "https://github.com/acme/" + strings.Repeat("a", 500),
			ok:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizeRepositoryURL(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Errorf("NormalizeRepositoryURL(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestBrowseURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{"github display", "https://github.com/Acme/API", "https://github.com/Acme/API", true},
		{"github scp", "git@github.com:Acme/API.git", "https://github.com/Acme/API", true},
		{"gitlab ssh with subgroup", "ssh://git@gitlab.com:22/g/sub/r.git", "https://gitlab.com/g/sub/r", true},
		{"bitbucket scp", "git@bitbucket.org:Team/Service.git", "https://bitbucket.org/Team/Service", true},
		{"azure devops not browsable", "https://dev.azure.com/o/p/_git/r", "", false},
		{"self-hosted not browsable", "https://git.internal/o/r", "", false},
		{"github lookalike rejected", "https://github.com.evil.com/o/r", "", false},
		{"github non-default port rejected", "https://github.com:8443/o/r", "", false},
		{"github org only rejected", "https://github.com/Acme", "", false},
		{"github extra path segments rejected", "https://github.com/Acme/API/tree/main", "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BrowseURL(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Errorf("BrowseURL(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestCommitURL(t *testing.T) {
	sha40 := "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71"
	tests := []struct {
		name string
		repo string
		rev  string
		want string
		ok   bool
	}{
		{
			name: "github commit",
			repo: "https://github.com/skyhook-io/radar",
			rev:  sha40,
			want: "https://github.com/skyhook-io/radar/commit/" + sha40,
			ok:   true,
		},
		{
			name: "gitlab subgroup commit",
			repo: "ssh://git@gitlab.com:22/g/sub/r.git",
			rev:  "ABCDEF1",
			want: "https://gitlab.com/g/sub/r/-/commit/abcdef1",
			ok:   true,
		},
		{
			name: "bitbucket commit uses /commits/",
			repo: "git@bitbucket.org:team/repo.git",
			rev:  "3f2a1bc",
			want: "https://bitbucket.org/team/repo/commits/3f2a1bc",
			ok:   true,
		},
		{
			name: "azure devops unsupported",
			repo: "https://dev.azure.com/o/p/_git/r",
			rev:  "3f2a1bc",
			ok:   false,
		},
		{
			name: "invalid revision rejected",
			repo: "https://github.com/skyhook-io/radar",
			rev:  "v1.2.3",
			ok:   false,
		},
		{
			name: "dirty suffix rejected by CommitURL",
			repo: "https://github.com/skyhook-io/radar",
			rev:  sha40 + "-dirty",
			ok:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := CommitURL(tc.repo, tc.rev)
			if got != tc.want || ok != tc.ok {
				t.Errorf("CommitURL(%q, %q) = (%q, %v), want (%q, %v)", tc.repo, tc.rev, got, ok, tc.want, tc.ok)
			}
		})
	}
}
