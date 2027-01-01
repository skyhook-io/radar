package health

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestIdleDaemonSetsForService(t *testing.T) {
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "gpu", Generation: 2}
	}
	template := func(app string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": app, "tier": "node"}}}
	}
	ds := func(name, app string, edit func(*appsv1.DaemonSet)) *appsv1.DaemonSet {
		d := &appsv1.DaemonSet{ObjectMeta: meta(name), Spec: appsv1.DaemonSetSpec{Template: template(app)}, Status: appsv1.DaemonSetStatus{ObservedGeneration: 2}}
		if edit != nil {
			edit(d)
		}
		return d
	}
	zero := int32(0)
	idle := ds("exporter", "exporter", nil)
	service := func(edit func(*corev1.Service)) *corev1.Service {
		s := &corev1.Service{ObjectMeta: meta("exporter"), Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "exporter"}}}
		if edit != nil {
			edit(s)
		}
		return s
	}

	for _, tc := range []struct {
		name         string
		svc          *corev1.Service
		daemonSets   []*appsv1.DaemonSet
		deployments  []*appsv1.Deployment
		statefulSets []*appsv1.StatefulSet
		want         int
	}{
		{name: "no node matches", daemonSets: []*appsv1.DaemonSet{idle}, want: 1},
		{name: "headless", svc: service(func(s *corev1.Service) { s.Spec.ClusterIP = "None" }), daemonSets: []*appsv1.DaemonSet{idle}, want: 1},
		{name: "every match is idle", daemonSets: []*appsv1.DaemonSet{idle, ds("exporter-arm", "exporter", nil)}, want: 2},
		{name: "unrelated DaemonSet wants pods", daemonSets: []*appsv1.DaemonSet{idle, ds("other", "other", func(d *appsv1.DaemonSet) { d.Status.DesiredNumberScheduled = 3 })}, want: 1},
		{name: "selector matches nothing", daemonSets: []*appsv1.DaemonSet{ds("other", "other", nil)}},
		{name: "same labels in another namespace", daemonSets: []*appsv1.DaemonSet{ds("exporter", "exporter", func(d *appsv1.DaemonSet) { d.Namespace = "other" })}},
		{name: "wants pods but has none", daemonSets: []*appsv1.DaemonSet{ds("exporter", "exporter", func(d *appsv1.DaemonSet) { d.Status.DesiredNumberScheduled = 1 })}},
		{name: "a second match wants pods", daemonSets: []*appsv1.DaemonSet{idle, ds("exporter-arm", "exporter", func(d *appsv1.DaemonSet) { d.Status.DesiredNumberScheduled = 1 })}},
		{name: "status not refreshed", daemonSets: []*appsv1.DaemonSet{ds("exporter", "exporter", func(d *appsv1.DaemonSet) { d.Status.ObservedGeneration = 1 })}},
		{name: "being deleted", daemonSets: []*appsv1.DaemonSet{ds("exporter", "exporter", func(d *appsv1.DaemonSet) { d.DeletionTimestamp = &metav1.Time{Time: time.Now()} })}},
		{name: "a Deployment also matches", daemonSets: []*appsv1.DaemonSet{idle}, deployments: []*appsv1.Deployment{{ObjectMeta: meta("exporter"), Spec: appsv1.DeploymentSpec{Template: template("exporter")}}}},
		{name: "a StatefulSet at zero also matches", daemonSets: []*appsv1.DaemonSet{idle}, statefulSets: []*appsv1.StatefulSet{{ObjectMeta: meta("exporter"), Spec: appsv1.StatefulSetSpec{Replicas: &zero, Template: template("exporter")}}}},
		{name: "no selector", svc: service(func(s *corev1.Service) { s.Spec.Selector = nil }), daemonSets: []*appsv1.DaemonSet{idle}},
		{name: "ExternalName", svc: service(func(s *corev1.Service) { s.Spec.Type = corev1.ServiceTypeExternalName }), daemonSets: []*appsv1.DaemonSet{idle}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := tc.svc
			if svc == nil {
				svc = service(nil)
			}
			if got := IdleDaemonSetsForService(svc, tc.daemonSets, tc.deployments, tc.statefulSets); len(got) != tc.want {
				t.Fatalf("got %d DaemonSets, want %d", len(got), tc.want)
			}
		})
	}
}
