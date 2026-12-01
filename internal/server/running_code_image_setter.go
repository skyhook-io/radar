package server

import (
	"context"
	"encoding/json"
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
)

// readImageSetter names the field manager that last wrote the container's
// image in the workload's pod template. The informer cache drops managedFields,
// so this is one direct GET as Radar's own identity. It answers nil whenever it
// cannot answer for this change: the read failed, the object was replaced, or
// the template no longer carries the image the new Pods run (a later write
// would be credited with this change), or the manager's last write is too long
// before the change was seen to have started it, or carries no time.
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

	setter := imageFieldManager(obj, container)
	if setter == nil || setter.Time == nil || setter.Time.Before(observedAt.Add(-runningCodeSetterMaxLead)) {
		return nil
	}
	return setter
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

// imageFieldManager names the field manager that owns the container's image in
// the object's pod template, from its managedFields. Several managers can
// share a field a server-side apply set to the same value; the latest write is
// the one that set it.
func imageFieldManager(obj metav1.Object, container string) *k8s.RunningCodeSetter {
	path := []fieldPathSegment{
		{typ: segKey, key: "spec"},
		{typ: segKey, key: "template"},
		{typ: segKey, key: "spec"},
		{typ: segKey, key: "containers"},
		{typ: segMatch, key: "name", value: container},
		{typ: segKey, key: "image"},
	}
	var setter *k8s.RunningCodeSetter
	for _, mf := range obj.GetManagedFields() {
		if mf.Subresource != "" || mf.Manager == "" || mf.FieldsV1 == nil || len(mf.FieldsV1.Raw) == 0 {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(mf.FieldsV1.Raw, &fields) != nil {
			continue
		}
		if owned, _ := newFieldsTree(fields).owns(path); !owned {
			continue
		}
		var at *time.Time
		if mf.Time != nil {
			t := mf.Time.UTC()
			at = &t
		}
		if setter != nil && !laterSetter(at, mf.Manager, setter) {
			continue
		}
		setter = &k8s.RunningCodeSetter{Manager: mf.Manager, Operation: string(mf.Operation), Time: at}
	}
	return setter
}

func laterSetter(at *time.Time, manager string, than *k8s.RunningCodeSetter) bool {
	switch {
	case at != nil && than.Time != nil && !at.Equal(*than.Time):
		return at.After(*than.Time)
	case (at == nil) != (than.Time == nil):
		return at != nil
	default:
		return manager < than.Manager
	}
}
