package helm

import (
	"fmt"

	"github.com/skyhook-io/radar/pkg/redaction"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/cli-runtime/pkg/resource"
)

// FailedDeletion is a resource that a successful upgrade or rollback dropped
// from the release but couldn't delete, or couldn't read to decide whether to.
// It can still be in the cluster, and since the new revision doesn't list it,
// neither repeating the change nor uninstalling removes it.
type FailedDeletion struct {
	ResourceRef
	// Error says why, for the caller only: it can name resources that other
	// users of this Radar may not see.
	Error string `json:"error"`
}

// droppedResourceDeleter deletes what an upgrade or rollback drops. Helm's own
// client only logs a deletion that fails.
type droppedResourceDeleter struct {
	*kube.Client
	failed []FailedDeletion
}

// recordFailedDeletions makes the operation about to run on cfg keep its failed
// deletions for failedDeletions. It goes after useReleaseTargetNamespace, which
// needs Helm's own client, and cfg must belong to this operation alone.
func recordFailedDeletions(cfg *action.Configuration) {
	if client, ok := cfg.KubeClient.(*kube.Client); ok {
		cfg.KubeClient = &droppedResourceDeleter{Client: client}
	}
}

// failedDeletions returns what the operation that ran on cfg couldn't delete.
// It is meaningful only when that operation succeeded: after a failed upgrade,
// the next one tries the deletions again.
func failedDeletions(cfg *action.Configuration) []FailedDeletion {
	if deleter, ok := cfg.KubeClient.(*droppedResourceDeleter); ok {
		return deleter.failed
	}
	return nil
}

// Update leaves creating and updating to Helm, then deletes the dropped
// resources as Helm does: in order, one at a time, except those already gone or
// marked to be kept.
func (d *droppedResourceDeleter) Update(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	result, err := d.Client.Update(original.Intersect(target), target, force)
	if err != nil {
		return result, err
	}
	for _, info := range original.Difference(target) {
		if err := info.Get(); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			d.fail(info, fmt.Errorf("couldn't read it before deleting it: %w", err))
			continue
		}
		if annotations, err := meta.NewAccessor().Annotations(info.Object); err == nil && annotations[kube.ResourcePolicyAnno] == kube.KeepPolicy {
			continue
		}
		deleted, errs := d.Delete(kube.ResourceList{info})
		if len(errs) > 0 {
			d.fail(info, errs[0])
			continue
		}
		result.Deleted = append(result.Deleted, deleted.Deleted...)
	}
	return result, nil
}

func (d *droppedResourceDeleter) fail(info *resource.Info, err error) {
	gvk := info.Mapping.GroupVersionKind
	d.failed = append(d.failed, FailedDeletion{
		ResourceRef: ResourceRef{Kind: gvk.Kind, APIVersion: gvk.GroupVersion().String(), Name: info.Name, Namespace: info.Namespace},
		Error:       redaction.RedactKnownSecrets(err.Error()),
	})
}

// operationDone is the answer to a change that succeeded, also as the last
// event of a stream.
func operationDone(key, value, message string, failed []FailedDeletion) map[string]any {
	done := map[string]any{key: value, "message": message}
	if len(failed) > 0 {
		done["message"] = fmt.Sprintf("%s, but Helm couldn't delete %d of the resources it dropped", message, len(failed))
		done["failedDeletions"] = failed
	}
	return done
}
