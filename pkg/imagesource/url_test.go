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
			name: "azure devops percent-encoded space in project name accepted",
			raw:  "https://dev.azure.com/org/My%20Project/_git/repo",
			want: "https://dev.azure.com/org/My%20Project/_git/repo",
			ok:   true,
		},
		{
			name: "azure devops raw space rejected",
			raw:  "https://dev.azure.com/org/My Project/_git/repo",
			ok:   false,
		},
		{
			name: "http and uppercase host normalized keeping http scheme",
			raw:  "HTTP://GITHUB.COM:80/Org/Repo/",
			want: "http://github.com/Org/Repo",
			ok:   true,
		},
		{
			name: "http with non-default port preserved",
			raw:  "http://host:8080/a/b",
			want: "http://host:8080/a/b",
			ok:   true,
		},
		{
			name: "git scheme normalized on public forge",
			raw:  "git://github.com:9418/org/repo.git/",
			want: "https://github.com/org/repo",
			ok:   true,
		},
		{
			name: "non-public scp keeps ssh display form",
			raw:  "git@git.internal:team/service.git",
			want: "ssh://git.internal/team/service",
			ok:   true,
		},
		{
			name: "non-public ssh drops default port 22 and keeps ssh scheme",
			raw:  "ssh://git@git.internal:22/team/service.git",
			want: "ssh://git.internal/team/service",
			ok:   true,
		},
		{
			name: "non-public ssh preserves custom port",
			raw:  "ssh://git@git.internal:2222/team/service.git",
			want: "ssh://git.internal:2222/team/service",
			ok:   true,
		},
		{
			name: "scp with angle brackets is percent-escaped",
			raw:  "git@github.com:acme/repo<script>",
			want: "https://github.com/acme/repo%3Cscript%3E",
			ok:   true,
		},
		{
			name: "scp encoded newline rejected",
			raw:  "git@github.com:acme/%0aevil",
			ok:   false,
		},
		{
			name: "scp encoded path traversal rejected",
			raw:  "git@github.com:acme/%2e%2e/other",
			ok:   false,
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
		{
			name: "token with slash and underscore before @ rejected",
			raw:  "https://ghp_secret123/leaked@github.com/acme/api",
			ok:   false,
		},
		{
			name: "token without underscore before a slash rejected",
			raw:  "https://tokenpart/rest@git.example.com/acme/api",
			ok:   false,
		},
		{
			name: "single-label host keeps its default port so it normalizes the same twice",
			raw:  "https://gitlab:443/acme/api",
			want: "https://gitlab:443/acme/api",
			ok:   true,
		},
		{
			name: "single-label host with a port accepted",
			raw:  "https://gitlab:8443/acme/api",
			want: "https://gitlab:8443/acme/api",
			ok:   true,
		},
		{
			name: "html angle brackets in host rejected",
			raw:  "https://<script>.corp/x",
			ok:   false,
		},
		{
			name: "double quote in host rejected",
			raw:  `https://foo"bar.corp/x`,
			ok:   false,
		},
		{
			name: "underscore in host rejected",
			raw:  "https://git_internal.corp/acme/api",
			ok:   false,
		},
		{
			name: "ipv6 zone rejected",
			raw:  "https://[fe80::1%25eth0]/acme/api",
			ok:   false,
		},
		{
			name: "ipv4 literal host accepted",
			raw:  "https://10.0.0.5:8443/acme/api",
			want: "https://10.0.0.5:8443/acme/api",
			ok:   true,
		},
		{
			name: "ipv6 literal host accepted",
			raw:  "https://[2001:db8::1]/acme/api",
			want: "https://[2001:db8::1]/acme/api",
			ok:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizeRepositoryURL(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Errorf("NormalizeRepositoryURL(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
			if ok {
				again, ok2 := NormalizeRepositoryURL(got)
				if !ok2 || again != got {
					t.Errorf("NormalizeRepositoryURL not idempotent for %q: second pass = (%q, %v)", got, again, ok2)
				}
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
		{"github http upgraded to https browse", "http://github.com/Acme/API", "https://github.com/Acme/API", true},
		{"github scp", "git@github.com:Acme/API.git", "https://github.com/Acme/API", true},
		{"gitlab ssh with subgroup", "ssh://git@gitlab.com:22/g/sub/r.git", "https://gitlab.com/g/sub/r", true},
		{"bitbucket scp", "git@bitbucket.org:Team/Service.git", "https://bitbucket.org/Team/Service", true},
		{"azure devops not browsable", "https://dev.azure.com/o/p/_git/r", "", false},
		{"self-hosted not browsable", "https://git.internal/o/r", "", false},
		{"self-hosted scp not browsable", "git@git.internal:o/r.git", "", false},
		{"self-hosted ssh not browsable", "ssh://git@git.internal/o/r.git", "", false},
		{"github lookalike rejected", "https://github.com.evil.com/o/r", "", false},
		{"github non-default port rejected", "https://github.com:8443/o/r", "", false},
		{"github org only rejected", "https://github.com/Acme", "", false},
		{"github extra path segments rejected", "https://github.com/Acme/API/tree/main", "", false},
		{"gitlab tree url with dash segment rejected", "https://gitlab.com/org/repo/-/tree/main/svc", "", false},
		{"gitlab subgroup blob url with dash segment rejected", "https://gitlab.com/org/sub/repo/-/blob/main/README.md", "", false},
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
		{
			name: "gitlab tree path with dash segment rejected by CommitURL",
			repo: "https://gitlab.com/org/repo/-/tree/main",
			rev:  sha40,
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

func TestRepoOwnerMatchesImageRefAcceptsShortRegistryWithPort(t *testing.T) {
	repo, ok := NormalizeRepositoryURL("https://github.com/acme/api")
	if !ok {
		t.Fatal("normalize failed")
	}
	if !repoOwnerMatchesImageRef(repo, "registry:5000/acme/api:v1") {
		t.Fatal("registry:5000/acme/api should match github.com/acme/api by owner and name")
	}
	if repoOwnerMatchesImageRef(repo, "registry:5000/acme/base:v1") {
		t.Fatal("a different image name must not match")
	}
}
