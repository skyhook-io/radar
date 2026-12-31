package issues

import (
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/kubevirt"
)

const (
	kubevirtVM  = "VirtualMachine"
	kubevirtVMI = "VirtualMachineInstance"
)

func isKubeVirtKind(group, kind string) bool {
	return group == kubevirt.Group && (kind == kubevirtVM || kind == kubevirtVMI)
}

// KubeVirtIssues reports a VirtualMachine or VirtualMachineInstance that should
// be running and isn't, or whose guest isn't ready. The generic condition pass
// must not run on either: Ready is False on every VM that is stopped on purpose.
func KubeVirtIssues(gvr schema.GroupVersionResource, u *unstructured.Unstructured) []Issue {
	status := kubevirt.VirtualMachine
	if u.GetKind() == kubevirtVMI {
		status = kubevirt.VirtualMachineInstance
	}
	s := status(u)
	if !s.Failing() {
		return nil
	}
	severity := SeverityWarning
	if s.Level == health.LevelUnhealthy {
		severity = SeverityCritical
	}
	iss := newConditionIssue(gvr, u.GetKind(), u.GetNamespace(), u.GetName(), severity, s.Reason, s.Message,
		s.Since, !s.Since.IsZero(), "", u.GetCreationTimestamp().Time)
	// A VM and its VMI report the same failure; as the VM's member, the VMI's
	// row folds into the VM's.
	if owner := metav1.GetControllerOf(u); u.GetKind() == kubevirtVMI && owner != nil && owner.Kind == kubevirtVM && strings.HasPrefix(owner.APIVersion, kubevirt.Group+"/") {
		iss.Owner = Ref{Group: kubevirt.Group, Kind: kubevirtVM, Namespace: u.GetNamespace(), Name: owner.Name}
		enrichIdentity(&iss)
	}
	return []Issue{iss}
}

// launcherReasons are the statuses KubeVirt copies from the launcher Pod.
var launcherReasons = map[string]bool{
	"ErrorUnschedulable": true, "Unschedulable": true,
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
}

// foldKubeVirtLauncherPods leaves one row for a launcher Pod's failure that
// KubeVirt copies to the VMI and the VM: the Pod's, which has the diagnosis,
// told of the VM where it has one. A VMI has its VM's name.
func foldKubeVirtLauncherPods(in []Issue) []Issue {
	launcherFailure := func(i Issue) bool {
		return i.Kind == "Pod" && i.Group == "" && i.Owner.Kind == kubevirtVMI && i.Owner.Group == kubevirt.Group &&
			(i.Category == issuesapi.CategoryUnschedulable || i.Category == issuesapi.CategoryImagePullFailed)
	}
	copied := func(i Issue) bool {
		return i.Source == SourceCondition && isKubeVirtKind(i.Group, i.Kind) && launcherReasons[i.Reason]
	}
	pods, vms := map[string]bool{}, map[string]bool{}
	for _, i := range in {
		if launcherFailure(i) {
			pods[i.Namespace+"/"+i.Owner.Name] = true
		} else if copied(i) && i.Kind == kubevirtVM {
			vms[i.Namespace+"/"+i.Name] = true
		}
	}
	if len(pods) == 0 {
		return in
	}
	out := in[:0]
	for _, i := range in {
		if copied(i) && pods[i.Namespace+"/"+i.Name] {
			continue
		}
		if launcherFailure(i) && vms[i.Namespace+"/"+i.Owner.Name] {
			i.Owner.Kind = kubevirtVM
			enrichIdentity(&i)
		}
		out = append(out, i)
	}
	return out
}
