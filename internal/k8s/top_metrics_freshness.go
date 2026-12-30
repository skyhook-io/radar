package k8s

import (
	"time"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// UsageFreshness describes the latest completed metrics API poll in scope
// and the CPU/memory readings behind returned rows only.
type UsageFreshness struct {
	LastPoll               k8score.MetricsPollStatus `json:"lastPoll"`
	OldestSampleAgeSeconds *int64                    `json:"oldestSampleAgeSeconds,omitempty"`
	OldestPollAgeSeconds   *int64                    `json:"oldestPollAgeSeconds,omitempty"`
	UnknownSampleTime      bool                      `json:"unknownSampleTime,omitempty"`
	Warning                string                    `json:"warning,omitempty"`
	AgesCover              string                    `json:"agesCover,omitempty"`
}

func SummarizeUsageTiming(poll k8score.MetricsPollStatus, timing k8score.MetricsTiming, now time.Time) *UsageFreshness {
	if poll == k8score.MetricsPollUnknown && timing == (k8score.MetricsTiming{}) {
		return nil
	}
	freshness := &UsageFreshness{LastPoll: poll, UnknownSampleTime: timing.UnknownSampleTime}
	clockRolledBack := timing.OldestPoll.After(now)
	if !timing.OldestPoll.IsZero() && !clockRolledBack {
		age := int64(now.Sub(timing.OldestPoll) / time.Second)
		freshness.OldestPollAgeSeconds = &age
	}
	if clockRolledBack || timing.OldestSample.After(now) {
		freshness.UnknownSampleTime = true
	} else if !timing.OldestSample.IsZero() {
		age := int64(now.Sub(timing.OldestSample) / time.Second)
		freshness.OldestSampleAgeSeconds = &age
	}
	if freshness.OldestPollAgeSeconds != nil || freshness.OldestSampleAgeSeconds != nil {
		freshness.AgesCover = "returned rows only"
	}
	switch poll {
	case k8score.MetricsPollFailed:
		freshness.Warning = "Radar couldn't refresh usage. Treat any readings as historical."
	case k8score.MetricsPollPartial:
		freshness.Warning = "Radar couldn't refresh usage in some namespaces. Usage may be missing or out of date."
	}
	return freshness
}
