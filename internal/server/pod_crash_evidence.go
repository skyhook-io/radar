package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/podlogs"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
)

const (
	crashEvidenceTailLines          int64 = 500
	crashEvidenceKeepBytes          int64 = 256 * 1024
	crashEvidenceMaxStreamBytes     int64 = 1024 * 1024
	crashEvidenceTimeout                  = 3 * time.Second
	crashEvidenceMaxContainers            = 4
	crashEvidenceMaxConcurrentReads       = 8
	crashEvidenceMaxExcerptRunes          = 320
)

const (
	crashEvidenceStatusOK          = "ok"
	crashEvidenceStatusEmpty       = "empty"
	crashEvidenceStatusUnavailable = "unavailable"
	crashEvidenceStatusTooLarge    = "too_large"
	crashEvidenceStatusError       = "error"

	crashEvidenceSourcePrevious = "previous"
	crashEvidenceSourceCurrent  = "current"
)

// PodCrashEvidenceResponse is returned by GET /api/pods/{namespace}/{name}/crash-evidence.
type PodCrashEvidenceResponse struct {
	PodName   string `json:"podName"`
	Namespace string `json:"namespace"`
	// PodUID identifies the exact Pod instance inspected so clients can reject
	// stale evidence if the Pod was replaced under the same name.
	PodUID string `json:"podUID"`
	// Containers lists all selectable container names on the Pod (init
	// containers first, then main containers, each in spec order), matching
	// the Logs viewer selector so callers without the Pod spec can open full
	// logs directly.
	Containers     []string `json:"containers"`
	InitContainers []string `json:"initContainers,omitempty"`
	// Evidence holds analyzed crash-log evidence for eligible failing
	// containers (init containers first, then main containers, in spec order,
	// capped at 4). Always serialized as a JSON array ([]), never null.
	Evidence []ContainerCrashEvidence `json:"evidence"`
	// Truncated is true when more than 4 eligible failing containers existed
	// on the Pod and only the first 4 in selector order were analyzed.
	Truncated bool `json:"truncated,omitempty"`
}

// ContainerCrashEvidence is the bounded, secret-redacted crash-log analysis for
// one eligible failing container on a Pod.
type ContainerCrashEvidence struct {
	Container string `json:"container"`
	// LogSource names the container run inspected ("previous" or "current").
	// Populated on every entry (including empty/unavailable/too_large/error) so
	// callers can describe and open the exact run inspected.
	LogSource string `json:"logSource"`
	// RestartCount from Pod status when analyzed (always emitted, including 0
	// on failed Jobs, so clients can match evidence to the displayed run).
	RestartCount int32 `json:"restartCount"`
	// FinishedAt is the RFC 3339 timestamp of the termination being explained
	// when reported by Kubernetes.
	FinishedAt string `json:"finishedAt,omitempty"`
	// ExitCode is the exit code of the termination being explained when
	// reported by Kubernetes (0 is emitted explicitly; omitted only when no
	// termination state was present).
	ExitCode *int32 `json:"exitCode,omitempty"`
	// Reason is the termination reason when present, else the waiting reason
	// (e.g. "CrashLoopBackOff"), or omitted when neither was reported.
	Reason string `json:"reason,omitempty"`
	// Status is the post-cleanup outcome: "ok" (non-empty logLine and
	// logLineSelection set), "empty" (read succeeded but produced no displayable
	// text after ANSI/whitespace cleanup), "unavailable" (kubelet reported no
	// previous run, logs unavailable, or the Pod/run changed mid-read),
	// "too_large" (log exceeded inline preview bounds; full logs may still be
	// viewable directly), or "error" (retryable timeout or cluster read failure;
	// authorization failures return HTTP 403).
	Status           string `json:"status"`
	LogLine          string `json:"logLine,omitempty"`
	LogLineSelection string `json:"logLineSelection,omitempty"`
}

type crashTermIdentity struct {
	present     bool
	containerID string
	finishedAt  int64
}

type crashRunIdentity struct {
	restartCount int32
	term         crashTermIdentity
}

type crashEvidenceTarget struct {
	container    string
	isInit       bool
	logSource    string
	restartCount int32
	finishedAt   string
	exitCode     *int32
	reason       string
	identity     crashRunIdentity
}

func (s *Server) crashEvidenceReadSlots() chan struct{} {
	s.crashEvidenceReadsOnce.Do(func() {
		s.crashEvidenceReads = make(chan struct{}, crashEvidenceMaxConcurrentReads)
	})
	return s.crashEvidenceReads
}

// handlePodCrashEvidence serves GET /api/pods/{namespace}/{name}/crash-evidence.
//
// Reads bounded previous/current logs for eligible actively-failing containers
// on one Pod, normalizes carriage returns and strips ANSI escapes before
// running pkg/logs.AnalyzeLogs (which redacts secrets unconditionally), and
// verifies best-effort against the Pod cache that the Pod UID and container
// run did not change mid-read.
func (s *Server) handlePodCrashEvidence(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	podName := chi.URLParam(r, "name")

	conn := k8s.BoundOrCurrent(r.Context())
	if failure := outsideNamespacePin(conn, namespace); failure != nil {
		s.writeReadFailure(w, "Pod", failure, nil)
		return
	}
	if allowed := s.getUserNamespaces(r, []string{namespace}); readscope.NoNamespaceAccess(allowed) {
		s.writeError(w, http.StatusForbidden, "no access to namespace "+namespace)
		return
	}
	if !s.authorizePodLogRead(w, r, namespace) {
		return
	}

	client := s.getClientForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}
	podLister := cache.Pods()
	if podLister == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Pod cache not available")
		return
	}

	pod, err := podLister.Pods(namespace).Get(podName)
	if err != nil {
		s.writeError(w, http.StatusNotFound, fmt.Sprintf("Pod not found: %v", err))
		return
	}

	containers, initContainers := podSelectorContainers(pod)
	targets, truncated := selectCrashEvidenceTargets(pod, time.Now())

	w.Header().Set("Cache-Control", "no-store")
	if len(targets) == 0 {
		s.writeJSON(w, PodCrashEvidenceResponse{
			PodName:        podName,
			Namespace:      namespace,
			PodUID:         string(pod.UID),
			Containers:     containers,
			InitContainers: initContainers,
			Evidence:       []ContainerCrashEvidence{},
		})
		return
	}

	// Start the deadline before waiting on the server-wide kubelet read semaphore
	// so queueing never extends request latency beyond crashEvidenceTimeout.
	readCtx, cancel := context.WithTimeout(r.Context(), crashEvidenceTimeout)
	defer cancel()

	slots := s.crashEvidenceReadSlots()
	evidence := make([]ContainerCrashEvidence, len(targets))
	forbidden := make([]bool, len(targets))

	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, tgt crashEvidenceTarget) {
			defer wg.Done()
			entry := ContainerCrashEvidence{
				Container:    tgt.container,
				LogSource:    tgt.logSource,
				RestartCount: tgt.restartCount,
				FinishedAt:   tgt.finishedAt,
				ExitCode:     tgt.exitCode,
				Reason:       tgt.reason,
				Status:       crashEvidenceStatusError,
			}
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("[crash-evidence] panic analyzing %s/%s container %s: %v\n%s", namespace, podName, tgt.container, rec, debug.Stack())
					entry.Status = crashEvidenceStatusError
					entry.LogLine = ""
					entry.LogLineSelection = ""
					evidence[idx] = entry
				}
			}()

			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-readCtx.Done():
				if r.Context().Err() == nil {
					log.Printf("[crash-evidence] read slot timeout for %s/%s container %s", namespace, podName, tgt.container)
				}
				evidence[idx] = entry
				return
			}

			raw, overflowed, err := fetchCrashEvidenceLogBytes(readCtx, client, namespace, podName, tgt.container, tgt.logSource == crashEvidenceSourcePrevious)
			if err != nil {
				if apierrors.IsForbidden(err) {
					forbidden[idx] = true
					return
				}
				if errors.Is(err, k8score.ErrLogsUnavailable) || podlogs.IsNoPreviousRun(err) || podlogs.IsContainerNotStarted(err) {
					entry.Status = crashEvidenceStatusUnavailable
				} else {
					if r.Context().Err() == nil {
						log.Printf("[crash-evidence] failed to read %s logs for %s/%s container %s: %v", tgt.logSource, namespace, podName, tgt.container, err)
					}
					entry.Status = crashEvidenceStatusError
				}
				evidence[idx] = entry
				return
			}
			if overflowed {
				entry.Status = crashEvidenceStatusTooLarge
				evidence[idx] = entry
				return
			}

			status, line, selection := analyzeCrashLogBytes(raw)
			entry.Status = status
			entry.LogLine = line
			entry.LogLineSelection = selection
			evidence[idx] = entry
		}(i, target)
	}
	wg.Wait()

	for _, isForbidden := range forbidden {
		if isForbidden {
			s.writeError(w, http.StatusForbidden, "no access to pod logs in namespace "+namespace+": requires get pods/log")
			return
		}
	}

	allRetryableErrors := true
	for _, ev := range evidence {
		if ev.Status != crashEvidenceStatusError {
			allRetryableErrors = false
			break
		}
	}
	if allRetryableErrors {
		s.writeError(w, http.StatusServiceUnavailable, "Failed to read container crash logs")
		return
	}

	// Best-effort post-read verification against the captured Pod lister:
	// reject missing Pods, recreated Pods (UID change), or containers whose
	// restart count / termination identity moved during the kubelet read so
	// metadata and log lines never describe different runs. Informer lag
	// remains possible because Kubernetes pods/log carries no UID or
	// containerID precondition.
	afterPod, _ := podLister.Pods(namespace).Get(podName)
	validatePostReadCrashEvidence(afterPod, pod.UID, targets, evidence)

	s.writeJSON(w, PodCrashEvidenceResponse{
		PodName:        podName,
		Namespace:      namespace,
		PodUID:         string(pod.UID),
		Containers:     containers,
		InitContainers: initContainers,
		Evidence:       evidence,
		Truncated:      truncated,
	})
}

// podSelectorContainers returns all selectable container names in init-then-main
// spec order (matching getLogContainerNames and internal/podlogs), plus the
// init container subset.
func podSelectorContainers(pod *corev1.Pod) (containers []string, initContainers []string) {
	containers = make([]string, 0, len(pod.Spec.InitContainers)+len(pod.Spec.Containers))
	for _, c := range pod.Spec.InitContainers {
		initContainers = append(initContainers, c.Name)
		containers = append(containers, c.Name)
	}
	for _, c := range pod.Spec.Containers {
		containers = append(containers, c.Name)
	}
	return containers, initContainers
}

// selectCrashEvidenceTargets selects actively failing containers on pod in
// deterministic init-then-main spec order, capped at crashEvidenceMaxContainers.
//
// Excludes deleting/Succeeded pods, OOMKilled terminations (on the termination
// being explained), clean exit-0 completions (except active exit-0 restart
// loops), and native sidecars stopped cleanly after main containers finish.
func selectCrashEvidenceTargets(pod *corev1.Pod, now time.Time) ([]crashEvidenceTarget, bool) {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded {
		return nil, false
	}

	activeCrashLoops := make(map[string]bool)
	for _, cs := range health.ActiveCrashLoopContainerStatuses(pod, now) {
		activeCrashLoops[cs.Name] = true
	}
	activeLoopContainer, hasActiveLoop := k8s.ActiveRestartLoopContainer(pod, now)

	nativeSidecars := make(map[string]bool)
	for _, c := range pod.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			nativeSidecars[c.Name] = true
		}
	}
	mainDone := podMainContainersTerminated(pod)

	initStatusByName := indexContainerStatuses(pod.Status.InitContainerStatuses)
	mainStatusByName := indexContainerStatuses(pod.Status.ContainerStatuses)

	var targets []crashEvidenceTarget
	consider := func(name string, isInit bool, statusMap map[string]corev1.ContainerStatus) {
		cs, ok := statusMap[name]
		if !ok {
			return
		}
		if isInit && nativeSidecars[name] && cs.State.Terminated != nil && mainDone {
			// Kubelet terminates native sidecars (often SIGKILL/137) after all
			// main containers finish; not a crash.
			return
		}
		target, eligible := buildCrashEvidenceTarget(cs, isInit, activeCrashLoops[name], hasActiveLoop && name == activeLoopContainer)
		if eligible {
			targets = append(targets, target)
		}
	}

	for _, c := range pod.Spec.InitContainers {
		consider(c.Name, true, initStatusByName)
	}
	for _, c := range pod.Spec.Containers {
		consider(c.Name, false, mainStatusByName)
	}

	if len(targets) > crashEvidenceMaxContainers {
		return targets[:crashEvidenceMaxContainers], true
	}
	return targets, false
}

func buildCrashEvidenceTarget(cs corev1.ContainerStatus, isInit, inActiveCrashLoop, isActiveLoop bool) (crashEvidenceTarget, bool) {
	if term := cs.State.Terminated; term != nil {
		if term.Reason == "OOMKilled" {
			return crashEvidenceTarget{}, false
		}
		if term.ExitCode == 0 && term.Reason != "Error" && !isActiveLoop {
			return crashEvidenceTarget{}, false
		}
		return newCrashTarget(cs, isInit, crashEvidenceSourceCurrent, term, term.Reason), true
	}

	lastTerm := cs.LastTerminationState.Terminated
	if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
		if lastTerm != nil && lastTerm.Reason == "OOMKilled" {
			return crashEvidenceTarget{}, false
		}
		reason := "CrashLoopBackOff"
		if lastTerm != nil && lastTerm.Reason != "" {
			reason = lastTerm.Reason
		}
		return newCrashTarget(cs, isInit, crashEvidenceSourcePrevious, lastTerm, reason), true
	}

	if inActiveCrashLoop || isActiveLoop {
		if lastTerm != nil && lastTerm.Reason == "OOMKilled" {
			return crashEvidenceTarget{}, false
		}
		reason := ""
		if lastTerm != nil {
			reason = lastTerm.Reason
		}
		return newCrashTarget(cs, isInit, crashEvidenceSourcePrevious, lastTerm, reason), true
	}

	return crashEvidenceTarget{}, false
}

func newCrashTarget(cs corev1.ContainerStatus, isInit bool, logSource string, term *corev1.ContainerStateTerminated, reason string) crashEvidenceTarget {
	var exitCode *int32
	var finishedAt string
	if term != nil {
		code := term.ExitCode
		exitCode = &code
		if !term.FinishedAt.IsZero() {
			finishedAt = term.FinishedAt.UTC().Format(time.RFC3339)
		}
	}
	return crashEvidenceTarget{
		container:    cs.Name,
		isInit:       isInit,
		logSource:    logSource,
		restartCount: cs.RestartCount,
		finishedAt:   finishedAt,
		exitCode:     exitCode,
		reason:       reason,
		identity: crashRunIdentity{
			restartCount: cs.RestartCount,
			term:         termIdentityOf(term),
		},
	}
}

func termIdentityOf(term *corev1.ContainerStateTerminated) crashTermIdentity {
	if term == nil {
		return crashTermIdentity{}
	}
	var finished int64
	if !term.FinishedAt.IsZero() {
		finished = term.FinishedAt.UnixNano()
	}
	return crashTermIdentity{
		present:     true,
		containerID: term.ContainerID,
		finishedAt:  finished,
	}
}

func podMainContainersTerminated(pod *corev1.Pod) bool {
	if len(pod.Spec.Containers) == 0 {
		return false
	}
	statusByName := indexContainerStatuses(pod.Status.ContainerStatuses)
	for _, c := range pod.Spec.Containers {
		cs, ok := statusByName[c.Name]
		if !ok || cs.State.Terminated == nil {
			return false
		}
	}
	return true
}

func indexContainerStatuses(statuses []corev1.ContainerStatus) map[string]corev1.ContainerStatus {
	out := make(map[string]corev1.ContainerStatus, len(statuses))
	for _, cs := range statuses {
		out[cs.Name] = cs
	}
	return out
}

func validatePostReadCrashEvidence(afterPod *corev1.Pod, expectedUID types.UID, targets []crashEvidenceTarget, evidence []ContainerCrashEvidence) {
	if afterPod == nil || afterPod.UID != expectedUID || afterPod.DeletionTimestamp != nil || afterPod.Status.Phase == corev1.PodSucceeded {
		for i := range evidence {
			if evidence[i].Status == crashEvidenceStatusOK || evidence[i].Status == crashEvidenceStatusEmpty {
				evidence[i].Status = crashEvidenceStatusUnavailable
				evidence[i].LogLine = ""
				evidence[i].LogLineSelection = ""
			}
		}
		return
	}

	initStatus := indexContainerStatuses(afterPod.Status.InitContainerStatuses)
	mainStatus := indexContainerStatuses(afterPod.Status.ContainerStatuses)
	for i, tgt := range targets {
		if evidence[i].Status != crashEvidenceStatusOK && evidence[i].Status != crashEvidenceStatusEmpty {
			continue
		}
		statusMap := mainStatus
		if tgt.isInit {
			statusMap = initStatus
		}
		cs, ok := statusMap[tgt.container]
		if !ok || !matchesCrashRunIdentity(cs, tgt.logSource, tgt.identity) {
			evidence[i].Status = crashEvidenceStatusUnavailable
			evidence[i].LogLine = ""
			evidence[i].LogLineSelection = ""
		}
	}
}

func matchesCrashRunIdentity(cs corev1.ContainerStatus, logSource string, want crashRunIdentity) bool {
	if cs.RestartCount != want.restartCount {
		return false
	}
	var term *corev1.ContainerStateTerminated
	if logSource == crashEvidenceSourceCurrent {
		term = cs.State.Terminated
	} else {
		term = cs.LastTerminationState.Terminated
	}
	return termIdentityOf(term) == want.term
}

func fetchCrashEvidenceLogBytes(ctx context.Context, client kubernetes.Interface, namespace, podName, container string, previous bool) ([]byte, bool, error) {
	tailLines := crashEvidenceTailLines
	// Omit LimitBytes so Kubernetes does not truncate from the newest end of
	// the 500-line tail; readTailBounded keeps the newest 256 KiB and bounds
	// total bytes read to 1 MiB.
	stream, err := k8score.GetContainerLogs(ctx, client, namespace, podName, container, k8score.LogOptions{
		TailLines:  &tailLines,
		Previous:   previous,
		Timestamps: false,
	})
	if err != nil {
		return nil, false, err
	}
	defer stream.Close()

	data, overflowed, err := readTailBounded(stream, crashEvidenceKeepBytes, crashEvidenceMaxStreamBytes)
	if err != nil {
		return nil, false, err
	}
	return data, overflowed, nil
}

// readTailBounded reads up to maxStreamBytes from r while retaining only the
// newest keepBytes. If r yields more than maxStreamBytes bytes (so EOF cannot
// be reached within budget), overflowed is true and callers must not analyze a
// partial prefix. When EOF is reached after exceeding keepBytes, bytes up to
// and including the first newline are dropped so analysis never receives a
// split leading line or half-cut secret.
func readTailBounded(r io.Reader, keepBytes, maxStreamBytes int64) ([]byte, bool, error) {
	var total int64
	clippedHead := false
	buf := make([]byte, 0, min(keepBytes, 32*1024))
	chunk := make([]byte, 32*1024)

	for {
		n, err := r.Read(chunk)
		if n > 0 {
			total += int64(n)
			if total > maxStreamBytes {
				return nil, true, nil
			}
			buf = append(buf, chunk[:n]...)
			if int64(len(buf)) > 2*keepBytes {
				clippedHead = true
				trim := int64(len(buf)) - keepBytes
				copy(buf, buf[trim:])
				buf = buf[:keepBytes]
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, err
		}
	}

	if int64(len(buf)) > keepBytes {
		clippedHead = true
		buf = buf[int64(len(buf))-keepBytes:]
	}
	if clippedHead {
		nl := bytes.IndexByte(buf, '\n')
		if nl < 0 || nl+1 >= len(buf) {
			// A single line longer than keepBytes cannot be safely parsed
			// without risking a split JSON record or split credential.
			return nil, true, nil
		}
		buf = buf[nl+1:]
	}
	return buf, false, nil
}

func analyzeCrashLogBytes(raw []byte) (status, logLine, selection string) {
	if k8score.IsLogsUnavailableNotice(string(raw)) {
		return crashEvidenceStatusUnavailable, "", ""
	}
	// Normalize CRLF / bare CR and strip ANSI CSI+OSC escapes BEFORE AnalyzeLogs
	// so neither terminal formatting nor carriage returns can hide a credential
	// from Stage 0 redaction or be stripped post-redaction to reassemble one.
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleanRaw := radarlogs.StripANSI(normalized)
	analysis := radarlogs.AnalyzeLogs(cleanRaw)
	line := strings.TrimSpace(analysis.CrashLine)
	if line == "" {
		return crashEvidenceStatusEmpty, "", ""
	}
	excerpt := strings.TrimSpace(radarlogs.CrashExcerptWithAnchor(line, analysis.CrashAnchor, crashEvidenceMaxExcerptRunes))
	if excerpt == "" {
		return crashEvidenceStatusEmpty, "", ""
	}
	return crashEvidenceStatusOK, excerpt, analysis.CrashLineKind
}
