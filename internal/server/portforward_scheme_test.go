package server

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestTargetPortScheme(t *testing.T) {
	cases := []struct {
		name      string
		port      corev1.ServicePort
		container corev1.ContainerPort
		want      string
	}{
		{"container port name", corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(7777)}, corev1.ContainerPort{Name: "postgresql", ContainerPort: 7777}, "tcp"},
		{"named target port", corev1.ServicePort{Port: 9000, TargetPort: intstr.FromString("https")}, corev1.ContainerPort{Name: "https", ContainerPort: 7777}, "https"},
		{"undeclared container port", corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(5432)}, corev1.ContainerPort{Name: "http", ContainerPort: 8080}, "tcp"},
		{"unnamed container port keeps the Service port name", corev1.ServicePort{Name: "metrics", Port: 9092}, corev1.ContainerPort{ContainerPort: 9092}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{tc.container}}}}}
			if got := targetPortScheme(tc.port, []corev1.Pod{pod}); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
