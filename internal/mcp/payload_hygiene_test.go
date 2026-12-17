package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

type querySpyEventStore struct {
	timeline.EventStore
	queries atomic.Int64
}

func (s *querySpyEventStore) Query(ctx context.Context, opts timeline.QueryOptions) ([]timeline.TimelineEvent, error) {
	s.queries.Add(1)
	return s.EventStore.Query(ctx, opts)
}

func TestHandleGetResourceConfigMapContextNone(t *testing.T) {
	startedAt := time.Now().UTC().Add(-2 * time.Minute)
	cmChangedAt := startedAt.Add(time.Minute)

	setupCache := func(t *testing.T) (context.Context, *querySpyEventStore) {
		t.Helper()
		client := k8sfake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "small-cfg", Namespace: "shop"},
				Data:       map[string]string{"mode": "prod"},
			},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "large-cfg", Namespace: "shop"},
				Data:       map[string]string{"bundle.json": strings.Repeat("x", 20*1024)},
			},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "stale-cfg",
					Namespace: "shop",
					ManagedFields: []metav1.ManagedFieldsEntry{{
						Manager:    "config-controller",
						Operation:  metav1.ManagedFieldsOperationUpdate,
						Time:       &metav1.Time{Time: cmChangedAt},
						FieldsType: "FieldsV1",
						FieldsV1:   &metav1.FieldsV1{Raw: []byte(`{"f:data":{"f:mode":{}}}`)},
					}},
				},
				Data: map[string]string{"mode": "canary"},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web-0", Namespace: "shop"},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "web",
						Env: []corev1.EnvVar{{
							Name: "APP_MODE",
							ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "stale-cfg"},
								Key:                  "mode",
							}},
						}},
					}},
				},
				Status: corev1.PodStatus{
					Phase: corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:  "web",
						Ready: true,
						State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
							StartedAt: metav1.NewTime(startedAt),
						}},
					}},
				},
			},
		)
		if err := k8s.InitTestResourceCache(client); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestState)

		store := initCorrelationStore(t)
		for _, name := range []string{"small-cfg", "large-cfg", "stale-cfg"} {
			if err := store.Append(context.Background(), timeline.TimelineEvent{
				ID:             "cm-update-" + name,
				Timestamp:      time.Now().Add(-30 * time.Second),
				Source:         timeline.SourceInformer,
				ClusterContext: k8s.ActiveClusterContext(),
				APIVersion:     "v1",
				Kind:           "ConfigMap",
				Namespace:      "shop",
				Name:           name,
				EventType:      timeline.EventTypeUpdate,
				Diff: &timeline.DiffInfo{Fields: []timeline.FieldChange{{
					Path: "data.mode", OldValue: "dev", NewValue: "prod",
				}}},
			}); err != nil {
				t.Fatalf("append timeline event for %s: %v", name, err)
			}
		}
		spy := &querySpyEventStore{EventStore: store}
		timeline.SetStoreForTest(spy)

		ctx := withClusterAdmin(t, "cm-context-none-admin")
		perms := getPermCache().Get("cm-context-none-admin", nil)
		perms.SetCanI("get", "", "configmaps", "shop", true)
		perms.SetCanI("list", "", "configmaps", "shop", true)
		perms.SetCanI("get", "", "pods", "shop", true)
		return ctx, spy
	}

	t.Run("context=none returns bare ConfigMap without querying timeline or wrapping", func(t *testing.T) {
		ctx, spy := setupCache(t)
		res, _, err := handleGetResource(ctx, nil, getResourceInput{
			Kind: "configmap", Namespace: "shop", Name: "small-cfg", Context: "none",
		})
		if err != nil {
			t.Fatalf("handleGetResource: %v", err)
		}
		if got := spy.queries.Load(); got != 0 {
			t.Fatalf("timeline queries = %d, want 0 for bare context=none ConfigMap without consumers", got)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extractText(t, res)), &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got := strings.Trim(string(fields["kind"]), `"`); got != "ConfigMap" {
			t.Fatalf("expected bare ConfigMap object, got keys=%v", mapKeys(fields))
		}
		if _, ok := fields["data"]; !ok {
			t.Fatalf("bare ConfigMap missing data field: keys=%v", mapKeys(fields))
		}
		for _, forbidden := range []string{"resource", "resourceContext", "recentChanges", "recentChangesSaturated", "recentChangesCoverageLimited", "recentChangesError"} {
			if _, ok := fields[forbidden]; ok {
				t.Errorf("context=none bare ConfigMap must not include %q", forbidden)
			}
		}
	})

	t.Run("context=none with explicit include=changes still fetches seeded recentChanges", func(t *testing.T) {
		ctx, spy := setupCache(t)
		res, _, err := handleGetResource(ctx, nil, getResourceInput{
			Kind: "configmap", Namespace: "shop", Name: "small-cfg", Context: "none", Include: "changes",
		})
		if err != nil {
			t.Fatalf("handleGetResource: %v", err)
		}
		if spy.queries.Load() == 0 {
			t.Fatal("expected explicit include=changes to query timeline history")
		}
		body := extractText(t, res)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, ok := fields["resourceContext"]; ok {
			t.Fatal("context=none must not emit resourceContext")
		}
		for _, required := range []string{"resource", "recentChanges", "recentChangesSaturated", "recentChangesCoverageLimited"} {
			if _, ok := fields[required]; !ok {
				t.Errorf("explicit include=changes missing %q (keys=%v)", required, mapKeys(fields))
			}
		}
		var parsed struct {
			RecentChanges []issuesapi.RecentChange `json:"recentChanges"`
		}
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatalf("decode recentChanges: %v", err)
		}
		if len(parsed.RecentChanges) != 1 || parsed.RecentChanges[0].Name != "small-cfg" || len(parsed.RecentChanges[0].Fields) != 1 || parsed.RecentChanges[0].Fields[0].Path != "data.mode" {
			t.Fatalf("recentChanges = %+v, want seeded data.mode change for small-cfg", parsed.RecentChanges)
		}
	})

	t.Run("context=none preserves truncation warning without recentChanges", func(t *testing.T) {
		ctx, spy := setupCache(t)
		res, _, err := handleGetResource(ctx, nil, getResourceInput{
			Kind: "configmap", Namespace: "shop", Name: "large-cfg", Context: "none",
		})
		if err != nil {
			t.Fatalf("handleGetResource: %v", err)
		}
		if got := spy.queries.Load(); got != 0 {
			t.Fatalf("timeline queries = %d, want 0 for truncated context=none ConfigMap", got)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extractText(t, res)), &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, ok := fields["resource"]; !ok {
			t.Fatal("truncated ConfigMap must wrap in {resource, warnings}")
		}
		if _, ok := fields["warnings"]; !ok {
			t.Fatal("truncation warning must survive context=none")
		}
		for _, forbidden := range []string{"resourceContext", "recentChanges", "recentChangesSaturated", "recentChangesCoverageLimited"} {
			if _, ok := fields[forbidden]; ok {
				t.Errorf("context=none truncated ConfigMap must not include %q", forbidden)
			}
		}
	})

	t.Run("context=none preserves staleEnv without recentChanges", func(t *testing.T) {
		ctx, _ := setupCache(t)
		res, _, err := handleGetResource(ctx, nil, getResourceInput{
			Kind: "configmap", Namespace: "shop", Name: "stale-cfg", Context: "none",
		})
		if err != nil {
			t.Fatalf("handleGetResource: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extractText(t, res)), &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, ok := fields["staleEnv"]; !ok {
			t.Fatalf("staleEnv must survive context=none (keys=%v)", mapKeys(fields))
		}
		for _, forbidden := range []string{"resourceContext", "recentChanges", "recentChangesSaturated", "recentChangesCoverageLimited"} {
			if _, ok := fields[forbidden]; ok {
				t.Errorf("context=none staleEnv ConfigMap must not include %q", forbidden)
			}
		}
	})

	t.Run("default context still attaches resourceContext and default ConfigMap recentChanges", func(t *testing.T) {
		ctx, spy := setupCache(t)
		res, _, err := handleGetResource(ctx, nil, getResourceInput{
			Kind: "configmap", Namespace: "shop", Name: "small-cfg",
		})
		if err != nil {
			t.Fatalf("handleGetResource: %v", err)
		}
		if spy.queries.Load() == 0 {
			t.Fatal("expected default ConfigMap context to query timeline history")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extractText(t, res)), &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		for _, required := range []string{"resource", "resourceContext", "recentChanges", "recentChangesSaturated", "recentChangesCoverageLimited"} {
			if _, ok := fields[required]; !ok {
				t.Errorf("default ConfigMap missing %q (keys=%v)", required, mapKeys(fields))
			}
		}
	})
}

func TestPodLogEntryMarshalJSON(t *testing.T) {
	t.Run("error entry omits logs stub and private fields", func(t *testing.T) {
		entry := podLogEntry{
			Pod:                     "api-0",
			Container:               "app",
			RawLines:                0,
			Error:                   `failed to get logs: previous terminated container "app" in pod "api-0" not found`,
			expectedPreviousAbsence: true,
			previousLogNotFound:     true,
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("marshal error entry: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("unmarshal fields: %v", err)
		}
		if _, ok := fields["logs"]; ok {
			t.Fatalf("error podLogEntry must omit logs stub, got: %s", raw)
		}
		if _, ok := fields["error"]; !ok {
			t.Fatalf("error podLogEntry missing error field, got: %s", raw)
		}
		if bytes.Contains(raw, []byte("expectedPreviousAbsence")) || bytes.Contains(raw, []byte("previousLogNotFound")) {
			t.Fatalf("error podLogEntry leaked private fields: %s", raw)
		}
		var roundTrip podLogEntry
		if err := json.Unmarshal(raw, &roundTrip); err != nil {
			t.Fatalf("round-trip unmarshal: %v", err)
		}
		if roundTrip.Pod != entry.Pod || roundTrip.Container != entry.Container || roundTrip.Error != entry.Error {
			t.Fatalf("round-trip mismatch: got %+v", roundTrip)
		}
	})

	t.Run("successful entry includes logs and omits error", func(t *testing.T) {
		entry := podLogEntry{
			Pod:       "api-0",
			Container: "app",
			RawLines:  1,
			Logs:      aicontext.FilteredLogs{Lines: []string{"ERROR boom"}, TotalLines: 1, MatchedLines: 1},
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("marshal success entry: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("unmarshal fields: %v", err)
		}
		if _, ok := fields["logs"]; !ok {
			t.Fatalf("successful podLogEntry missing logs: %s", raw)
		}
		if _, ok := fields["error"]; ok {
			t.Fatalf("successful podLogEntry must omit error: %s", raw)
		}
		var roundTrip podLogEntry
		if err := json.Unmarshal(raw, &roundTrip); err != nil {
			t.Fatalf("round-trip unmarshal: %v", err)
		}
		if len(roundTrip.Logs.Lines) != 1 || roundTrip.Logs.Lines[0] != "ERROR boom" {
			t.Fatalf("round-trip logs mismatch: %+v", roundTrip.Logs)
		}
	})

	t.Run("empty successful entry preserves logs field", func(t *testing.T) {
		entry := podLogEntry{
			Pod:       "api-0",
			Container: "app",
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("marshal empty success entry: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("unmarshal fields: %v", err)
		}
		if _, ok := fields["logs"]; !ok {
			t.Fatalf("empty successful podLogEntry must preserve logs field, got: %s", raw)
		}
		if _, ok := fields["error"]; ok {
			t.Fatalf("empty successful podLogEntry must omit error, got: %s", raw)
		}
	})

	t.Run("fetchPodLogs mixed success and error rows serialize cleanly", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/namespaces/shop/pods/api-0/log":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(metav1.Status{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
					Status:   metav1.StatusFailure,
					Code:     http.StatusBadRequest,
					Message:  `previous terminated container "app" in pod "api-0" not found`,
				})
			case "/api/v1/namespaces/shop/pods/api-1/log":
				_, _ = w.Write([]byte("ERROR crashed\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		previousClient := k8s.SetTestClient(client)
		defer k8s.SetTestClient(previousClient)

		pods := []*corev1.Pod{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "api-0", Namespace: "shop"},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
				Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app"}}},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "shop"},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
				Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 1}}},
			},
		}
		entries := fetchPodLogs(context.Background(), pods, "shop", "app", "", 50, nil, true)
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		if absences := expectedPreviousLogAbsencesForDiagnose(entries); len(absences) != 1 || absences[0].Pod != "api-0" {
			t.Fatalf("expectedPreviousLogAbsencesForDiagnose = %+v, want api-0", absences)
		}

		raw, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatal(err)
		}
		if _, hasLogs := rows[0]["logs"]; hasLogs {
			t.Fatalf("api-0 error row must not contain logs stub: %s", raw)
		}
		if _, hasErr := rows[0]["error"]; !hasErr {
			t.Fatalf("api-0 error row missing error: %s", raw)
		}
		if _, hasLogs := rows[1]["logs"]; !hasLogs {
			t.Fatalf("api-1 success row missing logs: %s", raw)
		}
		if _, hasErr := rows[1]["error"]; hasErr {
			t.Fatalf("api-1 success row must not contain error: %s", raw)
		}
	})
}

func TestLogStreamTailNarrowHint(t *testing.T) {
	tests := []struct {
		name         string
		multiPod     bool
		tailLines    int64
		hasSince     bool
		hasGrep      bool
		hasContainer bool
		want         string
	}{
		{
			name:      "pod no filters",
			tailLines: 200,
			want:      "log stream tailed to 200 lines (cap reached) — raise tail_lines for earlier lines, or filter with since= (e.g. 10m), grep= regex, container=",
		},
		{
			name:      "pod since set",
			tailLines: 200,
			hasSince:  true,
			want:      "log stream tailed to 200 lines (cap reached) — raise tail_lines for earlier lines, or filter with grep= regex, container=",
		},
		{
			name:         "pod container scoped",
			tailLines:    200,
			hasContainer: true,
			want:         "log stream tailed to 200 lines (cap reached) — raise tail_lines for earlier lines, or filter with since= (e.g. 10m), grep= regex",
		},
		{
			name:         "pod since and container scoped",
			tailLines:    200,
			hasSince:     true,
			hasContainer: true,
			want:         "log stream tailed to 200 lines (cap reached) — raise tail_lines for earlier lines, or filter with grep= regex",
		},
		{
			name:      "pod grep only",
			tailLines: 200,
			hasGrep:   true,
			want:      "grep= only scanned the fetched tail (tail_lines=200 cap reached) — raise tail_lines",
		},
		{
			name:         "pod grep and container scoped",
			tailLines:    200,
			hasGrep:      true,
			hasContainer: true,
			want:         "grep= only scanned the fetched tail (tail_lines=200 cap reached) — raise tail_lines",
		},
		{
			name:      "pod grep and since",
			tailLines: 200,
			hasSince:  true,
			hasGrep:   true,
			want:      "grep= only scanned the fetched tail (tail_lines=200 cap reached) — raise tail_lines",
		},
		{
			name:         "pod all filters set",
			tailLines:    200,
			hasSince:     true,
			hasGrep:      true,
			hasContainer: true,
			want:         "grep= only scanned the fetched tail (tail_lines=200 cap reached) — raise tail_lines",
		},
		{
			name:      "workload no filters multi-container",
			multiPod:  true,
			tailLines: 100,
			want:      "at least one pod's log stream tailed to 100 lines (cap reached) — raise tail_lines for earlier lines, or filter with since= (e.g. 10m), grep= regex, container=",
		},
		{
			name:      "workload grep multi-container",
			multiPod:  true,
			tailLines: 100,
			hasGrep:   true,
			want:      "grep= only scanned each container's fetched tail (at least one reached tail_lines=100) — raise tail_lines, or narrow with container=",
		},
		{
			name:         "workload grep and container scoped",
			multiPod:     true,
			tailLines:    100,
			hasGrep:      true,
			hasContainer: true,
			want:         "grep= only scanned each container's fetched tail (at least one reached tail_lines=100) — raise tail_lines",
		},
		{
			name:         "workload all filters set",
			multiPod:     true,
			tailLines:    100,
			hasSince:     true,
			hasGrep:      true,
			hasContainer: true,
			want:         "grep= only scanned each container's fetched tail (at least one reached tail_lines=100) — raise tail_lines",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := logStreamTailNarrowHint(tt.multiPod, tt.tailLines, tt.hasSince, tt.hasGrep, tt.hasContainer)
			if got != tt.want {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestHandleGetPodLogsTailoredNarrowHint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/namespaces/shop/pods/api":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.Pod{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app"}},
				},
			})
		case "/api/v1/namespaces/shop/pods/api/log":
			_, _ = w.Write([]byte("INFO starting\nERROR boom\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	previousClient := k8s.SetTestClient(client)
	defer k8s.SetTestClient(previousClient)

	tests := []struct {
		name           string
		input          podLogsInput
		wantSubstrings []string
		banSubstrings  []string
		wantEmpty      bool
	}{
		{
			name:           "single-container pod omits container= even without filters",
			input:          podLogsInput{Namespace: "shop", Name: "api", TailLines: 2},
			wantSubstrings: []string{"tailed to 2 lines", "since=", "grep= regex", "tail_lines"},
			banSubstrings:  []string{"container="},
		},
		{
			name:           "all filters set omits already-used options and explains grep tail window",
			input:          podLogsInput{Namespace: "shop", Name: "api", Container: "app", Since: "10m", Grep: "ERROR", TailLines: 2},
			wantSubstrings: []string{"grep= only scanned the fetched tail (tail_lines=2 cap reached)", "raise tail_lines"},
			banSubstrings:  []string{"since=", "grep= regex", "container="},
		},
		{
			name:           "grep only explains scan window and omits since, grep, and container suggestions",
			input:          podLogsInput{Namespace: "shop", Name: "api", Grep: "ERROR", TailLines: 2},
			wantSubstrings: []string{"grep= only scanned the fetched tail (tail_lines=2 cap reached)", "raise tail_lines"},
			banSubstrings:  []string{"since=", "grep= regex", "container="},
		},
		{
			name:      "under tail cap emits no hint",
			input:     podLogsInput{Namespace: "shop", Name: "api", Container: "app", TailLines: 10},
			wantEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, _, err := handleGetPodLogs(context.Background(), nil, tt.input)
			if err != nil {
				t.Fatalf("handleGetPodLogs: %v", err)
			}
			var got podLogsResponseMCP
			if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if tt.wantEmpty {
				if got.NarrowHint != "" {
					t.Fatalf("narrowHint = %q, want empty", got.NarrowHint)
				}
				return
			}
			for _, want := range tt.wantSubstrings {
				if !strings.Contains(got.NarrowHint, want) {
					t.Errorf("narrowHint %q missing %q", got.NarrowHint, want)
				}
			}
			for _, ban := range tt.banSubstrings {
				if strings.Contains(got.NarrowHint, ban) {
					t.Errorf("narrowHint %q must not contain %q", got.NarrowHint, ban)
				}
			}
		})
	}
}

func TestHandleGetWorkloadLogsTailoredNarrowHintAndBundleCapPrecedence(t *testing.T) {
	isController := true
	selector := map[string]string{"app": "web"}
	rsOwner := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "dep-uid", Controller: &isController}
	podOwner := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-rs", UID: "rs-uid", Controller: &isController}

	setupWorkloadCache := func(t *testing.T, containers []corev1.Container) {
		t.Helper()
		cacheClient := k8sfake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "dep-uid"},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: selector},
					Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: selector}},
				},
			},
			&appsv1.ReplicaSet{
				ObjectMeta: metav1.ObjectMeta{Name: "web-rs", Namespace: "shop", UID: "rs-uid", Labels: selector, OwnerReferences: []metav1.OwnerReference{rsOwner}},
				Spec:       appsv1.ReplicaSetSpec{Selector: &metav1.LabelSelector{MatchLabels: selector}},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web-0", Namespace: "shop", Labels: selector, OwnerReferences: []metav1.OwnerReference{podOwner}},
				Spec:       corev1.PodSpec{Containers: containers},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "shop", Labels: selector, OwnerReferences: []metav1.OwnerReference{podOwner}},
				Spec:       corev1.PodSpec{Containers: containers},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
		)
		if err := k8s.InitTestResourceCache(cacheClient); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		t.Cleanup(k8s.ResetTestState)
	}

	t.Run("multi-container workload suggests container= when omitted and omits it when passed", func(t *testing.T) {
		setupWorkloadCache(t, []corev1.Container{{Name: "app"}, {Name: "proxy"}})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("INFO ok\nERROR failed\n"))
		}))
		defer server.Close()
		client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		previousClient := k8s.SetTestClient(client)
		defer k8s.SetTestClient(previousClient)

		res, _, err := handleGetWorkloadLogs(t.Context(), nil, getWorkloadLogsInput{
			Kind: "deployment", Namespace: "shop", Name: "web",
			Grep: "ERROR", TailLines: 2,
		})
		if err != nil {
			t.Fatalf("handleGetWorkloadLogs: %v", err)
		}
		var unfiltered struct {
			NarrowHint string `json:"narrowHint"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &unfiltered); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, want := range []string{"grep= only scanned each container's fetched tail (at least one reached tail_lines=2)", "raise tail_lines", "container="} {
			if !strings.Contains(unfiltered.NarrowHint, want) {
				t.Errorf("narrowHint %q missing %q", unfiltered.NarrowHint, want)
			}
		}
		for _, ban := range []string{"grep= regex", "since="} {
			if strings.Contains(unfiltered.NarrowHint, ban) {
				t.Errorf("narrowHint %q must not suggest %q", unfiltered.NarrowHint, ban)
			}
		}

		resFiltered, _, err := handleGetWorkloadLogs(t.Context(), nil, getWorkloadLogsInput{
			Kind: "deployment", Namespace: "shop", Name: "web",
			Container: "app", Grep: "ERROR", TailLines: 2,
		})
		if err != nil {
			t.Fatalf("handleGetWorkloadLogs with container: %v", err)
		}
		var filtered struct {
			NarrowHint string `json:"narrowHint"`
		}
		if err := json.Unmarshal([]byte(extractText(t, resFiltered)), &filtered); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !strings.Contains(filtered.NarrowHint, "tail_lines=2") || strings.Contains(filtered.NarrowHint, "container=") {
			t.Errorf("narrowHint %q must report tail_lines=2 and omit container= when passed", filtered.NarrowHint)
		}
	})

	t.Run("single-container workload omits container= even when not passed", func(t *testing.T) {
		setupWorkloadCache(t, []corev1.Container{{Name: "app"}})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("INFO ok\nERROR failed\n"))
		}))
		defer server.Close()
		client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		previousClient := k8s.SetTestClient(client)
		defer k8s.SetTestClient(previousClient)

		res, _, err := handleGetWorkloadLogs(t.Context(), nil, getWorkloadLogsInput{
			Kind: "deployment", Namespace: "shop", Name: "web",
			TailLines: 2,
		})
		if err != nil {
			t.Fatalf("handleGetWorkloadLogs: %v", err)
		}
		var got struct {
			NarrowHint string `json:"narrowHint"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !strings.Contains(got.NarrowHint, "tailed to 2 lines") || strings.Contains(got.NarrowHint, "container=") {
			t.Errorf("single-container workload narrowHint %q must report tail cap and not suggest container=", got.NarrowHint)
		}
	})

	t.Run("aggregate bundle cap still supersedes per-stream tail hint", func(t *testing.T) {
		setupWorkloadCache(t, []corev1.Container{{Name: "app"}})
		line1 := "ERROR first " + strings.Repeat("alpha ", 2048) + "\n"
		line2 := "ERROR second " + strings.Repeat("bravo ", 2048) + "\n"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(line1 + line2))
		}))
		defer server.Close()
		client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
		if err != nil {
			t.Fatal(err)
		}
		previousClient := k8s.SetTestClient(client)
		defer k8s.SetTestClient(previousClient)

		res, _, err := handleGetWorkloadLogs(t.Context(), nil, getWorkloadLogsInput{
			Kind: "deployment", Namespace: "shop", Name: "web",
			Container: "app", Grep: "ERROR", TailLines: 2,
		})
		if err != nil {
			t.Fatalf("handleGetWorkloadLogs: %v", err)
		}
		var got struct {
			NarrowHint string `json:"narrowHint"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, want := range []string{"log bundle truncated:", "32 KiB aggregate log-content cap reached", "get_pod_logs"} {
			if !strings.Contains(got.NarrowHint, want) {
				t.Errorf("narrowHint %q missing %q (bundle cap should take precedence)", got.NarrowHint, want)
			}
		}
	})
}

func mapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
