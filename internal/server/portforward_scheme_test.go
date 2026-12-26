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
	https, tcp, wss := "https", "tcp", "kubernetes.io/wss"
	cases := []struct {
		name      string
		headless  bool
		port      corev1.ServicePort
		container corev1.ContainerPort
		want      string
	}{
		{name: "Service port says it", port: corev1.ServicePort{Name: "postgresql", Port: 5432}, container: corev1.ContainerPort{ContainerPort: 5432}, want: "tcp"},
		{name: "container port name", port: corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "postgresql", ContainerPort: 7777}, want: "tcp"},
		{name: "container port number", port: corev1.ServicePort{Port: 15432, TargetPort: intstr.FromInt32(5432)}, container: corev1.ContainerPort{ContainerPort: 8080}, want: "tcp"},
		{name: "gRPC behind port 80", port: corev1.ServicePort{Port: 80, TargetPort: intstr.FromString("grpc")}, container: corev1.ContainerPort{Name: "grpc", ContainerPort: 4245}, want: "tcp"},
		{name: "database behind a web port number", port: corev1.ServicePort{Port: 8080, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "postgresql", ContainerPort: 7777}, want: "tcp"},
		{name: "TLS ends before the Service", port: corev1.ServicePort{Name: "https", Port: 443, TargetPort: intstr.FromString("http")}, container: corev1.ContainerPort{Name: "http", ContainerPort: 7777}, want: "http"},
		{name: "https next to http3", port: corev1.ServicePort{Name: "https", Port: 443, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "https", ContainerPort: 7777}, want: "https"},
		{name: "unnamed Service port next to http3", port: corev1.ServicePort{Port: 9000, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "https", ContainerPort: 7777}, want: "https"},
		{name: "a TLS name doesn't override a database", port: corev1.ServicePort{Name: "postgresql", Port: 5432}, container: corev1.ContainerPort{Name: "pg-tls", ContainerPort: 5432}, want: "tcp"},
		{name: "appProtocol outranks the container name", port: corev1.ServicePort{Port: 443, AppProtocol: &https, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "http", ContainerPort: 7777}, want: "https"},
		{name: "appProtocol tcp says nothing", port: corev1.ServicePort{Name: "https", Port: 443, AppProtocol: &tcp, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "http", ContainerPort: 7777}, want: "http"},
		{name: "appProtocol wss outranks the container name", port: corev1.ServicePort{Port: 443, AppProtocol: &wss, TargetPort: intstr.FromInt32(7777)}, container: corev1.ContainerPort{Name: "http", ContainerPort: 7777}, want: "https"},
		{name: "gRPC-Web on 8443 in front of grpc", port: corev1.ServicePort{Name: "grpc-web", Port: 8443, TargetPort: intstr.FromString("grpc")}, container: corev1.ContainerPort{Name: "grpc", ContainerPort: 7777}, want: "https"},
		{name: "gRPC-Web on 8080 in front of grpc", port: corev1.ServicePort{Name: "grpc-web", Port: 8080, TargetPort: intstr.FromString("grpc")}, container: corev1.ContainerPort{Name: "grpc", ContainerPort: 7777}, want: "http"},
		{name: "nothing says", port: corev1.ServicePort{Name: "dashboard", Port: 8265}, container: corev1.ContainerPort{Name: "dashboard", ContainerPort: 8265}, want: ""},
		{name: "headless ignores the target port", headless: true, port: corev1.ServicePort{Port: 9000, TargetPort: intstr.FromInt32(5432)}, container: corev1.ContainerPort{ContainerPort: 9000}, want: ""},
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
			pod := backendPod("c-ready", true, false)
			pod.Spec.Containers[0].Ports = []corev1.ContainerPort{
				{Name: "http3", ContainerPort: tc.container.ContainerPort, Protocol: corev1.ProtocolUDP},
				tc.container,
			}

			_, _, got, err := findPodForService(context.Background(), fake.NewClientset(svc, pod), "shop", "cart", int(tc.port.Port))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidatePodPortScheme(t *testing.T) {
	pod := backendPod("db", true, false)
	pod.Spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "postgresql", ContainerPort: 5432}}
	got, _, err := validatePodPort(context.Background(), fake.NewClientset(pod), "shop", "db", 5432)
	if err != nil || got != "tcp" {
		t.Fatalf("got %q, %v, want tcp", got, err)
	}
}
