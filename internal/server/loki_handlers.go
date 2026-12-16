package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/loki"
	"github.com/skyhook-io/radar/internal/podlogs"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// handleLokiStatus reports the Loki connection: whether it is configured and
// reachable, its redacted address and the stream labels Radar detected. Like
// the metrics status it is not gated beyond the shared same-origin check: it
// names no cluster object and never carries a header value or a full URL.
// When Loki is configured but not connected, it starts a connection attempt
// in the background (discovery may open a port-forward with Radar's
// identity), at most once per cooldown after a failure, so polling never
// becomes repeated discovery; the response is always the cached state. The
// address names the discovered Service, like the metrics status;
// on a shared listener without auth that is visible to anyone who can reach
// Radar, and a cross-site page is refused by requireSameOrigin.
func (s *Server) handleLokiStatus(w http.ResponseWriter, r *http.Request) {
	client := connectionruntime.Capture(r.Context()).Loki
	client.Kick()
	s.writeJSON(w, client.Status())
}

type lokiWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type lokiPodLogsResponse struct {
	LogsResponse
	Source    string     `json:"source"` // "loki"
	Truncated bool       `json:"truncated"`
	Limit     int        `json:"limit"`
	Window    lokiWindow `json:"window"`
}

// lokiTimeLayout is fixed-width (RFC3339Nano drops trailing zeros), so the
// text order of lines is their time order and the log parser always finds the
// time.
const lokiTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// radarCanReadPodLogs asks whether Radar's own identity may get pods/log in
// namespace (a SelfSubjectAccessReview), remembered per context and namespace
// for a short while so each read doesn't cost a review.
var radarCanReadPodLogs = func(ctx context.Context, namespace string) bool {
	return radarPodLogAccess(ctx, k8s.GetContextName()+"\x00"+namespace)
}

var radarPodLogAccess = memoizeAccess(30*time.Second, time.Now, func(ctx context.Context, key string) (bool, error) {
	_, namespace, _ := strings.Cut(key, "\x00")
	allowed, apiErr := k8score.CanI(ctx, k8s.GetClientInterface(), namespace, "", "pods/log", "get")
	if apiErr {
		return false, errors.New("access review failed")
	}
	return allowed, nil
})

// memoizeAccessMax bounds the memo: the namespace comes from the URL.
const memoizeAccessMax = 1024

// memoizeAccess remembers check's answers for ttl. A failed check is not
// remembered.
func memoizeAccess(ttl time.Duration, now func() time.Time, check func(context.Context, string) (bool, error)) func(context.Context, string) bool {
	type entry struct {
		allowed bool
		at      time.Time
	}
	var mu sync.Mutex
	seen := map[string]entry{}
	return func(ctx context.Context, key string) bool {
		mu.Lock()
		e, ok := seen[key]
		mu.Unlock()
		if ok && now().Sub(e.at) < ttl {
			return e.allowed
		}
		allowed, err := check(ctx, key)
		if err != nil {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seen) >= memoizeAccessMax {
			clear(seen)
		}
		seen[key] = entry{allowed, now()}
		return allowed
	}
}

// noContainerLabel keys the lines when Loki's streams carry no container.
const noContainerLabel = "(all containers)"

// handleLokiPodLogs reads one pod's log history from Loki: the pod may be
// gone, so it is not looked up. Gate: namespace access plus get pods/log, the
// same as live logs, checked before Loki is contacted. The query is built
// only from the namespace, pod, container, window and the --loki-cluster
// value (fixed LogQL, values
// escaped); no other parameter reaches Loki. Through Radar Hub it is a GET.
// --namespace-scope applies. Without authentication there is no caller to
// check, and Loki never asks Kubernetes, so Radar's own identity must be able
// to get pods/log in the namespace. Loki is matched by namespace and pod
// name only, not by this cluster: when one Loki holds several clusters' logs
// the read adds a cluster matcher only from --loki-cluster (and with
// authentication refuses while Loki has a cluster label and no value is
// set); a cluster label Radar doesn't detect and nobody named is not
// matched, and the same namespace and pod name in another cluster then
// reads too. A cross-site request is refused by requireSameOrigin.
func (s *Server) handleLokiPodLogs(w http.ResponseWriter, r *http.Request) {
	namespace, podName := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if allowed := s.getUserNamespaces(r, []string{namespace}); readscope.NoNamespaceAccess(allowed) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return
	}
	if !s.authorizePodLogRead(w, r, namespace) || !s.lokiWithinRadar(w, r, namespace) {
		return
	}
	q := r.URL.Query()
	window, err := loki.ParseWindow(q, time.Now())
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := lokiLimit(q.Get("limit"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	client := connectionruntime.Capture(r.Context()).Loki
	labels, err := lokiLabels(r.Context(), client)
	if err != nil {
		s.writeLokiError(w, err)
		return
	}
	if reason := labels.HistoryReason(); reason != "" {
		s.writeError(w, http.StatusServiceUnavailable, reason)
		return
	}
	lines, err := client.ReadPod(r.Context(), labels, namespace, podName, q.Get("container"), window, limit)
	if err != nil {
		s.writeLokiError(w, err)
		return
	}
	resp := lokiPodLogsResponse{
		LogsResponse: LogsResponse{PodName: podName, Namespace: namespace, Containers: []string{}, Logs: map[string]string{}},
		Source:       "loki", Truncated: lines.Truncated, Limit: limit, Window: lokiWindow{window.Start, window.End},
	}
	var b = map[string]*strings.Builder{}
	for _, l := range lines.Items {
		c := l.Container
		if c == "" {
			c = noContainerLabel
		}
		if b[c] == nil {
			b[c] = &strings.Builder{}
			resp.Containers = append(resp.Containers, c)
		}
		ts := l.Time.Format(lokiTimeLayout) + " "
		for _, text := range entryLines(l.Text) {
			b[c].WriteString(ts + text + "\n")
		}
	}
	sort.Strings(resp.Containers)
	for c, sb := range b {
		resp.Logs[c] = sb.String()
	}
	s.writeJSON(w, resp)
}

// lokiWithinRadar keeps a Loki read within what Radar itself may read:
// --namespace-scope, and, without authentication (no caller was checked, and
// Loki never asks Kubernetes), Radar's own get pods/log in the namespace.
func (s *Server) lokiWithinRadar(w http.ResponseWriter, r *http.Request, namespace string) bool {
	if k8s.ForceNamespaceScope && namespace != k8s.GetNamespaceScopeTarget() {
		s.writeError(w, http.StatusForbidden, "namespace "+namespace+" is outside this Radar's namespace scope")
		return false
	}
	if auth.UserFromContext(r.Context()) == nil && !radarCanReadPodLogs(r.Context(), namespace) {
		s.writeError(w, http.StatusForbidden, "Radar's identity can't read pod logs in namespace "+namespace+" (get pods/log)")
		return false
	}
	return true
}

type lokiJobPod struct {
	Name       string   `json:"name"`
	Containers []string `json:"containers"`
	Ready      bool     `json:"ready"`
	// Roles only, from the Job's template, so init containers and native
	// sidecars read as they do live; a gone pod has no runtime state.
	ContainerStatuses []podlogs.ContainerInfo `json:"containerStatuses,omitempty"`
}

type lokiJobLine struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Timestamp string `json:"timestamp"`
	Content   string `json:"content"`
}

// lokiJobLogsResponse has the workload logs shape, so the workload logs
// viewer shows it as it shows a live run.
type lokiJobLogsResponse struct {
	Pods      []lokiJobPod  `json:"pods"`
	Logs      []lokiJobLine `json:"logs"`
	Notice    string        `json:"notice,omitempty"`
	Source    string        `json:"source"` // "loki"
	Truncated bool          `json:"truncated"`
	Limit     int           `json:"limit"`
	Window    lokiWindow    `json:"window"`
}

// jobRunSlack widens a run's window on each side for clock skew and shipping delay.
const jobRunSlack = time.Minute

// jobRunWindow is the run's own time: its start to its completion, last
// failure or now, plus slack, capped to the newest MaxWindow (capped says so).
func jobRunWindow(job *batchv1.Job, now time.Time) (w loki.Window, capped, ok bool) {
	if job.Status.StartTime == nil {
		return loki.Window{}, false, false
	}
	end := now
	if job.Status.CompletionTime != nil {
		end = job.Status.CompletionTime.Time
	} else {
		for _, c := range job.Status.Conditions {
			if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
				end = c.LastTransitionTime.Time
			}
		}
	}
	w = loki.Window{Start: job.Status.StartTime.Add(-jobRunSlack), End: end.Add(jobRunSlack)}
	if w.End.Sub(w.Start) > loki.MaxWindow {
		w.Start = w.End.Add(-loki.MaxWindow)
		capped = true
	}
	return w, capped, true
}

// handleLokiJobLogs reads one Job run's logs from Loki when its pods are gone.
// Only a Job Kubernetes still holds: its start and finish bound the window
// (start/end override it, within 7 days). Gate: the workload logs gate
// (namespace, get jobs, list pods, get pods/log) plus lokiWithinRadar, all
// before Loki is contacted. The query selects the Job's pods by a Job stream
// label when any of the run's streams carry it (loki.ReadJobRun), else by the
// Job controller's pod names, which other pods can share (a DaemonSet's
// "<job>-<random>", a Job "<job>-<index>" for an Indexed Job); only the
// namespace, Job name, container, window and the --loki-cluster value reach it.
func (s *Server) handleLokiJobLogs(w http.ResponseWriter, r *http.Request) {
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	if !s.authorizeWorkloadLogRead(w, r, "jobs", namespace) || !s.lokiWithinRadar(w, r, namespace) {
		return
	}
	cache := k8s.GetResourceCache()
	if cache == nil || cache.Jobs() == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	job, err := cache.Jobs().Jobs(namespace).Get(name)
	if apierrors.IsNotFound(err) {
		s.writeError(w, http.StatusNotFound, "job "+namespace+"/"+name+" not found")
		return
	}
	if err != nil {
		log.Printf("[loki] Failed to get job %q/%q: %v", namespace, name, err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	q := r.URL.Query()
	var window loki.Window
	capped, ok := false, false
	if q.Get("start") != "" || q.Get("end") != "" {
		if window, err = loki.ParseWindow(q, time.Now()); err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else if window, capped, ok = jobRunWindow(job, time.Now()); !ok {
		s.writeError(w, http.StatusConflict, "job "+namespace+"/"+name+" has not started")
		return
	}
	limit, err := lokiLimit(q.Get("limit"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	client := connectionruntime.Capture(r.Context()).Loki
	labels, err := lokiLabels(r.Context(), client)
	if err != nil {
		s.writeLokiError(w, err)
		return
	}
	if reason := labels.HistoryReason(); reason != "" {
		s.writeError(w, http.StatusServiceUnavailable, reason)
		return
	}
	indexed := job.Spec.CompletionMode != nil && *job.Spec.CompletionMode == batchv1.IndexedCompletion
	lines, err := client.ReadJobRun(r.Context(), labels, namespace, name, indexed, q.Get("container"), window, limit)
	if err != nil {
		s.writeLokiError(w, err)
		return
	}
	if capped {
		lines.Notice = strings.TrimSpace(lines.Notice + " Only the run's newest 7 days are read.")
	}
	resp := lokiJobLogsResponse{Pods: []lokiJobPod{}, Logs: []lokiJobLine{}, Notice: lines.Notice, Source: "loki", Truncated: lines.Truncated, Limit: limit, Window: lokiWindow{window.Start, window.End}}
	containers := map[string]map[string]bool{}
	for _, l := range lines.Items {
		c := l.Container
		if c == "" {
			c = noContainerLabel
		}
		if containers[l.Pod] == nil {
			containers[l.Pod] = map[string]bool{}
		}
		containers[l.Pod][c] = true
		for _, text := range entryLines(l.Text) {
			resp.Logs = append(resp.Logs, lokiJobLine{Pod: l.Pod, Container: c, Timestamp: l.Time.Format(lokiTimeLayout), Content: text})
		}
	}
	template := templateContainers(job.Spec.Template.Spec)
	for pod, cs := range containers {
		p := lokiJobPod{Name: pod, Containers: []string{}}
		for _, t := range template {
			// Every template container stays listed, with or without lines in
			// this answer, so the viewer can switch to it (Loki's line limit
			// or a chosen container may have left it out). Not for a pod whose
			// streams carry no container label: it can only be read whole.
			if cs[t.Name] || lines.PodSplits[pod] {
				p.Containers = append(p.Containers, t.Name)
				p.ContainerStatuses = append(p.ContainerStatuses, t)
				delete(cs, t.Name)
			}
		}
		// Containers the template doesn't name (injected by a webhook) have no known role.
		var rest []string
		for c := range cs {
			rest = append(rest, c)
		}
		sort.Strings(rest)
		p.Containers = append(p.Containers, rest...)
		resp.Pods = append(resp.Pods, p)
	}
	sort.Slice(resp.Pods, func(i, j int) bool { return resp.Pods[i].Name < resp.Pods[j].Name })
	s.writeJSON(w, resp)
}

// templateContainers lists a pod template's containers in run order, init
// containers first, with their role.
func templateContainers(spec corev1.PodSpec) []podlogs.ContainerInfo {
	out := make([]podlogs.ContainerInfo, 0, len(spec.InitContainers)+len(spec.Containers))
	for _, c := range spec.InitContainers {
		out = append(out, podlogs.ContainerInfo{Name: c.Name, Init: true, Sidecar: c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways})
	}
	for _, c := range spec.Containers {
		out = append(out, podlogs.ContainerInfo{Name: c.Name})
	}
	return out
}

func lokiLimit(raw string) (int, error) {
	if raw == "" {
		return loki.DefaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, errors.New("limit must be a positive number")
	}
	return min(n, loki.DefaultLimit), nil
}

// lokiLabels connects if needed and returns the detected stream labels.
func lokiLabels(ctx context.Context, client *loki.Client) (loki.StreamLabels, error) {
	if labels, ok := client.Labels(); ok {
		return labels, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.EnsureConnected(ctx); err != nil {
		return loki.StreamLabels{}, err
	}
	labels, _ := client.Labels()
	return labels, nil
}

// writeLokiError: 429 when too many reads are running, 502 when Loki
// answered with an error (its message, redacted), 503 when Loki is off or
// unreachable.
func (s *Server) writeLokiError(w http.ResponseWriter, err error) {
	var upstream *loki.UpstreamError
	switch {
	case errors.Is(err, loki.ErrBusy):
		s.writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.As(err, &upstream):
		s.writeError(w, http.StatusBadGateway, "Loki answered: "+upstream.Message)
	case errors.Is(err, loki.ErrNotConfigured):
		s.writeError(w, http.StatusServiceUnavailable, "Loki is not connected")
	default:
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
	}
}

// entryLines splits a multi-line Loki entry (a stack trace); each line then
// carries the entry's time, so the viewer keeps them in place.
func entryLines(text string) []string {
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}
