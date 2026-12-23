package k8score

import "testing"

func TestInferPortScheme(t *testing.T) {
	tests := []struct {
		name        string
		portName    string
		appProtocol string
		port        int32
		want        string
	}{
		{"appProtocol https wins over name and port", "http", "https", 80, "https"},
		{"appProtocol tls -> https", "", "tls", 0, "https"},
		{"appProtocol HTTPS case-insensitive", "", "HTTPS", 0, "https"},
		{"appProtocol http", "", "http", 0, "http"},
		{"appProtocol http2", "", "http2", 0, "http"},
		{"appProtocol h2c", "", "h2c", 0, "http"},
		{"appProtocol grpc -> tcp", "", "grpc", 0, "tcp"},
		{"appProtocol grpc-web -> http", "", "grpc-web", 0, "http"},
		{"appProtocol kafka", "broker", "kafka", 0, "tcp"},
		{"appProtocol kubernetes.io/h2c", "", "kubernetes.io/h2c", 9999, "http"},
		{"appProtocol http2 on the gRPC port", "", "http2", 50051, "tcp"},
		{"appProtocol kubernetes.io/wss", "", "kubernetes.io/wss", 8080, "https"},
		{"appProtocol unrecognized falls through to name", "https", "example.com/custom", 0, "https"},
		{"appProtocol unrecognized + no name + arbitrary port -> empty", "", "example.com/custom", 9999, ""},
		{"appProtocol h2c on a grpc port", "grpc", "kubernetes.io/h2c", 9999, "tcp"},
		{"appProtocol tls on a database port", "", "tls", 5432, "tcp"},
		{"appProtocol tcp is not evidence (web port)", "serve", "tcp", 8000, "http"},
		{"appProtocol tcp is not evidence (dashboard)", "dashboard", "tcp", 8265, ""},

		{"name https", "https", "", 0, "https"},
		{"name https-web", "https-web", "", 0, "https"},
		{"name HTTPS-TLS case-insensitive", "HTTPS-TLS", "", 0, "https"},
		{"name tls", "tls", "", 0, "https"},
		{"name tls-grpc", "tls-grpc", "", 0, "tcp"},
		{"name grpc on a web port", "grpc", "", 8080, "tcp"},
		{"name grpc-api on a web port", "grpc-api", "", 8080, "tcp"},
		{"name http with a TLS appProtocol", "http", "tls", 8443, "https"},
		{"name http-tls", "http-tls", "", 9000, "https"},
		{"name grpc-admin", "grpc-admin", "", 8080, "tcp"},
		{"name console with a database appProtocol", "console", "postgresql", 5432, "tcp"},
		{"name http2-grpc", "http2-grpc", "", 9000, "tcp"},
		{"name grpcs-api", "grpcs-api", "", 8443, "tcp"},
		{"name http2 on the gRPC port", "http2", "", 50051, "tcp"},
		{"name otlp-http on the gRPC port", "otlp-http", "", 4317, "http"},
		{"name http with h2c on the gRPC port", "http", "h2c", 50051, "http"},
		{"name http with a gRPC appProtocol", "http", "grpc", 80, "http"},
		{"name http2 with a gRPC appProtocol", "http2", "grpc", 9000, "tcp"},
		{"name grpc-gateway on a web port", "grpc-gateway", "", 8080, "http"},
		{"name kafka-tls-9093", "kafka-tls-9093", "", 9093, "tcp"},
		{"name postgres-mtls", "postgres-mtls", "", 15432, "tcp"},
		{"name tcp-clientstls (Strimzi)", "tcp-clientstls", "", 9093, "tcp"},
		{"name kafka-connect -> empty", "kafka-connect", "", 8083, ""},
		{"name metrics on the kafka port -> empty", "metrics", "", 9092, ""},
		{"name jaeger-grpc", "jaeger-grpc", "", 14250, "tcp"},
		{"name grpc-web on a web port", "grpc-web", "", 8080, "http"},
		{"name postgres on another port", "postgres", "", 15432, "tcp"},
		{"name tcp-redis", "tcp-redis", "", 7777, "tcp"},
		{"name mysql-tls", "mysql-tls", "", 7777, "tcp"},
		{"name redis-exporter -> empty", "redis-exporter", "", 9121, ""},
		{"name kafka-ui on a web port", "kafka-ui", "", 8080, "http"},
		{"name tcp -> empty", "tcp", "", 9000, ""},
		{"name tcp-prometheus-servicemonitor -> empty", "tcp-prometheus-servicemonitor", "", 9402, ""},
		{"name http-metrics on the kafka port", "http-metrics", "", 9092, "http"},
		{"name tls on the redis TLS port", "tls", "", 6380, "tcp"},
		{"name http", "http", "", 0, "http"},
		{"name http-web", "http-web", "", 0, "http"},
		{"name http2", "http2", "", 0, "http"},
		{"name h2c", "h2c", "", 0, "http"},
		{"name web alone -> empty (defer to port)", "web", "", 0, ""},
		{"name web + port 80 -> http", "web", "", 80, "http"},

		{"port 443", "", "", 443, "https"},
		{"port 6443 (kube-apiserver)", "", "", 6443, "https"},
		{"port 8443", "", "", 8443, "https"},
		{"port 9443", "", "", 9443, "https"},
		{"port 80", "", "", 80, "http"},
		{"port 8080", "", "", 8080, "http"},
		{"port 8000", "", "", 8000, "http"},
		{"port 3000", "", "", 3000, "http"},
		{"port 5000", "", "", 5000, "http"},

		{"port 22 (ssh)", "", "", 22, "tcp"},
		{"port 5432 (postgres)", "", "", 5432, "tcp"},
		{"port 5432 with an unrelated name", "db", "", 5432, "tcp"},
		{"port 7000 is ambiguous -> empty", "webhook", "", 7000, ""},
		{"all empty -> empty", "", "", 0, ""},

		{"appProtocol overrides conflicting name", "https", "http", 80, "http"},
		{"gRPC multiplexed with a web UI", "https", "grpc", 443, "https"},
		{"name overrides conflicting port", "https", "", 80, "https"},
		{"https in middle of name still matches", "x-https-y", "", 0, "https"},
		{"name with whitespace trimmed", "  https  ", "", 0, "https"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := InferPortScheme(tt.portName, tt.appProtocol, tt.port)
			if got != tt.want {
				t.Errorf("InferPortScheme(%q, %q, %d) = %q, want %q",
					tt.portName, tt.appProtocol, tt.port, got, tt.want)
			}
		})
	}
}
