package mcp

import (
	"context"
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/imageid"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

// evaluateWaitImage is the rollout condition for one expected image: the pod
// template must name it, and that template's rollout must be complete. Until
// the template names it, status and pods describe the previous version, so
// neither its success nor its problems count.
func evaluateWaitImage(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, obj *unstructured.Unstructured, image string, s waitObjectState) (waitObjectState, error) {
	argo := gvr.Group == "argoproj.io"
	if argo {
		// The referenced object can be recreated with a lower generation, so the
		// Rollout's counters can't show which template its status describes.
		if _, _, ok := rollouts.WorkloadRef(obj); ok {
			return s, fmt.Errorf("image can't be confirmed on Rollout %s, which takes its pod template from workloadRef; wait without image, then check what runs with get_resource", obj.GetName())
		}
	}
	before := s
	s, err := evaluateWaitObject(ctx, dyn, gvr, obj, "rollout", rolloutStatus, nil, s)
	if err != nil || obj.GetDeletionTimestamp() != nil {
		return s, err
	}
	hold := func(state, observed, next string) (waitObjectState, error) {
		held := before
		held.state, held.Observed, held.next, held.skipBlockers = state, observed, next, true
		return held, nil
	}

	images := waitTemplateImages(obj)
	named, tagOnly, digestOnly := false, false, false
	for _, declared := range images {
		named = named || imageid.SatisfiesImage(declared, image)
		tagOnly = tagOnly || strings.Contains(image, "@") && !strings.Contains(declared, "@") && imageid.SameRepository(declared, image)
		name, _, pinned := strings.Cut(declared, "@")
		digestOnly = digestOnly || pinned && !strings.Contains(path.Base(name), ":") && !strings.Contains(image, "@") && imageid.SameRepository(declared, image)
	}
	if !named {
		next := "the image hasn't reached the workload: call wait_for again while it is being delivered, or check the CI or GitOps sync and that image is the full reference"
		switch {
		case tagOnly:
			next = "the pod template names this repository by tag, which can't confirm a digest; pass the tag instead"
		case digestOnly:
			next = "the pod template names this repository only by digest, which can't confirm a tag; pass the digest instead (repo@sha256:...)"
		}
		return hold("", "pod template still names "+strings.Join(images, ", "), next)
	}

	observed, present := waitGeneration(obj)
	if argo && !present {
		if _, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "observedGeneration"); found {
			return s, fmt.Errorf("image can't be confirmed on Rollout %s: its controller doesn't report the generation it observed; wait without image, then check what runs with get_resource", obj.GetName())
		}
		return hold("", "waiting for the rollout controller to observe the new spec", "")
	}
	if !present || observed < obj.GetGeneration() {
		return s, nil
	}

	// Argo keeps reporting the previous version as Healthy when it can't create
	// the new one; only its conditions show the failure.
	if argo && s.state == "" {
		if activity := health.WorkloadRollout(obj); activity.Phase == health.RolloutStalled {
			return hold("blocked", "rollout stalled: "+activity.Detail, waitDiagnoseNext(obj))
		}
	}

	if paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); paused && !argo {
		// A paused controller creates no ReplicaSet for the new template, so the
		// current revision's pods may still be the previous version's. Once every
		// replica is updated the pause holds nothing back.
		updated := nestedInt64Default(obj, 0, "status", "updatedReplicas")
		if !s.Met && (updated < nestedInt64Default(obj, 1, "spec", "replicas") || nestedInt64Default(obj, 0, "status", "replicas") > updated) {
			return hold("blocked", "the deployment is paused, so the image isn't rolling out", "resume the deployment to roll the image out")
		}
	}
	if !s.Met {
		return s, nil
	}

	desired, remaining := nestedInt64Default(obj, 1, "spec", "replicas"), nestedInt64Default(obj, 0, "status", "replicas")
	if gvr.Resource == "daemonsets" {
		desired, remaining = nestedInt64Default(obj, 0, "status", "desiredNumberScheduled"), nestedInt64Default(obj, 0, "status", "numberMisscheduled")
	}
	if desired == 0 {
		if remaining > 0 && gvr.Resource == "daemonsets" {
			return hold("", fmt.Sprintf("no node should run it, but %d pod(s) remain", remaining), "")
		}
		if remaining > 0 {
			return hold("", fmt.Sprintf("scaling to zero: %d pod(s) remain", remaining), "")
		}
		// Terminating pods are left out of the replica counts and may still run.
		s.Observed = "the pod template names the image; zero pods are desired"
		return s, nil
	}
	if partition := nestedInt64Default(obj, 0, "spec", "updateStrategy", "rollingUpdate", "partition"); partition > 0 && gvr.Resource == "statefulsets" {
		if held := desired - nestedInt64Default(obj, 0, "status", "updatedReplicas"); held > 0 {
			return hold("blocked", fmt.Sprintf("partition %d keeps %d pod(s) on the earlier revision", partition, held), "lower spec.updateStrategy.rollingUpdate.partition to update the remaining pods")
		}
	}
	return s, nil
}

func waitTemplateImages(obj *unstructured.Unstructured) []string {
	containers, _, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
	images := make([]string, 0, len(containers))
	for _, raw := range containers {
		if container, ok := raw.(map[string]any); ok {
			if image, _ := container["image"].(string); image != "" {
				images = append(images, image)
			}
		}
	}
	return images
}
