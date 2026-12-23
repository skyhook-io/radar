package k8score

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/kubernetes"
)

// DefaultDebugImage is the default image for ephemeral debug containers.
const DefaultDebugImage = "busybox:latest"

const defaultDebugRunAsUser int64 = 65532

// DebugProfile names the permissions an ephemeral debug container asks for.
type DebugProfile string

const (
	// DebugProfileAutomatic adds no security settings, and retries with the
	// restricted ones when Pod Security requires them.
	DebugProfileAutomatic DebugProfile = ""
	// DebugProfileGeneral runs as root with SYS_PTRACE.
	DebugProfileGeneral DebugProfile = "general"
	// DebugProfileRestricted meets the restricted Pod Security Standard.
	DebugProfileRestricted DebugProfile = "restricted"
)

// EphemeralContainerOptions configures debug container creation.
type EphemeralContainerOptions struct {
	Namespace       string
	PodName         string
	TargetContainer string       // Container to share process namespace with
	Image           string       // Debug image (default: busybox:latest)
	PodUID          types.UID    // When provided, only the reviewed Pod may be updated.
	ContainerName   string       // Name for ephemeral container (auto-generated if empty)
	Profile         DebugProfile // Permissions to ask for (default: automatic)
}

// CreateEphemeralContainer adds an ephemeral debug container to a pod. When the
// update fails, it returns the container it tried to add along with the error.
func CreateEphemeralContainer(ctx context.Context, client kubernetes.Interface, opts EphemeralContainerOptions) (*corev1.EphemeralContainer, error) {
	if client == nil {
		return nil, fmt.Errorf("kubernetes client not initialized")
	}
	if opts.Image == "" {
		opts.Image = DefaultDebugImage
	}
	if opts.ContainerName == "" {
		opts.ContainerName = "debug-" + string(uuid.NewUUID())
	}

	pod, err := client.CoreV1().Pods(opts.Namespace).Get(ctx, opts.PodName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get pod: %w", err)
	}

	securityContext, err := debugProfileSecurityContext(pod, opts.TargetContainer, opts.Profile)
	if err != nil {
		return nil, err
	}
	ec := newEphemeralContainer(opts, securityContext)
	updateErr := updateEphemeralContainer(ctx, client, pod, ec, opts.PodUID)
	// A chosen profile is sent once: a weaker container would not do what the
	// user chose it for, and its entry can't be removed from the Pod.
	if opts.Profile == DebugProfileAutomatic && updateErr != nil && isRestrictedPodSecurityError(updateErr) {
		pod, err = client.CoreV1().Pods(opts.Namespace).Get(ctx, opts.PodName, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to get pod: %w", err)
		}
		securityContext = debugContainerSecurityContext(pod, opts.TargetContainer)
		if securityContext != nil {
			ec = newEphemeralContainer(opts, securityContext)
			updateErr = updateEphemeralContainer(ctx, client, pod, ec, opts.PodUID)
		}
	}
	if updateErr != nil {
		return &ec, fmt.Errorf("failed to create ephemeral container: %w", updateErr)
	}

	return &ec, nil
}

func newEphemeralContainer(opts EphemeralContainerOptions, securityContext *corev1.SecurityContext) corev1.EphemeralContainer {
	return corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:                     opts.ContainerName,
			Image:                    opts.Image,
			ImagePullPolicy:          corev1.PullIfNotPresent,
			Stdin:                    true,
			TTY:                      true,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			SecurityContext:          securityContext,
		},
		TargetContainerName: opts.TargetContainer,
	}
}

func updateEphemeralContainer(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod, ec corev1.EphemeralContainer, uid types.UID) error {
	if uid != "" {
		if pod.UID != uid {
			return apierrors.NewConflict(corev1.Resource("pods"), pod.Name, fmt.Errorf("the Pod was replaced; reopen its details to debug the new Pod"))
		}
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !runningDebugTarget(pod, ec.TargetContainerName) {
			return apierrors.NewConflict(corev1.Resource("pods"), pod.Name, fmt.Errorf("the Pod or target container %q is no longer running", ec.TargetContainerName))
		}
	}
	updated := pod.DeepCopy()
	updated.Spec.EphemeralContainers = append(updated.Spec.EphemeralContainers, ec)
	_, err := client.CoreV1().Pods(updated.Namespace).UpdateEphemeralContainers(
		ctx,
		updated.Name,
		updated,
		metav1.UpdateOptions{},
	)
	return err
}

func runningDebugTarget(pod *corev1.Pod, target string) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == target && status.State.Running != nil {
			return true
		}
	}
	for _, container := range pod.Spec.InitContainers {
		if container.Name == target && container.RestartPolicy != nil && *container.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			for _, status := range pod.Status.InitContainerStatuses {
				if status.Name == target && status.State.Running != nil {
					return true
				}
			}
		}
	}
	return false
}

func isRestrictedPodSecurityError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "violates PodSecurity") && strings.Contains(msg, "restricted")
}

func debugProfileSecurityContext(pod *corev1.Pod, targetContainer string, profile DebugProfile) (*corev1.SecurityContext, error) {
	if profile == DebugProfileAutomatic {
		return nil, nil
	}
	if pod.Spec.OS != nil && pod.Spec.OS.Name == corev1.Windows {
		return nil, apierrors.NewBadRequest("debug profiles apply to Linux Pods only")
	}
	switch profile {
	case DebugProfileGeneral:
		// Root even when the Pod sets another user: added capabilities have no
		// effect for a non-root process.
		root := int64(0)
		return &corev1.SecurityContext{
			RunAsUser:    &root,
			RunAsNonRoot: boolPtr(false),
			Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_PTRACE"}},
		}, nil
	case DebugProfileRestricted:
		return debugContainerSecurityContext(pod, targetContainer), nil
	default:
		return nil, apierrors.NewBadRequest(fmt.Sprintf("unknown debug profile %q; use general or restricted, or leave it out", profile))
	}
}

func debugContainerSecurityContext(pod *corev1.Pod, targetContainer string) *corev1.SecurityContext {
	if pod != nil && pod.Spec.OS != nil && pod.Spec.OS.Name == corev1.Windows {
		return nil
	}

	runAsUser := debugRunAsUser(pod, targetContainer)
	runAsGroup := debugRunAsGroup(pod, targetContainer)
	seccompProfile := &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	if podConfinesSyscalls(pod) {
		seccompProfile = nil
	}
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: boolPtr(false),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		RunAsNonRoot:   boolPtr(true),
		RunAsGroup:     runAsGroup,
		RunAsUser:      runAsUser,
		SeccompProfile: seccompProfile,
	}
}

// podConfinesSyscalls reports whether the Pod sets a seccomp profile that a
// container without its own inherits. It can be stricter than RuntimeDefault.
func podConfinesSyscalls(pod *corev1.Pod) bool {
	if pod == nil || pod.Spec.SecurityContext == nil || pod.Spec.SecurityContext.SeccompProfile == nil {
		return false
	}
	profile := pod.Spec.SecurityContext.SeccompProfile.Type
	return profile == corev1.SeccompProfileTypeLocalhost || profile == corev1.SeccompProfileTypeRuntimeDefault
}

// targetSecurityContext finds the target among regular containers and init
// containers, since a native sidecar (an init container with restartPolicy
// Always) can be a debug target too.
func targetSecurityContext(pod *corev1.Pod, targetContainer string) *corev1.SecurityContext {
	for _, list := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range list {
			if list[i].Name == targetContainer {
				return list[i].SecurityContext
			}
		}
	}
	return nil
}

func debugRunAsUser(pod *corev1.Pod, targetContainer string) *int64 {
	if pod != nil {
		if sc := targetSecurityContext(pod, targetContainer); sc != nil && sc.RunAsUser != nil && *sc.RunAsUser != 0 {
			runAsUser := *sc.RunAsUser
			return &runAsUser
		}
		if pod.Spec.SecurityContext != nil && pod.Spec.SecurityContext.RunAsUser != nil && *pod.Spec.SecurityContext.RunAsUser != 0 {
			runAsUser := *pod.Spec.SecurityContext.RunAsUser
			return &runAsUser
		}
	}
	runAsUser := defaultDebugRunAsUser
	return &runAsUser
}

func debugRunAsGroup(pod *corev1.Pod, targetContainer string) *int64 {
	if pod != nil {
		if sc := targetSecurityContext(pod, targetContainer); sc != nil && sc.RunAsGroup != nil {
			runAsGroup := *sc.RunAsGroup
			return &runAsGroup
		}
		if pod.Spec.SecurityContext != nil && pod.Spec.SecurityContext.RunAsGroup != nil && *pod.Spec.SecurityContext.RunAsGroup != 0 {
			runAsGroup := *pod.Spec.SecurityContext.RunAsGroup
			return &runAsGroup
		}
	}
	return nil
}

// WaitForEphemeralContainer polls until an ephemeral container reaches Running state or timeout.
func WaitForEphemeralContainer(ctx context.Context, client kubernetes.Interface, namespace, podName, containerName string, timeout time.Duration) error {
	if client == nil {
		return fmt.Errorf("kubernetes client not initialized")
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to get pod: %w", err)
		}

		for _, status := range pod.Status.EphemeralContainerStatuses {
			if status.Name == containerName {
				if status.State.Running != nil {
					return nil
				}
				if status.State.Terminated != nil {
					return fmt.Errorf("container terminated: %s", status.State.Terminated.Reason)
				}
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
			continue
		}
	}

	return fmt.Errorf("timeout waiting for ephemeral container to start")
}
