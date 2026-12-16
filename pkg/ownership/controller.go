package ownership

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// HasControllerOwner reports whether the dependent's controller reference
// matches the owner's UID, name, kind, and API group. Versions may differ as
// objects live through API upgrades. Both objects must be in the same scope.
func HasControllerOwner(dependent, owner *unstructured.Unstructured) bool {
	if dependent == nil || owner == nil {
		return false
	}
	ref := metav1.GetControllerOfNoCopy(dependent)
	if ref == nil || owner.GetUID() == "" || ref.UID != owner.GetUID() ||
		ref.Name != owner.GetName() || ref.Kind != owner.GetKind() {
		return false
	}
	refGV, refErr := schema.ParseGroupVersion(ref.APIVersion)
	ownerGV, ownerErr := schema.ParseGroupVersion(owner.GetAPIVersion())
	return refErr == nil && ownerErr == nil && refGV.Version != "" &&
		ownerGV.Version != "" && refGV.Group == ownerGV.Group
}
