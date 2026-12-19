package openobserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
)

// presenceWindow is how recently a cluster must have sent something to count as
// sending. OpenObserve scans the window for every cluster in the organization,
// and bills for it, whether or not it finds a row, so the window is short.
const presenceWindow = 15 * time.Minute

// ClusterSends reports whether cluster has sent signal to LinkStream within
// presenceWindow. fields are the stream's fields. It reads one timestamp and no
// log or span content.
func ClusterSends(ctx context.Context, t *prom.HTTPTransport, signal LinkSignal, fields []string, cluster LinkCluster) (bool, error) {
	filter, ok := clusterFilter(streamFields{signal, fields}, cluster)
	if !ok {
		return false, nil
	}
	now := time.Now()
	request, err := json.Marshal(map[string]any{"query": map[string]any{
		"sql":        `SELECT _timestamp FROM "` + LinkStream + `" WHERE ` + filter + " LIMIT 1",
		"start_time": now.Add(-presenceWindow).UnixMicro(),
		"end_time":   now.UnixMicro(),
		"from":       0,
		"size":       1,
	}})
	if err != nil {
		return false, err
	}
	body, err := orgRequest(ctx, t, http.MethodPost, "/_search?type="+url.QueryEscape(string(signal)), request)
	if err != nil {
		return false, fmt.Errorf("openobserve: search %s: %w", signal, err)
	}
	var answer struct {
		Hits    *[]json.RawMessage `json:"hits"`
		Partial bool               `json:"is_partial"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return false, fmt.Errorf("openobserve: parse %s search: %w", signal, err)
	}
	if answer.Hits == nil {
		return false, fmt.Errorf("openobserve: %s search answered without hits", signal)
	}
	if len(*answer.Hits) == 0 && answer.Partial {
		return false, errors.New("openobserve: " + string(signal) + " search was cut short")
	}
	return len(*answer.Hits) > 0, nil
}
