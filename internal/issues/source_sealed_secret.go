package issues

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const sealedSecretGroup = "bitnami.com"

// sealedSecretDecryptError matches the decrypt failure in the controller's
// Synced message, which ends each distinct error with the keys it applies to
// and joins them with "; " before v0.25.0 and a newline since. The deprecated
// spec.data has no keys to name, so its message doesn't match.
var sealedSecretDecryptError = regexp.MustCompile(`(?:^|; |\n)no key could decrypt secret \(([-._a-zA-Z0-9]+(?:, [-._a-zA-Z0-9]+)*)\)(?:; |\n|$)`)

// maxNamedSealedKeys bounds the key names in the explanation; the controller's
// own message, kept on the issue, lists them all.
const maxNamedSealedKeys = 5

// explainSealedSecretDecrypt puts Radar's reading of a failed decrypt on a
// SealedSecret's issue and keeps the controller's message as the raw one. It is
// the only reading of that failure: every surface shows this issue. An issue
// whose message doesn't name keys of the current spec is left as it is.
func explainSealedSecretDecrypt(iss *Issue, u *unstructured.Unstructured) {
	message := iss.Message
	match := sealedSecretDecryptError.FindStringSubmatch(message)
	if match == nil {
		return
	}
	failed := strings.Split(match[1], ", ")
	slices.Sort(failed)
	failed = slices.Compact(failed)
	raw, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "encryptedData")
	encrypted, _ := raw.(map[string]any)
	for _, key := range failed {
		if _, known := encrypted[key]; !known {
			return
		}
	}

	names := strings.Join(failed, ", ")
	if extra := len(failed) - maxNamedSealedKeys; extra > 0 {
		names = fmt.Sprintf("%s and %d more", strings.Join(failed[:maxNamedSealedKeys], ", "), extra)
	}
	scope, mismatch := sealedSecretScope(u)
	failing := fmt.Sprintf("decrypt %d of %d keys: %s.", len(failed), len(encrypted), names)
	target, next := "the failing keys", ""
	if len(failed) == len(encrypted) {
		failing = fmt.Sprintf("decrypt any of the %d keys: %s.", len(encrypted), names)
		target = "every key"
		next = " If the controller lost its sealing key, restore the key from a backup and restart the controller instead."
	}
	if len(failed) == 1 {
		target = names
		if len(encrypted) == 1 {
			failing = fmt.Sprintf("decrypt the only key, %s.", names)
		}
	}
	if match[0] != message {
		// The other error may be about other keys, so a count would mislead.
		failing = fmt.Sprintf("decrypt %s. It reported another error too.", names)
		next += " Fix the other reported error too."
	}

	iss.RawMessage = message
	// Past tense: after a restart the controller can keep an older message that
	// names other keys, because it rewrites it only when Synced or the spec changes.
	iss.Message, iss.MessageSource = fmt.Sprintf("The controller couldn't %s The Secret isn't created or updated.", failing), issuesapi.MessageSourceRadar
	iss.Cause = fmt.Sprintf("The controller couldn't %s Likely causes: sealed with a different %s; sealed for another cluster or controller; or sealed with a key the controller no longer has. The Secret isn't created or updated until this is fixed; if it already exists, it keeps its old values. Correcting only the scope annotation may not make the controller try again; a restart does.", failing, mismatch)
	// "Intended", because the annotation itself may be the mistake: re-sealing to
	// match one that is too wide makes the value usable in more places.
	iss.Action = fmt.Sprintf("Re-seal %s into this SealedSecret from plaintext, with its intended scope (currently %s) and the controller's current certificate, then check it with kubeseal --validate.%s", target, scope, next)
}

// sealedSecretScope returns the scope the controller decrypts with, which it
// takes from the SealedSecret's own annotations and not the template's, and
// what may differ from when a value was sealed. A wider scope ties it to less.
func sealedSecretScope(u *unstructured.Unstructured) (scope, mismatch string) {
	annotations := u.GetAnnotations()
	switch {
	case annotations["sealedsecrets.bitnami.com/cluster-wide"] == "true":
		return "cluster-wide", "scope"
	case annotations["sealedsecrets.bitnami.com/namespace-wide"] == "true":
		return "namespace-wide", "scope or namespace"
	}
	return "strict", "scope, name or namespace"
}
