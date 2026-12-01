package server

import (
	"context"
	"encoding/json"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/k8s"
)

const runningCodeSetterReadTimeout = 5 * time.Second

// readImageSetter names the field manager that last wrote the container's
// image in the workload's pod template. The informer cache drops managedFields,
// so this is one direct GET as Radar's own identity. It answers nil whenever it
// cannot answer for this change: the read failed, the object was replaced, or
// the template no longer carries the image the new Pods run (a later write
// would be credited with this change).
func readImageSetter(ctx context.Context, client kubernetes.Interface, root k8s.RunningCodeRoot, container, image string) *k8s.RunningCodeSetter {
	if client == nil || root.Namespace == "" || root.Name == "" || container == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, runningCodeSetterReadTimeout)
	defer cancel()

	var (
		obj      metav1.Object
		template corev1.PodTemplateSpec
	)
	switch root.Kind {
	case "Deployment":
		d, err := client.AppsV1().Deployments(root.Namespace).Get(ctx, root.Name, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		obj, template = d, d.Spec.Template
	case "StatefulSet":
		s, err := client.AppsV1().StatefulSets(root.Namespace).Get(ctx, root.Name, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		obj, template = s, s.Spec.Template
	case "DaemonSet":
		d, err := client.AppsV1().DaemonSets(root.Namespace).Get(ctx, root.Name, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		obj, template = d, d.Spec.Template
	default:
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
		// Several managers can share a field a server-side apply set to the
		// same value; the latest write is the one that set it.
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
