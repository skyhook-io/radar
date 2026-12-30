package k8score

import "strings"

// PortSchemeTCP is InferPortScheme's answer for a port known not to serve web
// pages: a client needs its host:port, and a browser can't open it.
const PortSchemeTCP = "tcp"

// InferPortScheme guesses the URL scheme for a Kubernetes Service or
// Container port from the strongest available signal:
//
//  1. appProtocol — the K8s-native hint, authoritative when it names a web protocol
//  2. port name   — common conventions (https, https-web, tls, http, h2c, postgresql)
//  3. port number — well-known ports (5432/6379/…, 443/8443/…, 80/8080/…)
//
// Returns "https", "http", PortSchemeTCP, or "" when no signal is strong enough
// to guess. Callers that need a default should treat "" as http.
func InferPortScheme(name, appProtocol string, port int32) string {
	switch strings.ToLower(strings.TrimSpace(appProtocol)) {
	case "https", "tls", "kubernetes.io/wss":
		return "https"
	case "http", "http2", "h2c", "grpc-web":
		return "http"
	}

	lname := strings.ToLower(strings.TrimSpace(name))
	switch {
	case lname == "":
		// fall through
	case strings.Contains(lname, "https"), strings.Contains(lname, "tls"):
		return "https"
	case strings.Contains(lname, "http"), strings.Contains(lname, "h2c"):
		return "http"
	}

	// After the web names: one port can serve gRPC and a web UI, as Argo CD's does.
	if nonHTTPProtocols[strings.ToLower(strings.TrimSpace(appProtocol))] || nonHTTPProtocols[strings.TrimPrefix(lname, "tcp-")] {
		return PortSchemeTCP
	}
	if lname == "tcp-clients" { // Strimzi's Kafka client port
		return PortSchemeTCP
	}

	switch port {
	// Kafka's 9092 and gRPC's 50051 are left out: metrics endpoints and gRPC-Web
	// servers use them too.
	case 1433, 2181, 3306, 4317, 5432, 5671, 5672, 6379, 9042, 11211, 27017:
		return PortSchemeTCP
	case 443, 6443, 8443, 9443:
		return "https"
	case 80, 8000, 8080, 3000, 5000, 5001:
		return "http"
	}

	return ""
}

var nonHTTPProtocols = map[string]bool{
	"postgres": true, "postgresql": true, "mysql": true, "redis": true,
	"mongo": true, "mongodb": true, "memcached": true, "cassandra": true,
	"kafka": true, "amqp": true, "amqps": true, "nats": true, "grpc": true,
}
