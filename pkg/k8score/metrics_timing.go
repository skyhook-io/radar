package k8score

import "time"

// MetricsTiming is the oldest evidence contributing to a usage total.
// Poll is Radar's poll start. Sample is the metrics API's measurement
// time, which can stay unchanged across successful polls.
type MetricsTiming struct {
	OldestPoll        time.Time
	OldestSample      time.Time
	UnknownSampleTime bool // at least one contribution has no usable sample time
}

// Include folds another contribution into the total. A missing sample time
// does not erase the oldest known one.
func (m *MetricsTiming) Include(other MetricsTiming) {
	if !other.OldestPoll.IsZero() && (m.OldestPoll.IsZero() || other.OldestPoll.Before(m.OldestPoll)) {
		m.OldestPoll = other.OldestPoll
	}
	if !other.OldestSample.IsZero() && (m.OldestSample.IsZero() || other.OldestSample.Before(m.OldestSample)) {
		m.OldestSample = other.OldestSample
	}
	m.UnknownSampleTime = m.UnknownSampleTime || other.UnknownSampleTime
}

func metricsTiming(collected, sample time.Time) MetricsTiming {
	// Use wall time for both sources. Monotonic time can pause while a laptop sleeps.
	return MetricsTiming{OldestPoll: collected.Round(0), OldestSample: sample, UnknownSampleTime: sample.IsZero()}
}

func metricsSampleTime(item map[string]any, now time.Time) time.Time {
	raw, _ := item["timestamp"].(string)
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.After(now) {
		return time.Time{}
	}
	return at
}

// MetricsPollStatus describes the last completed poll for the requested
// source and scope. Success says nothing about sample age or completeness.
type MetricsPollStatus string

const (
	MetricsPollUnknown   MetricsPollStatus = "unknown" // last poll absent or outside this scope
	MetricsPollFailed    MetricsPollStatus = "failed"
	MetricsPollPartial   MetricsPollStatus = "partial" // some namespace lists failed
	MetricsPollSucceeded MetricsPollStatus = "succeeded"
)

func (s *MetricsHistoryStore) podPollStatus(namespace string) MetricsPollStatus {
	if namespace != "" && s.podLists != nil {
		ok, attempted := s.podLists[namespace]
		if !attempted {
			return MetricsPollUnknown
		}
		if !ok {
			return MetricsPollFailed
		}
		return MetricsPollSucceeded
	}
	status := pollStatus(s.consecutivePodErrors, s.lastSuccessfulPodCollection)
	if status == MetricsPollSucceeded {
		for _, ok := range s.podLists {
			if !ok {
				return MetricsPollPartial
			}
		}
	}
	return status
}

func pollStatus(errors int, lastSuccess time.Time) MetricsPollStatus {
	if errors > 0 {
		return MetricsPollFailed
	}
	if lastSuccess.IsZero() {
		return MetricsPollUnknown
	}
	return MetricsPollSucceeded
}
