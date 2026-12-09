package k8s

import (
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/timeutil"
)

// PodDeviceUnhealthyReason is the reason of a Pod whose kubelet reports an
// allocated device Unhealthy.
const PodDeviceUnhealthyReason = "DeviceUnhealthy"

func podDeviceProblem(cache *ResourceCache, pod *corev1.Pod, now time.Time) (Detection, bool) {
	devices := health.UnhealthyPodDevices(pod)
	if len(devices) == 0 {
		return Detection{}, false
	}
	parts := make([]string, 0, len(devices))
	var pluginDevice, draDevice bool
	for _, d := range devices {
		if strings.HasPrefix(d.Resource, "claim:") {
			draDevice = true
		} else {
			pluginDevice = true
		}
		part := fmt.Sprintf("Container %s: %s device %s is Unhealthy", d.Container, d.Resource, d.ResourceID)
		if d.Message != "" {
			part += " (" + d.Message + ")"
		}
		parts = append(parts, part)
	}
	// The open Issue shows the cause in place of the message, so the cause
	// carries the device facts.
	message := strings.Join(parts, ". ") + "."
	// The kubelet withholds an Unhealthy device-plugin device from the node's
	// allocatable, so a new Pod gets another one. The DRA allocator does not
	// read device health: only a device taint keeps it from allocating the same
	// device again, and a claim still reserved by another Pod keeps it anyway.
	var actions []string
	if pluginDevice {
		actions = append(actions, "Recreate the Pod so it gets healthy devices, and check the node's device plugin and any GPU health monitor.")
	}
	if draDevice {
		actions = append(actions, "Check the ResourceClaim, the node's DRA driver and any GPU health monitor. Recreating the Pod can get the same device back unless the device is tainted, and a claim other Pods share keeps its device.")
	}
	ownerGroup, ownerKind, ownerName := podOwnerKindName(cache, pod)
	age := now.Sub(pod.CreationTimestamp.Time)
	det := Detection{
		Kind:              "Pod",
		Namespace:         pod.Namespace,
		Name:              pod.Name,
		Severity:          "critical",
		Reason:            PodDeviceUnhealthyReason,
		Message:           message,
		MessageSource:     issuesapi.MessageSourceRadar,
		Cause:             message + " The kubelet reports this from the node's device plugin or DRA driver.",
		Action:            strings.Join(actions, " "),
		DeviceNode:        pod.Spec.NodeName,
		Age:               timeutil.FormatAgeShort(age),
		AgeSeconds:        int64(age.Seconds()),
		ResourceCreatedAt: pod.CreationTimestamp.Time,
		OwnerGroup:        ownerGroup,
		OwnerKind:         ownerKind,
		OwnerName:         ownerName,
	}
	// The status records no transition time for device health.
	setDetectionOnset(&det, now, time.Time{})
	return det, true
}
