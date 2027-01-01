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
	target := names
	if extra := len(failed) - maxNamedSealedKeys; extra > 0 {
		names = fmt.Sprintf("%s and %d more", strings.Join(failed[:maxNamedSealedKeys], ", "), extra)
		target = "the failing keys"
	}
	scope, mismatch, sealFor := sealedSecretScope(u)
	failing := fmt.Sprintf("decrypt %d of %d keys: %s", len(failed), len(encrypted), names)
	lostKey, next := "an older sealing key", ""
	if len(failed) == len(encrypted) {
		lostKey = "the sealing key"
		next = " If the controller lost its sealing key and you have a backup, restore it and restart the controller instead."
		if len(encrypted) == 1 {
			failing = "decrypt the only key, " + names
		} else {
			failing = fmt.Sprintf("decrypt any of the %d keys: %s", len(encrypted), names)
			target = "every key"
		}
	}
	failing += "."
	if match[0] != message {
		// The other error may be about other keys, so a count would mislead.
		failing = "decrypt " + names + ". It reported another error too."
		next += " Fix the other error in the controller's message as well."
	}

	iss.RawMessage = message
	iss.Message, iss.MessageSource = fmt.Sprintf("The controller can't %s Nothing in the Secret updates.", failing), issuesapi.MessageSourceRadar
	iss.Cause = fmt.Sprintf("The controller can't %s Likely causes: sealed with a different %s; sealed for another cluster; or %s is gone from the controller. Nothing in the Secret updates until this is fixed; if the Secret already exists, it keeps its old values.", failing, mismatch, lostKey)
	iss.Action = fmt.Sprintf("Re-seal %s with this SealedSecret's scope (%s)%s, using the controller's current certificate.%s Before merging, check the final manifest with kubeseal --validate against this controller.", target, scope, sealFor, next)
}

// sealedSecretScope returns the scope the controller decrypts with, which it
// takes from the SealedSecret's own annotations and not the template's, with
// what may differ from when a value was sealed and how to seal it again. A wider
// scope ties the value to less, so one set by mistake shouldn't be followed.
func sealedSecretScope(u *unstructured.Unstructured) (scope, mismatch, sealFor string) {
	annotations := u.GetAnnotations()
	switch {
	case annotations["sealedsecrets.bitnami.com/cluster-wide"] == "true":
		return "cluster-wide", "scope", ", if that is the scope you want"
	case annotations["sealedsecrets.bitnami.com/namespace-wide"] == "true":
		return "namespace-wide", "scope or namespace", " and namespace, if that is the scope you want"
	}
	return "strict", "scope, name or namespace", ", name and namespace"
}
