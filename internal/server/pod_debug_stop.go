package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/integration"
)

// stopDebugContainerScript ends the container it runs in. That container can
// usually see the app's processes, and with hostPID the node's, so it signals
// a process only when two kernel records both place it in this container:
//
//   - Its mount namespace. Not enough alone: a debug container whose program
//     ran `nsenter -m` shares the app's or the node's, and exec follows it.
//   - Its cgroup. Not enough alone: an exiting process can report "/".
//
// That program could have joined the app's cgroup too, and exec can follow it
// there as well. Entering the app's mount namespace needs CAP_SYS_ADMIN (bit 21
// of CapBnd) over it, so where that is possible the cgroup must also name this
// container, whose ID is $1.
//
// NSpid shows that /proc lists the process namespace kill acts in. Under a
// /proc from another one, the same number is a different process.
//
// A debugger that dies without detaching leaves its breakpoints in the app, which
// then crashes on them. So nothing is signalled while this container traces a
// thread outside it. The kernel records tracing per thread, not per process.
//
// An interactive shell ignores TERM but not HUP.
const stopDebugContainerScript = `
cg() { c=; while read -r l; do c="$c$l;"; done < "/proc/$1/cgroup"; }
signal() {
  n=0
  for d in /proc/[0-9]*; do
    p=${d#/proc/}
    [ "$p" != "$$" ] && [ "$d/ns/mnt" -ef "/proc/$$/ns/mnt" ] && cg "$p" && [ "$c" = "$me" ] && kill "-$1" "$p" && n=$((n+1))
  done
}
own=; cap=
while read -r k v; do case $k in NSpid:) own=$v;; CapBnd:) cap=$v;; esac; done < /proc/self/status
[ "$own" = "$$" ] && cg "$$" && me=$c && [ -n "$me" ] || exit 65
case $cap in
  *[014589cd]?????) ;;
  *) case $me in *"${1:-no ID}"*) ;; *) exit 65;; esac;;
esac
for d in /proc/[0-9]*/task/[0-9]*; do
  t=0; while read -r k v; do [ "$k" = TracerPid: ] && t=$v && break; done < "$d/status"
  [ "$t" != 0 ] && cg "$t" && [ "$c" = "$me" ] && cg "${d#/proc/}" && [ "$c" != "$me" ] && exit 66
done
signal TERM; [ "$n" = 0 ] && exit 65
sleep 1; signal HUP
sleep 1; signal KILL
exit 0
`

const (
	stopDebugExitUnproven = 65
	stopDebugExitTracing  = 66
	stopDebugExecTimeout  = 10 * time.Second
	stopDebugOtherWays    = "To end it, exit its main program through kubectl attach, or delete the Pod, which also ends the app in it."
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
		writeActionUnavailable(w, "cluster client not available — check cluster connection")
		return
	}
	audit := auth.AuditActionDetails{Action: "stop_debug_container", Kind: "Pod", Namespace: namespace, Name: podName,
		DebugContainer: req.Container, Source: "ui", Outcome: "failed"}
	defer func() { auth.AuditLogAction(r, audit) }()

	target, err := debugContainerStatus(r.Context(), client, namespace, podName, req.PodUID, req.Container)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case apierrors.IsForbidden(err):
			status, audit.Outcome = http.StatusForbidden, "denied"
		case apierrors.IsNotFound(err), apierrors.IsConflict(err), apierrors.IsBadRequest(err):
			var api apierrors.APIStatus
			errors.As(err, &api)
			status = int(api.Status().Code)
		default:
			log.Printf("[exec] Failed to read the Pod of debug container %s/%s/%s: %v", namespace, podName, req.Container, err)
			// Without the code the UI reads a 5xx as a stop that may have happened.
			s.writeErrorFields(w, status, err.Error(), map[string]string{"code": integration.ActionCodeUnavailable})
			return
		}
		s.writeError(w, status, err.Error())
		return
	}
	if target.State.Running == nil {
		s.writeError(w, http.StatusConflict, fmt.Sprintf("%s is not running.", req.Container))
		return
	}

	_, id, _ := strings.Cut(target.ContainerID, "://")
	execCtx, cancel := context.WithTimeout(r.Context(), stopDebugExecTimeout)
	execErr := s.runPodExec(execCtx, client, config, namespace, podName, req.Container,
		[]string{"/bin/sh", "-c", stopDebugContainerScript, "sh", id}, nil, io.Discard, io.Discard)
	cancel()
	var exit k8sexec.CodeExitError
	exited := errors.As(execErr, &exit)
	switch {
	case isExecForbidden(execErr):
		audit.Outcome = "denied"
		s.writeError(w, http.StatusForbidden, fmt.Sprintf("Radar stopped nothing: Kubernetes refused to run the stop command in the Pod: %v", execErr))
		return
	case exited && (exit.Code == 126 || exit.Code == 127), execErr != nil && isShellMissing(execErr.Error()):
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar can't stop %s because its image has no shell. %s", req.Container, stopDebugOtherWays))
		return
	case exited && exit.Code == stopDebugExitUnproven:
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar stopped nothing: it couldn't tell which processes belong to %s. %s", req.Container, stopDebugOtherWays))
		return
	case exited && exit.Code == stopDebugExitTracing:
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar stopped nothing: a debugger or tracer in %s is attached to the app, and ending it now could crash the app. Quit it, then try again.", req.Container))
		return
	case upgradeRefusal(execErr) != "":
		s.writeError(w, http.StatusConflict, fmt.Sprintf("Radar stopped nothing: it couldn't run a command in %s: %v", req.Container, execErr))
		return
	}

	// The script dies with its container, so its result says nothing. Only
	// Kubernetes reporting the container as terminated counts.
	for deadline := time.Now().Add(stopDebugConfirmTimeout); ; {
		target, err = debugContainerStatus(r.Context(), client, namespace, podName, req.PodUID, req.Container)
		if err == nil && target.State.Terminated != nil {
			audit.Outcome = "success"
			s.writeJSON(w, map[string]string{"container": req.Container, "status": "terminated"})
			return
		}
		if time.Now().After(deadline) || r.Context().Err() != nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Printf("[exec] Debug container %s in %s/%s not confirmed as stopped: exec: %v, read: %v", req.Container, namespace, podName, execErr, err)
	if err == nil && execErr == nil {
		s.writeError(w, http.StatusConflict, fmt.Sprintf("%s is still running. Its main program may ignore stop signals; Radar may have ended other programs and terminals in it. %s", req.Container, stopDebugOtherWays))
		return
	}
	audit.Outcome = "unknown"
	reason := "Kubernetes has not reported that it ended"
	if err != nil {
		reason = "Radar could not read the Pod: " + err.Error()
	}
	s.writeError(w, http.StatusGatewayTimeout, fmt.Sprintf("Radar tried to stop %s, but %s.", req.Container, reason))
}

// debugContainerStatus reads the container's status from Kubernetes. It fails
// for a replaced Pod and for a container that is not a debug container.
func debugContainerStatus(ctx context.Context, client kubernetes.Interface, namespace, podName string, uid types.UID, container string) (status corev1.ContainerStatus, err error) {
	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return status, err
	}
	if pod.UID != uid {
		return status, &apierrors.StatusError{ErrStatus: metav1.Status{Code: http.StatusConflict, Reason: metav1.StatusReasonConflict, Message: "The Pod was replaced since you opened it. Reopen it and try again."}}
	}
	if !slices.ContainsFunc(pod.Spec.EphemeralContainers, func(c corev1.EphemeralContainer) bool { return c.Name == container }) {
		return status, apierrors.NewBadRequest(fmt.Sprintf("%s is not a debug container of this Pod", container))
	}
	if i := slices.IndexFunc(pod.Status.EphemeralContainerStatuses, func(c corev1.ContainerStatus) bool { return c.Name == container }); i >= 0 {
		status = pod.Status.EphemeralContainerStatuses[i]
	}
	return status, nil
}
