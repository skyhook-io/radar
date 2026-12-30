package helm

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestInstalledRadarChart(t *testing.T) {
	deployment := func(namespace, chart string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Name: "radar", Namespace: namespace, Labels: map[string]string{"helm.sh/chart": chart},
		}}
	}
	for _, tc := range []struct{ name, label, namespace, want string }{
		{"release", "radar-1.21.5", "radar", "1.21.5"},
		{"release candidate", "radar-1.25.1-rc.1", "radar", "1.25.1-rc.1"},
		{"no label", "", "radar", ""},
		{"another chart", "radar-hub-2.0.0", "radar", ""},
		{"no Deployment", "radar-1.21.5", "elsewhere", ""},
		{"not told where it runs", "radar-1.21.5", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(deployment("radar", tc.label), deployment("other", "radar-9.9.9"))
			if got := InstalledRadarChart(context.Background(), client, tc.namespace, "radar"); got != tc.want {
				t.Fatalf("InstalledRadarChart = %q, want %q", got, tc.want)
			}
		})
	}
}
