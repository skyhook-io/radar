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

// launcherReasons are the statuses KubeVirt copies from the launcher Pod, with
// the category of the Pod's own issue.
var launcherReasons = map[string]issuesapi.Category{
	"ErrorUnschedulable": issuesapi.CategoryUnschedulable, "Unschedulable": issuesapi.CategoryUnschedulable,
	"ErrImagePull": issuesapi.CategoryImagePullFailed, "ImagePullBackOff": issuesapi.CategoryImagePullFailed, "InvalidImageName": issuesapi.CategoryImagePullFailed,
}

// foldKubeVirtLauncherPods leaves one row for a launcher Pod's failure that
// KubeVirt copies to the VMI and the VM: the Pod's, which has the diagnosis,
// told of the VM where it has one. A VMI has its VM's name.
func foldKubeVirtLauncherPods(in []Issue) []Issue {
	type failure struct {
		namespace, name string
		category        issuesapi.Category
	}
	ofLauncher := func(i Issue) failure {
		if i.Kind != "Pod" || i.Group != "" || i.Owner.Kind != kubevirtVMI || i.Owner.Group != kubevirt.Group {
			return failure{}
		}
		return failure{i.Namespace, i.Owner.Name, i.Category}
	}
	copied := func(i Issue) (failure, bool) {
		category := launcherReasons[i.Reason]
		return failure{i.Namespace, i.Name, category}, category != "" && i.Source == SourceCondition && isKubeVirtKind(i.Group, i.Kind)
	}
	launchers, vms := map[failure]bool{}, map[failure]bool{}
	for _, i := range in {
		if f := ofLauncher(i); f.name != "" {
			launchers[f] = true
		} else if f, ok := copied(i); ok && (i.Kind == kubevirtVM || i.Owner.Kind == kubevirtVM) {
			vms[f] = true
		}
	}
	if len(launchers) == 0 {
		return in
	}
	out := in[:0]
	for _, i := range in {
		if f, ok := copied(i); ok && launchers[f] {
			continue
		}
		if vms[ofLauncher(i)] {
			i.Owner.Kind = kubevirtVM
			enrichIdentity(&i)
		}
		out = append(out, i)
	}
	return out
}
