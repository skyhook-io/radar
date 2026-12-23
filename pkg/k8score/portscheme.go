package k8score

import "strings"

// PortSchemeTCP is InferPortScheme's answer for a port that is known not to
// serve web pages: a client needs its host:port, and a browser can't open it.
const PortSchemeTCP = "tcp"

// InferPortScheme guesses how to address a Kubernetes Service or Container
// port from its appProtocol, its name and its number.
//
// Returns "https", "http", PortSchemeTCP, or "" when no signal is strong enough.
// Unknown ports are often web apps, so callers should still offer them as http
// but not present that as a fact. A bare "tcp" appProtocol or name is not
// evidence: dashboards and metrics endpoints are routinely declared that way.
func InferPortScheme(name, appProtocol string, port int32) string {
	lname := strings.ToLower(strings.TrimSpace(name))
	proto := strings.ToLower(strings.TrimSpace(appProtocol))
	nonHTTP := IsNonHTTPPort(lname, port)

	switch proto {
	case "https", "https2", "wss", "kubernetes.io/wss":
		return "https"
	case "http", "ws", "kubernetes.io/ws", "grpc-web":
		return "http"
	case "http2", "h2c", "kubernetes.io/h2c":
		// Also how gRPC ports are declared, so a gRPC name or number decides.
		if nonHTTP {
			return PortSchemeTCP
		}
		return "http"
	}

	switch {
	case strings.Contains(lname, "https"):
		return "https"
	// A web name outranks a gRPC appProtocol: servers such as Argo CD's answer
	// gRPC and their web UI on one port.
	case nonHTTP, nonHTTPProtocols[proto] && !(strings.HasPrefix(proto, "grpc") && namesWebEndpoint(lname)):
		return PortSchemeTCP
	case proto == "tls", hasWord(lname, map[string]bool{"tls": true, "mtls": true}):
		return "https"
	case strings.Contains(lname, "http"), strings.Contains(lname, "h2c"), lname == "grpc-web":
		return "http"
	}

	switch port {
	case 443, 6443, 8443, 9443:
		return "https"
	case 80, 8000, 8080, 3000, 5000, 5001:
		return "http"
	}

	return ""
}

// IsNonHTTPPortName reports whether a port name states a protocol that isn't
// HTTP: the protocol itself ("postgresql"), or as one word of a longer name
// that also states a transport ("tcp-redis-sentinel", "kafka-tls") or is gRPC
// ("grpc-api"). Other compounds don't count, because "kafka-connect" and
// "redis-commander" serve HTTP.
func IsNonHTTPPortName(name string) bool {
	lname := strings.ToLower(strings.TrimSpace(name))
	var rest []string
	for _, word := range strings.Split(lname, "-") {
		if !transportWords[word] {
			rest = append(rest, word)
		}
	}
	if nonHTTPProtocols[strings.Join(rest, "-")] {
		return true
	}
	return hasWord(lname, nonHTTPProtocols) && !namesWebEndpoint(lname) &&
		(hasWord(lname, transportWords) || hasWord(lname, map[string]bool{"grpc": true, "grpcs": true}))
}

// IsNonHTTPPort reports whether a port's name or number says it isn't HTTP. The
// number doesn't count against a name that describes a web endpoint, such as
// "metrics" on Kafka's 9092.
func IsNonHTTPPort(name string, port int32) bool {
	return IsNonHTTPPortName(name) || nonHTTPPorts[port] && !namesWebEndpoint(name)
}

// namesWebEndpoint ignores "http2", which also names gRPC ports.
func namesWebEndpoint(name string) bool {
	lname := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(strings.ReplaceAll(lname, "http2", ""), "http") || hasWord(lname, webWords)
}

func hasWord(lname string, words map[string]bool) bool {
	for _, word := range strings.Split(lname, "-") {
		if words[word] {
			return true
		}
	}
	return false
}

var transportWords = map[string]bool{"tcp": true, "tls": true, "mtls": true, "ssl": true}

var webWords = map[string]bool{
	"web": true, "ui": true, "dashboard": true, "console": true,
	"metrics": true, "exporter": true, "gateway": true,
}

var nonHTTPProtocols = map[string]bool{
	"grpc": true, "grpcs": true,
	"postgres": true, "postgresql": true, "pg": true, "pgbouncer": true,
	"mysql": true, "mariadb": true, "mssql": true,
	"redis": true, "rediss": true, "valkey": true, "memcached": true,
	"mongo": true, "mongodb": true, "cassandra": true, "cql": true,
	"kafka": true, "amqp": true, "amqps": true, "rabbitmq": true, "mqtt": true, "mqtts": true, "nats": true, "zookeeper": true,
	"smtp": true, "smtps": true, "imap": true, "imaps": true, "pop3": true, "pop3s": true,
	"ssh": true, "sftp": true, "ftp": true, "ldap": true, "ldaps": true, "dns": true,
	"elasticsearch-transport": true,
	"clientstls":              true, // Strimzi's TLS Kafka listener
}

// Only numbers where a web app would be surprising. 7000, 7001 and 9000 are
// shared between databases and web servers, so they stay unknown.
var nonHTTPPorts = map[int32]bool{
	21: true, 22: true, 53: true,
	25: true, 465: true, 587: true, // SMTP
	389: true, 636: true, // LDAP
	1433: true, 1521: true, // SQL Server, Oracle
	1883: true, 8883: true, // MQTT
	2181: true,             // ZooKeeper
	3306: true, 3307: true, // MySQL
	4222: true,              // NATS
	4317: true, 50051: true, // gRPC
	5432: true, 5433: true, 6432: true, // PostgreSQL, PgBouncer
	5671: true, 5672: true, // AMQP
	6379: true, 6380: true, 26379: true, // Redis
	9042: true, 9092: true, 9300: true, // Cassandra, Kafka, Elasticsearch transport
	11211: true,                           // Memcached
	27017: true, 27018: true, 27019: true, // MongoDB
}
