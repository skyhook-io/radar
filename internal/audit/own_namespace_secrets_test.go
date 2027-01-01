package audit

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

// A scan without a Secret lister read no Secrets anywhere.
func TestUnreadSecretsAreNotOnlyTheProtectedOnes(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestProtectedNamespace("", "radar"))
	scope := &ReadScope{SecretNamespaces: []string{"alpha"}}
	for name, tc := range map[string]struct {
		snapshot []*corev1.Secret
		want     bool
	}{
		"read, and there are none": {[]*corev1.Secret{}, true},
		"never read":               {nil, false},
	} {
		if got := onlyProtectedSecretsUnread(k8s.GetResourceCache(), scope, []string{"alpha", "radar"}, tc.snapshot); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
