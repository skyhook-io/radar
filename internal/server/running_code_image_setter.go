package server

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/k8s"
)

const (
	runningCodeSetterReadTimeout = 5 * time.Second
	// runningCodeSetterMaxLead bounds how long before the first new Pod was
	// seen the image's manager may have last written the workload. A manager
	// entry's time moves on every write that manager makes, so an older entry
	// means that manager did not start this change: a restart that re-pulled a
	// moved tag, say. The bound covers an image pull and a rollout that waited
	// out the default 10-minute progress deadline, with room to spare.
	runningCodeSetterMaxLead = 30 * time.Minute
	// runningCodeSetterMaxFutureSkew bounds how far after observation a
	// manager write timestamp may sit and still be credited with this change;
	// beyond small clock skew, a later write cannot have caused an earlier Pod.
	runningCodeSetterMaxFutureSkew = time.Minute
)

// readImageSetter names the field manager that last wrote the container's
// image in the workload's pod template. The informer cache drops managedFields,
// so this is one direct GET as Radar's own identity. It answers nil whenever it
// cannot answer for this change: the read failed, the object was replaced, or
// the template no longer carries the image the new Pods run (a later write
// would be credited with this change), or the manager's last write is too long
// before the change was seen to have started it, later than the observation
// plus clock skew, or carries no time.
func readImageSetter(ctx context.Context, client kubernetes.Interface, root k8s.RunningCodeRoot, container, image string, observedAt time.Time) *k8s.RunningCodeSetter {
	if client == nil || root.Namespace == "" || root.Name == "" || container == "" || observedAt.IsZero() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, runningCodeSetterReadTimeout)
	defer cancel()

	obj, template, err := readWorkloadTemplate(ctx, client, root.Kind, root.Namespace, root.Name)
	if err != nil {
		return nil
	}
	if root.UID != "" && string(obj.GetUID()) != root.UID {
		return nil
	}
	matches := false
	for _, c := range template.Spec.Containers {
		if c.Name == container {
			matches = image == "" || c.Image == image
			break
		}
	}
	if !matches {
		return nil
	}

	owner := k8s.ImageFieldManager(obj, container)
	if owner == nil || owner.Time == nil ||
		owner.Time.Before(observedAt.Add(-runningCodeSetterMaxLead)) ||
		owner.Time.After(observedAt.Add(runningCodeSetterMaxFutureSkew)) {
		return nil
	}
	return &k8s.RunningCodeSetter{Manager: owner.Manager}
}

var errUnsupportedSetterKind = errors.New("image setter is read only for Deployments, StatefulSets and DaemonSets")

// readWorkloadTemplate is one direct GET of a Deployment, StatefulSet or
// DaemonSet through client, returning the object (with its managedFields,
// which the informer cache drops) and its pod template.
func readWorkloadTemplate(ctx context.Context, client kubernetes.Interface, kind, namespace, name string) (metav1.Object, corev1.PodTemplateSpec, error) {
	switch kind {
	case "Deployment":
		d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, corev1.PodTemplateSpec{}, err
		}
		return d, d.Spec.Template, nil
	case "StatefulSet":
		s, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, corev1.PodTemplateSpec{}, err
		}
		return s, s.Spec.Template, nil
	case "DaemonSet":
		d, err := client.AppsV1().DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, corev1.PodTemplateSpec{}, err
		}
		return d, d.Spec.Template, nil
	default:
		return nil, corev1.PodTemplateSpec{}, errUnsupportedSetterKind
	}
}
