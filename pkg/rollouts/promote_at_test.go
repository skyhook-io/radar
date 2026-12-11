package rollouts

import (
	"context"
	"errors"
	"testing"

	"github.com/skyhook-io/radar/pkg/health"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func awaitingRollout(step int64, started string) *unstructured.Unstructured {
	return rolloutForTest("prod", "web", func(o map[string]any) {
		o["metadata"].(map[string]any)["resourceVersion"] = "42"
		o["status"] = map[string]any{
			"phase":            "Paused",
			"currentStepIndex": step,
			"currentPodHash":   "abc",
			"pauseConditions":  []any{map[string]any{"reason": "CanaryPauseStep", "startTime": started}},
		}
	})
}

func TestPromoteAtPromotesThePauseThatWasConfirmed(t *testing.T) {
	ro := awaitingRollout(1, "2026-12-08T10:00:00Z")
	client := newFakeRollouts(ro)

	if _, err := PromoteAt(context.Background(), client, "prod", "web", health.ArgoPromotionGate(ro)); err != nil {
		t.Fatalf("PromoteAt: %v", err)
	}
	body := statusPatchBody(t, client)
	if v, present := body["status"].(map[string]any)["pauseConditions"]; !present || v != nil {
		t.Errorf("status.pauseConditions = %v, want explicit null", v)
	}
	if rv := body["metadata"].(map[string]any)["resourceVersion"]; rv != "42" {
		t.Errorf("status patch resourceVersion = %v, want the version that was checked", rv)
	}
}

func TestNoGateForAnInconclusiveExperiment(t *testing.T) {
	ro := awaitingRollout(1, "2026-12-08T10:00:00Z")
	ro.Object["status"].(map[string]any)["pauseConditions"] = []any{
		map[string]any{"reason": "InconclusiveExperiment", "startTime": "2026-12-08T10:00:00Z"},
	}
	if gate := health.ArgoPromotionGate(ro); gate != "" {
		t.Fatalf("gate = %q, want none: promote cannot move past an inconclusive experiment", gate)
	}
}

func TestPromoteAtRefusesARolloutThatMovedOn(t *testing.T) {
	seen := health.ArgoPromotionGate(awaitingRollout(1, "2026-12-08T10:00:00Z"))
	for name, live := range map[string]*unstructured.Unstructured{
		// Promoted already; a later untimed pause must not be lifted too.
		"another step": awaitingRollout(3, "2026-12-08T10:05:00Z"),
		// Aborted and retried: the same step, paused again.
		"paused again": awaitingRollout(1, "2026-12-08T10:09:00Z"),
		"no longer waiting": rolloutForTest("prod", "web", func(o map[string]any) {
			o["status"] = map[string]any{"phase": "Progressing", "currentStepIndex": int64(2)}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			client := newFakeRollouts(live)
			_, err := PromoteAt(context.Background(), client, "prod", "web", seen)
			if !errors.Is(err, ErrPauseChanged) {
				t.Fatalf("err = %v, want ErrPauseChanged", err)
			}
			if patches := statusPatchBodies(t, client); len(patches) != 0 {
				t.Errorf("refused promote still patched: %v", patches)
			}
		})
	}
}
