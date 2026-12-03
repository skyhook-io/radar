package cnpg

import (
	"fmt"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

// A Secret metadata read refused by the Secret collection setting reads as
// unavailable for that reason, not as the caller being denied or a failure.
func TestCNPGHASecretMetadataRefusedByPolicyIsUnavailable(t *testing.T) {
	err := fmt.Errorf("Get \"https://api/api/v1/namespaces/db/secrets/tls\": %w", k8s.ErrSecretCollectionDisabled)
	got := cnpgHAReadError(err, auth.Grant{Verb: "get", Resource: "secrets"}, "db")
	if got.State != cnpgHAStateUnavailable || got.Reason != k8s.SecretCollectionDisabledMessage {
		t.Fatalf("read source = %+v, want unavailable with the policy sentence", got)
	}
}
