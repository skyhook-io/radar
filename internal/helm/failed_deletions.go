package helm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/skyhook-io/radar/pkg/redaction"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/resource"
)

// FailedDeletion is a resource that a successful upgrade or rollback dropped
// from the release but Helm didn't delete, other than one it keeps on purpose.
// It can still be in the cluster, and since the new revision doesn't list it,
// neither repeating the change nor uninstalling removes it.
type FailedDeletion struct {
	ResourceRef
	// Error says why, for the caller only: it can name resources that other
	// users of this Radar may not see.
	Error string `json:"error"`
}

// deletionChecker is Helm's client, which only logs a deletion that fails, plus
// a check of what Helm left behind. It never deletes anything itself.
type deletionChecker struct {
	*kube.Client
	failed []FailedDeletion
}

// recordFailedDeletions makes the operation about to run on cfg keep its failed
// deletions for failedDeletions. It goes after useReleaseTargetNamespace, which
// needs Helm's own client, and cfg must belong to this operation alone.
func recordFailedDeletions(cfg *action.Configuration) {
	if client, ok := cfg.KubeClient.(*kube.Client); ok {
		cfg.KubeClient = &deletionChecker{Client: client}
	}
}

// failedDeletions returns what the operation that ran on cfg didn't delete.
// It is meaningful only when that operation succeeded: after a failed upgrade,
// the next one tries the deletions again.
func failedDeletions(cfg *action.Configuration) []FailedDeletion {
	if checker, ok := cfg.KubeClient.(*deletionChecker); ok {
		return checker.failed
	}
	return nil
}

func (c *deletionChecker) Update(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	result, err := c.Client.Update(original, target, force)
	if err != nil {
		return result, err
	}
	for _, info := range original.Difference(target).Difference(result.Deleted) {
		if err := whyNotDeleted(info); err != nil {
			gvk := info.Mapping.GroupVersionKind
			c.failed = append(c.failed, FailedDeletion{
				ResourceRef: ResourceRef{Kind: gvk.Kind, APIVersion: gvk.GroupVersion().String(), Name: info.Name, Namespace: info.Namespace},
				Error:       redaction.RedactKnownSecrets(err.Error()),
			})
		}
	}
	return result, nil
}

// whyNotDeleted returns nil for a resource that is gone, going, or kept by Helm
// on purpose. Helm doesn't return the error it got, so a dry run asks again.
func whyNotDeleted(info *resource.Info) error {
	if err := info.Get(); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("couldn't check whether it was removed or kept on purpose: %w", err)
	}
	if live, err := meta.Accessor(info.Object); err == nil && (live.GetDeletionTimestamp() != nil || live.GetAnnotations()[kube.ResourcePolicyAnno] == kube.KeepPolicy) {
		return nil
	}
	policy := metav1.DeletePropagationBackground
	_, err := resource.NewHelper(info.Client, info.Mapping).DeleteWithOptions(info.Namespace, info.Name,
		&metav1.DeleteOptions{PropagationPolicy: &policy, DryRun: []string{metav1.DryRunAll}})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	// Such a webhook hides the real reason; Kubernetes gives this refusal no type.
	case err == nil, strings.Contains(err.Error(), "does not support dry run"):
		return errors.New("reason unknown")
	}
	return err
}

// operationDone is the answer to a change that succeeded, also as the last
// event of a stream.
func operationDone(key, value, message string, failed []FailedDeletion) map[string]any {
	done := map[string]any{key: value, "message": message}
	if len(failed) > 0 {
		done["message"] = fmt.Sprintf("%s, but Helm didn't delete %d of the resources it dropped", message, len(failed))
		done["failedDeletions"] = failed
	}
	return done
}
