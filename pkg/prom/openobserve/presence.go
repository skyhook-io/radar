package openobserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
)

// Both searches below cost what their window holds across every cluster in the
// organization, whether or not they find a row, so each window is the shortest
// that answers. Collectors read every container's logs, so a cluster that sends
// any has sent some lately. Traces come only from instrumented workloads, which
// may be quiet, so their window is the one the link opens.
const (
	logsWindow   = 15 * time.Minute
	tracesWindow = time.Hour

	// maxTracingRows bounds the answer, which has a row per Pod.
	maxTracingRows = 10000
)

// ClusterSendsLogs reports whether cluster has sent logs to LinkStream within
// logsWindow. fields are the stream's fields. It reads one timestamp and no log
// content.
func ClusterSendsLogs(ctx context.Context, t *prom.HTTPTransport, fields []string, cluster LinkCluster) (bool, error) {
	filter, ok := clusterFilter(streamFields{LinkLogs, fields}, cluster)
	if !ok {
		return false, nil
	}
	rows, err := search(ctx, t, LinkLogs, `SELECT _timestamp FROM "`+LinkStream+`" WHERE `+filter+" LIMIT 1", logsWindow, 1)
	return len(rows) > 0, err
}

// TracingWorkloads are the workloads of one cluster that sent spans.
type TracingWorkloads struct {
	stream    streamFields
	namespace string
	rows      []map[string]string
}

// ListTracingWorkloads finds the workloads of cluster that sent spans to
// LinkStream within tracesWindow. fields are the stream's fields. It reads
// their names and no span content, and fails when there are too many to list.
func ListTracingWorkloads(ctx context.Context, t *prom.HTTPTransport, fields []string, cluster LinkCluster) (TracingWorkloads, error) {
	stream := streamFields{LinkTraces, fields}
	found := TracingWorkloads{stream: stream, namespace: stream.pick("k8s_namespace_name", "namespace")}
	filter, ok := clusterFilter(stream, cluster)
	if !ok || found.namespace == "" {
		return found, nil
	}
	names := []string{found.namespace}
	if pod := stream.pick("k8s_pod_name", "pod_name"); pod != "" {
		names = append(names, pod)
	}
	for _, kind := range slices.Sorted(maps.Keys(nameFields)) {
		if field := stream.pick(nameFields[kind]); field != "" {
			names = append(names, field)
		}
	}
	columns := strings.Join(names, ", ")
	hits, err := search(ctx, t, LinkTraces, "SELECT "+columns+` FROM "`+LinkStream+`" WHERE `+filter+" GROUP BY "+columns, tracesWindow, maxTracingRows)
	if err != nil {
		return found, err
	}
	if len(hits) >= maxTracingRows {
		return found, errors.New("openobserve: too many Pods send traces to list them")
	}
	for _, hit := range hits {
		var row map[string]string
		if err := json.Unmarshal(hit, &row); err != nil {
			return found, fmt.Errorf("openobserve: parse traces search: %w", err)
		}
		found.rows = append(found.rows, row)
	}
	return found, nil
}

// Include reports whether w is one of them, by the same rule WorkloadLink
// filters with.
func (f TracingWorkloads) Include(w LinkWorkload) bool {
	match, ok := f.stream.workloadMatch(w)
	return ok && slices.ContainsFunc(f.rows, func(row map[string]string) bool {
		return row[f.namespace] == w.Namespace && match.matches(row)
	})
}

func search(ctx context.Context, t *prom.HTTPTransport, signal LinkSignal, sql string, window time.Duration, size int) ([]json.RawMessage, error) {
	now := time.Now()
	request, err := json.Marshal(map[string]any{"query": map[string]any{
		"sql":        sql,
		"start_time": now.Add(-window).UnixMicro(),
		"end_time":   now.UnixMicro(),
		"from":       0,
		"size":       size,
	}})
	if err != nil {
		return nil, err
	}
	body, err := orgRequest(ctx, t, http.MethodPost, "/_search?type="+url.QueryEscape(string(signal)), request)
	if err != nil {
		return nil, fmt.Errorf("openobserve: search %s: %w", signal, err)
	}
	var answer struct {
		Hits    *[]json.RawMessage `json:"hits"`
		Partial bool               `json:"is_partial"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("openobserve: parse %s search: %w", signal, err)
	}
	if answer.Hits == nil {
		return nil, fmt.Errorf("openobserve: %s search answered without hits", signal)
	}
	if answer.Partial && len(*answer.Hits) < size {
		return nil, fmt.Errorf("openobserve: %s search was cut short", signal)
	}
	return *answer.Hits, nil
}
