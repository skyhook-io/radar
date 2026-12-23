package server

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

func TestFindPodForServiceScheme(t *testing.T) {
	declares := func(ports ...corev1.ContainerPort) *corev1.Pod {
		pod := backendPod("c-ready", true, false)
		pod.Spec.Containers[0].Ports = ports
		return pod
	}
	proto := func(p string) *string { return &p }
	cases := []struct {
		name     string
		headless bool
		port     corev1.ServicePort
		pod      *corev1.Pod
		want     string
	}{
		{name: "container port name", port: corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(7777)}, pod: declares(corev1.ContainerPort{Name: "postgresql", ContainerPort: 7777}), want: "tcp"},
		{name: "named target port", port: corev1.ServicePort{Port: 9000, TargetPort: intstr.FromString("https")}, pod: declares(corev1.ContainerPort{Name: "https", ContainerPort: 7777}), want: "https"},
		{name: "undeclared container port", port: corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(5432)}, pod: declares(), want: "tcp"},
		{name: "database behind a web port number", port: corev1.ServicePort{Port: 8080, TargetPort: intstr.FromInt32(5432)}, pod: declares(), want: "tcp"},
		{name: "web port behind a gRPC port number", port: corev1.ServicePort{Port: 50051, TargetPort: intstr.FromInt32(7777)}, pod: declares(corev1.ContainerPort{Name: "http-metrics", ContainerPort: 7777}), want: "http"},
		{name: "Service port name wins", port: corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromInt32(5432)}, pod: declares(), want: "http"},
		{name: "Service port number is the last resort", port: corev1.ServicePort{Port: 80, TargetPort: intstr.FromInt32(8265)}, pod: declares(corev1.ContainerPort{Name: "dashboard", ContainerPort: 8265}), want: "http"},
		{name: "unnamed container port keeps the Service port name", port: corev1.ServicePort{Name: "metrics", Port: 9092}, pod: declares(corev1.ContainerPort{ContainerPort: 9092}), want: ""},
		{name: "TLS appProtocol on a database", port: corev1.ServicePort{Port: 5432, AppProtocol: proto("tls")}, pod: declares(), want: "tcp"},
		{name: "tls name in front of Redis", port: corev1.ServicePort{Name: "tls", Port: 6380}, pod: declares(), want: "tcp"},
		{name: "tls name in front of a named database", port: corev1.ServicePort{Name: "tls", Port: 7777}, pod: declares(corev1.ContainerPort{Name: "redis", ContainerPort: 7777}), want: "tcp"},
		{name: "h2c appProtocol in front of gRPC", port: corev1.ServicePort{Port: 9000, AppProtocol: proto("kubernetes.io/h2c"), TargetPort: intstr.FromString("grpc")}, pod: declares(corev1.ContainerPort{Name: "grpc", ContainerPort: 7777}), want: "tcp"},
		{name: "transport word in front of a named database", port: corev1.ServicePort{Name: "tls-api", Port: 7777}, pod: declares(corev1.ContainerPort{Name: "redis", ContainerPort: 7777}), want: "tcp"},
		{name: "unrelated name in front of a named database", port: corev1.ServicePort{Name: "db", Port: 7777}, pod: declares(corev1.ContainerPort{Name: "postgresql", ContainerPort: 7777}), want: "tcp"},
		{name: "generic container name keeps the web Service name", port: corev1.ServicePort{Name: "metrics", Port: 9092}, pod: declares(corev1.ContainerPort{Name: "tcp", ContainerPort: 9092}), want: ""},
		{name: "http3 on the same number over UDP", port: corev1.ServicePort{Port: 9000, TargetPort: intstr.FromInt32(7777)}, pod: declares(
			corev1.ContainerPort{Name: "http3", ContainerPort: 7777, Protocol: corev1.ProtocolUDP}, corev1.ContainerPort{Name: "https", ContainerPort: 7777}), want: "https"},
		{name: "headless ignores the target port", headless: true, port: corev1.ServicePort{Port: 9000, TargetPort: intstr.FromInt32(5432)}, pod: declares(), want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "cart", Namespace: "shop"},
				Spec:       corev1.ServiceSpec{ClusterIP: "10.0.0.1", Selector: map[string]string{"app": "cart"}, Ports: []corev1.ServicePort{tc.port}},
			}
			if tc.headless {
				svc.Spec.ClusterIP = corev1.ClusterIPNone
			}
			// Listed first, but never the pod forwarded to.
			terminating := backendPod("a-terminating", true, true)
			terminating.Spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "smtp", ContainerPort: 7777}}
			client := fake.NewClientset(svc, terminating, tc.pod)

			_, _, got, err := findPodForService(context.Background(), client, "shop", "cart", int(tc.port.Port))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestForwardIgnoresUDPOnTheSamePort(t *testing.T) {
	pod := backendPod("c-ready", true, false)
	pod.Spec.Containers[0].Ports = []corev1.ContainerPort{
		{Name: "dns", ContainerPort: 8443, Protocol: corev1.ProtocolUDP},
		{Name: "https", ContainerPort: 8443, Protocol: corev1.ProtocolTCP},
	}
	if scheme, ok := podPortScheme(pod, 8443); !ok || scheme != "https" {
		t.Fatalf("pod: got %q, %v", scheme, ok)
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "cart", Namespace: "shop"},
		Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.1", Selector: map[string]string{"app": "cart"}, Ports: []corev1.ServicePort{
			{Name: "dns", Port: 443, Protocol: corev1.ProtocolUDP, TargetPort: intstr.FromInt32(53)},
			{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(8443)},
		}},
	}
	_, port, scheme, err := findPodForService(context.Background(), fake.NewClientset(svc, pod), "shop", "cart", 443)
	if err != nil || port != 8443 || scheme != "https" {
		t.Fatalf("service: got %d %q, %v", port, scheme, err)
	}
}
