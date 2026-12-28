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
		{"appProtocol grpc", "", "grpc", 0, "tcp"},
		{"appProtocol grpc-web -> http", "", "grpc-web", 0, "http"},
		{"appProtocol unrecognized falls through to name", "https", "example.com/custom", 0, "https"},
		{"appProtocol kafka", "", "kafka", 9092, "tcp"},
		{"appProtocol tcp is not evidence", "dashboard", "tcp", 8265, ""},
		{"appProtocol tls wins over http name", "http", "tls", 0, "https"},

		{"name https", "https", "", 0, "https"},
		{"name https-web", "https-web", "", 0, "https"},
		{"name HTTPS-TLS case-insensitive", "HTTPS-TLS", "", 0, "https"},
		{"name tls", "tls", "", 0, "https"},
		{"name tls-grpc", "tls-grpc", "", 0, "https"},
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

		{"name grpc-web on 8443", "grpc-web", "", 8443, "https"},
		{"name grpc-web on 8080", "grpc-web", "", 8080, "http"},
		{"name grpc-web on 50051 -> empty", "grpc-web", "", 50051, ""},
		{"name grpc on 50051", "grpc", "", 50051, "tcp"},
		{"name amqps", "amqps", "", 5671, "tcp"},
		{"name grpc on a web port", "grpc", "", 8080, "tcp"},
		{"name postgres on another port", "postgres", "", 15432, "tcp"},
		{"name tcp-redis", "tcp-redis", "", 7777, "tcp"},
		{"name redis-exporter -> empty", "redis-exporter", "", 9121, ""},
		{"name metrics on 9092 -> empty", "metrics", "", 9092, ""},
		{"name kafka on 9092", "kafka", "", 9092, "tcp"},
		{"name tcp-clients (Strimzi)", "tcp-clients", "", 9092, "tcp"},
		{"port 22 (ssh) -> empty", "", "", 22, ""},
		{"port 5432 (postgres)", "db", "", 5432, "tcp"},
		{"all empty -> empty", "", "", 0, ""},

		{"appProtocol overrides conflicting name", "https", "http", 80, "http"},
		{"gRPC on the same port as a web UI", "https", "grpc", 443, "https"},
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
