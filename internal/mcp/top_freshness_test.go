package mcp

import (
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestTopResourcesUsageFreshness(t *testing.T) {
	initTopNodesFixture(t)
	ctx := asUser(t, "reader", []string{"mine"})
	got, text := callTopNodes(t, ctx, topResourcesInput{Sort: "cpu_requested"})
	if f := got.UsageFreshness; f == nil || f.LastPoll != k8score.MetricsPollSucceeded || !f.UnknownSampleTime || f.OldestSampleAgeSeconds != nil || f.OldestPollAgeSeconds == nil {
		t.Fatal(text)
	}
	for _, kind := range []string{"pods", "workloads"} {
		freshness := &k8s.UsageFreshness{LastPoll: k8score.MetricsPollFailed}
		answer := compactTopResources(k8s.TopMetricsResponse{Kind: kind, UsageFreshness: freshness}, "")
		if answer.UsageFreshness != freshness {
			t.Fatalf("%s lost failed poll on empty ranking", kind)
		}
	}
}
