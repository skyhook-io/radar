package topology

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ControllerTeardown is what a GitOps controller deletes when its object is
// deleted. It is controller policy carried out through a finalizer, not
// garbage collection: force deletion strips the finalizer, and with it the
// teardown.
type ControllerTeardown struct {
	Destination string `json:"destination"`
	Controller  string `json:"controller"` // "Argo CD", "Flux", "Flux Operator" or "source-watcher"
	// Action is "prune" (managed resources are deleted) or "uninstall" (the
	// Helm release is uninstalled).
	Action string `json:"action"`
	// Resources are the managed resources Radar observes; the controller acts
	// on its own inventory, which can hold more, and skips resources that opt
	// out of deletion.
	Resources []ResourceRef    `json:"resources,omitempty"`
	Coverage  *MembersCoverage `json:"coverage,omitempty"`
	// Terminating means the object is already being deleted, so the
	// controller may already be tearing down and force delete can't stop it.
	Terminating bool `json:"terminating,omitempty"`
}

// The finalizers through which each controller tears down on deletion,
// matching gitops/insights' finalizer catalog: Argo CD's current key (with or
// without a /background or /foreground suffix) and its deprecated
// foreground-cascade key; Flux's shared key and its per-controller keys.
const argoResourcesFinalizer = "resources-finalizer.argocd.argoproj.io"

const fluxOperatorFinalizer = "fluxcd.controlplane.io/finalizer"

const sourceWatcherFinalizer = "source.extensions.fluxcd.io/finalizer"

var fluxArtifactGenerator = resourceid.GroupKind{Group: "source.extensions.fluxcd.io", Kind: "ArtifactGenerator"}

func isFluxTeardownFinalizer(f, action string) bool {
	if f == "finalizers.fluxcd.io" {
		return true
	}
	if action == "uninstall" {
		return f == "finalizers.helm.toolkit.fluxcd.io"
	}
	return f == "finalizers.kustomize.toolkit.fluxcd.io"
}

func isArgoTeardownFinalizer(f string) bool {
	switch f {
	case argoResourcesFinalizer,
		argoResourcesFinalizer + "/background",
		argoResourcesFinalizer + "/foreground",
		"foreground-cascade.argocd.argoproj.io":
		return true
	}
	return false
}

func tearsDown(obj *unstructured.Unstructured, controller, action string, propagation metav1.DeletionPropagation) bool {
	heldOpen := len(obj.GetFinalizers()) > 0 ||
		propagation == metav1.DeletePropagationForeground ||
		propagation == metav1.DeletePropagationOrphan
	switch controller {
	case "Argo CD":
		for _, f := range obj.GetFinalizers() {
			if isArgoTeardownFinalizer(f) {
				return true
			}
		}
		return false
	case "Flux Operator":
		// Flux Operator enters deletion reconciliation whenever
		// DeletionTimestamp is set, so any existing finalizer or a foreground/
		// orphan GC finalizer added on DELETE can hold the object in
		// Terminating and trigger pruning unless reconciliation is disabled or
		// nothing has been applied. deletion.go still flags foreign finalizers.
		entries, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "inventory", "entries")
		applied, _ := entries.([]any)
		return heldOpen && len(applied) > 0 && !gitops.FluxOperatorReconcileDisabled(obj)
	case "source-watcher":
		// It prunes whenever DeletionTimestamp is set, a paused generator too.
		return heldOpen && len(gitops.ArtifactGeneratorPruned(obj)) > 0
	case "Flux":
		// Both Flux controllers enter deletion reconciliation whenever
		// DeletionTimestamp is set (before checking for their own finalizer),
		// so any existing finalizer or a foreground/orphan GC finalizer added
		// on DELETE can trigger teardown unless suspended or configured to
		// orphan. deletion.go still flags any finalizer other than the
		// controller's own.
		if !heldOpen {
			return false
		}
		// Both controllers skip teardown for a suspended object and only
		// release the finalizer.
		suspended, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")
		if suspended {
			return false
		}
		if action == "uninstall" {
			return true
		}
		policy, _, _ := unstructured.NestedString(obj.Object, "spec", "deletionPolicy")
		switch policy {
		case "Delete", "WaitForTermination":
			return true
		case "Orphan":
			return false
		default: // MirrorPrune, the default, follows spec.prune.
			prune, _, _ := unstructured.NestedBool(obj.Object, "spec", "prune")
			return prune
		}
	}
	return false
}
