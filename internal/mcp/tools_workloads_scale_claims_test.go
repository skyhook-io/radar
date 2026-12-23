package mcp

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestManageWorkloadScaleNamesDeletedClaims(t *testing.T) {
	replicas := int32(3)
	sts := &appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             &replicas,
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}},
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenScaled: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			},
		},
	}
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "data-db-2"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces(sts)...)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(scheme.Scheme, sts, claim), []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true, Verbs: []string{"patch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	scale := func(to int32) map[string]any {
		t.Helper()
		res, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "scale", Kind: "statefulset", Namespace: "shop", Name: "db", Replicas: &to,
		})
		if err != nil {
			t.Fatalf("scale to %d: %v", to, err)
		}
		return decodeToolResult(t, res)
	}
	if out := scale(4); out["warnings"] != nil {
		t.Fatalf("scale-up warnings = %v, want none", out["warnings"])
	}
	warnings, _ := scale(2)["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "removed pods: data-db-2.") {
		t.Fatalf("scale-down warnings = %v, want data-db-2 named", warnings)
	}
}
