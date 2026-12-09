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
	for _, d := range devices {
		part := fmt.Sprintf("Container %s: %s device %s is Unhealthy", d.Container, d.Resource, d.ResourceID)
		if d.Message != "" {
			part += " (" + d.Message + ")"
		}
		parts = append(parts, part)
	}
	// The open Issue shows the cause in place of the message, so the cause
	// carries the device facts.
	message := strings.Join(parts, ". ") + "."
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
		Action:            "Recreate the Pod so it gets healthy devices, and check the node's device plugin or DRA driver and any GPU health monitor.",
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
