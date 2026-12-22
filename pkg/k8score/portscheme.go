package k8score

import "strings"

// PortSchemeTCP is InferPortScheme's answer for a port that is known not to
// serve web pages: a client needs its host:port, and a browser can't open it.
const PortSchemeTCP = "tcp"

// InferPortScheme guesses how to address a Kubernetes Service or Container
// port from the strongest available signal:
//
//  1. appProtocol — the K8s-native hint, when it names a specific protocol
//  2. port name   — common conventions (https, http, h2c, postgresql, tcp-redis)
//  3. port number — well-known non-HTTP ports, then well-known web ports
//
// Returns "https", "http", PortSchemeTCP, or "" when no signal is strong enough.
// Unknown ports are often web apps, so callers should still offer them as http
// but not present that as a fact. A bare "tcp" appProtocol, name or prefix is
// not evidence: dashboards and metrics endpoints are routinely declared that way.
func InferPortScheme(name, appProtocol string, port int32) string {
	proto := strings.ToLower(strings.TrimSpace(appProtocol))
	switch proto {
	case "https":
		return "https"
	case "http", "http2", "h2c", "grpc-web":
		return "http"
	}
	if nonHTTPProtocols[proto] {
		return PortSchemeTCP
	}

	lname := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lname, "https"):
		return "https"
	case strings.Contains(lname, "http"), strings.Contains(lname, "h2c"):
		return "http"
	case namesNonHTTPProtocol(lname), nonHTTPPorts[port]:
		return PortSchemeTCP
	case proto == "tls", strings.Contains(lname, "tls"):
		return "https"
	}

	switch port {
	case 443, 6443, 8443, 9443:
		return "https"
	case 80, 8000, 8080, 3000, 5000, 5001:
		return "http"
	}

	return ""
}

// namesNonHTTPProtocol matches a whole protocol name, with or without a
// transport word ("tcp-redis", "mysql-tls"). It doesn't match on a prefix,
// because "redis-exporter" and "kafka-ui" are web endpoints.
func namesNonHTTPProtocol(lname string) bool {
	var rest []string
	for _, part := range strings.Split(lname, "-") {
		if part != "tcp" && part != "tls" && part != "ssl" {
			rest = append(rest, part)
		}
	}
	return nonHTTPProtocols[strings.Join(rest, "-")] || strings.HasSuffix(lname, "-grpc")
}

var nonHTTPProtocols = map[string]bool{
	"grpc":     true,
	"postgres": true, "postgresql": true, "pg": true, "pgbouncer": true,
	"mysql": true, "mariadb": true, "mssql": true,
	"redis": true, "valkey": true, "memcached": true,
	"mongo": true, "mongodb": true, "cassandra": true, "cql": true,
	"kafka": true, "amqp": true, "amqps": true, "mqtt": true, "mqtts": true, "nats": true, "zookeeper": true,
	"smtp": true, "smtps": true, "imap": true, "imaps": true, "pop3": true,
	"ssh": true, "sftp": true, "ftp": true, "ldap": true, "ldaps": true, "dns": true,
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
