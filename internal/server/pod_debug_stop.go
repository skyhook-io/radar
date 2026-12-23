package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/skyhook-io/radar/internal/auth"
)

// stopDebugContainerScript ends the container it runs in. That container can
// usually see the app's processes, and with hostPID the node's, so it signals
// a process only when two kernel records both place it in this container:
//
//   - Its mount namespace. Not enough alone: a debug container whose program
//     ran `nsenter -m` shares the app's or the node's, and exec follows it.
//   - Its cgroup. Not enough alone: an exiting process can report "/".
//
// NSpid shows that /proc lists the process namespace kill acts in. Under a
// /proc from another one, the same number is a different process.
//
// An interactive shell ignores TERM but not HUP. TERM goes first so that a
// tracer such as strace detaches from the app before its container ends.
const stopDebugContainerScript = `
cg() { c=; while read -r l; do c="$c$l;"; done < "/proc/$1/cgroup"; }
signal() {
  n=0
  for d in /proc/[0-9]*; do
    p=${d#/proc/}
    [ "$p" != "$$" ] && [ "$d/ns/mnt" -ef "/proc/$$/ns/mnt" ] && cg "$p" && [ "$c" = "$me" ] && kill "-$1" "$p" && n=$((n+1))
  done
}
own=; while read -r k v; do [ "$k" = NSpid: ] && own=$v; done < /proc/self/status
[ "$own" = "$$" ] && cg "$$" && me=$c && [ -n "$me" ] || exit 65
signal TERM; [ "$n" = 0 ] && exit 65
sleep 1; signal HUP
sleep 1; signal KILL
exit 0
`

const (
	stopDebugExitUnproven = 65
	stopDebugExecTimeout  = 10 * time.Second
	stopDebugOtherWays    = "To end it, exit its main program through kubectl attach, or delete the Pod."
)

var stopDebugConfirmTimeout = 15 * time.Second

// handleStopDebugContainer stops a running ephemeral container. Kubernetes has
// no call for that, so it runs a fixed script inside the container. It needs
// what a terminal there needs and allows nothing a terminal doesn't, in every
// run mode, including a shared Radar without sign-in.
func (s *Server) handleStopDebugContainer(w http.ResponseWriter, r *http.Request) {
	namespace, podName := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	var req struct {
		PodUID    types.UID `json:"uid"`
		Container string    `json:"container"`
	}
	if !s.decodePodDebugBody(w, r, &req) {
		return
	}
	if req.PodUID == "" || req.Container == "" {
		s.writeError(w, http.StatusBadRequest, "uid and container are required")
		return
	}
	client, config := s.getClientForRequest(r), s.getConfigForRequest(r)
	if client == nil || config == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}
	audit := auth.AuditActionDetails{Action: "stop_debug_container", Kind: "Pod", Namespace: namespace, Name: podName,
		DebugContainer: req.Container, Source: "ui", Outcome: "failed"}
	defer func() { auth.AuditLogAction(r, audit) }()

	state, err := debugContainerState(r.Context(), client, namespace, podName, req.PodUID, req.Container)
	if err != nil {
		s.writeStopDebugError(w, err)
		return
	}
	if state.Running == nil {
		s.writeError(w, http.StatusConflict, fmt.Sprintf("%s is not running.", req.Container))
		return
	}

	execCtx, cancel := context.WithTimeout(r.Context(), stopDebugExecTimeout)
	execErr := s.runPodExec(execCtx, client, config, namespace, podName, req.Container,
		[]string{"/bin/sh", "-c", stopDebugContainerScript}, nil, io.Discard, io.Discard)
	cancel()
	var exit k8sexec.CodeExitError
	exited := errors.As(execErr, &exit)
	switch {
	case isExecForbidden(execErr):
		audit.Outcome = "denied"
		s.writeError(w, http.StatusForbidden, fmt.Sprintf("Stopping a debug container needs permission to exec into the Pod: %v", execErr))
		return
	case exited && exit.Code == 127, execErr != nil && isShellMissing(execErr.Error()):
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar can't stop %s because its image has no shell. %s", req.Container, stopDebugOtherWays))
		return
	case exited && exit.Code == stopDebugExitUnproven:
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar stopped nothing: it couldn't prove which processes belong to %s. %s", req.Container, stopDebugOtherWays))
		return
	}

	// The script dies with its container, so its result says nothing. Only
	// Kubernetes reporting the container as ended counts.
	for deadline := time.Now().Add(stopDebugConfirmTimeout); ; {
		state, err = debugContainerState(r.Context(), client, namespace, podName, req.PodUID, req.Container)
		if err == nil && state.Terminated != nil {
			audit.Outcome = "success"
			s.writeJSON(w, map[string]string{"container": req.Container, "status": "terminated"})
			return
		}
		if time.Now().After(deadline) || r.Context().Err() != nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		audit.Outcome = "unknown"
		s.writeStopDebugError(w, err)
		return
	}
	reason := "its main program ignored the stop signals."
	if execErr != nil && !exited {
		reason = fmt.Sprintf("the stop command failed: %v.", execErr)
	}
	log.Printf("[exec] Debug container %s in %s/%s did not stop: %v", req.Container, namespace, podName, execErr)
	s.writeError(w, http.StatusConflict, fmt.Sprintf("%s is still running: %s %s", req.Container, reason, stopDebugOtherWays))
}

// debugContainerState reads the container's state from Kubernetes. It fails for
// a replaced Pod and for a container that is not a debug container.
func debugContainerState(ctx context.Context, client kubernetes.Interface, namespace, podName string, uid types.UID, container string) (state corev1.ContainerState, err error) {
	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return state, err
	}
	if pod.UID != uid {
		return state, &apierrors.StatusError{ErrStatus: metav1.Status{Code: http.StatusConflict, Message: "The Pod was replaced since you opened it. Reopen it and try again."}}
	}
	if !slices.ContainsFunc(pod.Spec.EphemeralContainers, func(c corev1.EphemeralContainer) bool { return c.Name == container }) {
		return state, apierrors.NewBadRequest(fmt.Sprintf("%s is not a debug container of this Pod", container))
	}
	for _, status := range pod.Status.EphemeralContainerStatuses {
		if status.Name == container {
			state = status.State
		}
	}
	return state, nil
}

func (s *Server) writeStopDebugError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var api apierrors.APIStatus
	if errors.As(err, &api) && api.Status().Code >= 400 && api.Status().Code < 500 {
		status = int(api.Status().Code)
	}
	s.writeError(w, status, err.Error())
}
