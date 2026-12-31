package k8s

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/kubevirt"
)

const kubevirtUnpausedGate corev1.PodConditionType = "kubevirt.io/virtual-machine-unpaused"

var kubevirtVMIGVR = schema.GroupVersionResource{Group: kubevirt.Group, Version: "v1", Resource: "virtualmachineinstances"}

// expectPausedGuest marks the readiness-gate finding of a launcher Pod as
// expected while its guest is paused on purpose and no other gate is closed: KubeVirt holds the gate closed
// for as long as the pause lasts. The Pod itself doesn't say why it is closed.
func expectPausedGuest(cache *ResourceCache, pod *corev1.Pod, d *Detection) {
	if d.Reason != readinessGatesNotReadyReason || d.OwnerGroup != kubevirt.Group || d.OwnerKind != "VirtualMachineInstance" {
		return
	}
	for _, gate := range pod.Spec.ReadinessGates {
		if gate.ConditionType != kubevirtUnpausedGate && !slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == gate.ConditionType && c.Status == corev1.ConditionTrue
		}) {
			return
		}
	}
	dynamic := cache.connection().DynamicResourceCache()
	if dynamic == nil {
		return
	}
	vmi, err := dynamic.GetWatched(kubevirtVMIGVR, d.Namespace, d.OwnerName)
	if err != nil {
		return
	}
	if s := kubevirt.VirtualMachineInstance(vmi); s.Text != "Paused" || s.Level != health.LevelNeutral {
		return
	}
	d.ExpectedWhenVerified = true
	d.RequiredReads = []issuesapi.EvidenceRead{{Group: kubevirt.Group, Resource: kubevirtVMIGVR.Resource, Namespace: d.Namespace, Verb: "list", Exact: true}}
	d.Degraded = &issuesapi.DegradedFinding{Message: d.Message, Cause: d.Cause, Action: d.Action, KeepSubjectOnset: true}
}
