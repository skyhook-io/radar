package k8s

import (
	"testing"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func TestInvalidateCapabilitiesCacheClearsUserCaches(t *testing.T) {
	conn := &Connection{}

	const username = "alice"
	namespaceKey := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: username}, "default")
	conn.permissions().userCapabilitiesCache.Store(username, &userCapEntry{})
	conn.permissions().userNamespaceCapabilitiesCache.Store(namespaceKey, &userNSCapEntry{})

	conn.ResetPermissions()

	if _, ok := conn.permissions().userCapabilitiesCache.Load(username); ok {
		t.Error("user capabilities cache was not cleared")
	}
	if _, ok := conn.permissions().userNamespaceCapabilitiesCache.Load(namespaceKey); ok {
		t.Error("user namespace capabilities cache was not cleared")
	}
}

func TestUserNamespaceCapabilitiesCacheKeyIncludesGroups(t *testing.T) {
	withGroup := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice", Groups: []string{"radar:idp:payments"}}, "payments")
	withoutGroup := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice"}, "payments")
	if withGroup == withoutGroup {
		t.Fatal("a user who lost a group must not reuse the verdict cached for the old group set")
	}
	reordered := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice", Groups: []string{"b", "a"}}, "payments")
	sorted := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice", Groups: []string{"a", "b"}}, "payments")
	member := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice", HubGroups: []string{"radar:member"}}, "payments")
	owner := userNamespaceCapabilitiesCacheKey(&pkgauth.User{Username: "alice", HubGroups: []string{"radar:owner"}}, "payments")
	if member == owner {
		t.Error("a member and an owner on one Kubernetes identity share a verdict")
	}
	if reordered != sorted {
		t.Error("group order must not split the cache")
	}
}
