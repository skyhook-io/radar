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
// Synced message, which joins distinct errors with "; " and ends each with the
// keys it applies to. Controllers before v0.9.2 stop at the first failing key
// and don't name it, so their message doesn't match.
var sealedSecretDecryptError = regexp.MustCompile(`(?:^|; )no key could decrypt secret \(([-._a-zA-Z0-9]+(?:, [-._a-zA-Z0-9]+)*)\)(?:; |$)`)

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

	mismatch, sealWith := sealedSecretScope(u)
	target, were := names, "It was"
	if len(failed) > 1 {
		target, were = "those keys", "They were"
	}
	failing := fmt.Sprintf("decrypt %d of %d keys: %s", len(failed), len(encrypted), names)
	all := len(failed) == len(encrypted)
	switch {
	case all && len(encrypted) == 1:
		failing = "decrypt the only key, " + names
	case all:
		failing = fmt.Sprintf("decrypt any of the %d keys: %s", len(encrypted), names)
	}
	sealed := fmt.Sprintf("%s likely sealed with a different %s, or for another cluster", were, mismatch)
	cause := fmt.Sprintf("The controller can't %s. %s. The controller may also have lost an older sealing key.", failing, sealed)
	action := fmt.Sprintf("Re-seal %s with %s, using the controller's current certificate.", target, sealWith)
	if all {
		cause = fmt.Sprintf("The controller can't %s. %s, or the controller no longer has the sealing key.", failing, sealed)
		action += " If the controller lost its sealing key and you have a backup, restore it and restart the controller instead."
	}
	cause += " Nothing in the Secret updates until this is fixed; if the Secret already exists, it keeps its old values."
	if match[0] != message {
		cause += " The controller reported another error too; see its full message."
	}

	iss.RawMessage = message
	iss.Message, iss.MessageSource = fmt.Sprintf("Can't %s. Nothing in the Secret updates until this is fixed.", failing), issuesapi.MessageSourceRadar
	iss.Cause = cause
	iss.Action = action + " Before merging, check the file with kubeseal --validate."
}

// sealedSecretScope words the scope the controller decrypts with, which it
// takes from the SealedSecret's own annotations and not the template's:
// mismatch is what may differ from when a value was sealed, sealWith what to
// seal it with. A wider scope ties the value to less.
func sealedSecretScope(u *unstructured.Unstructured) (mismatch, sealWith string) {
	annotations := u.GetAnnotations()
	switch {
	case annotations["sealedsecrets.bitnami.com/cluster-wide"] == "true":
		return "scope", "this SealedSecret's scope (cluster-wide)"
	case annotations["sealedsecrets.bitnami.com/namespace-wide"] == "true":
		return "scope or namespace", "this SealedSecret's scope (namespace-wide) and namespace"
	}
	return "scope, name or namespace", "this SealedSecret's scope (strict), name and namespace"
}
