package architecture

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	// Matches http(s)://host[:port], postgres://..., redis://..., tcp://..., grpc://..., ws(s)://..., etc.
	reSchemeHost = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15})://(?:[^@/\s]+@)?([a-z0-9][a-z0-9.-]*[a-z0-9])(?::(\d{1,5}))?`)
	// Matches bare host:port like "redis-cart:6379" or "productcatalogservice:3550".
	reHostPort = regexp.MustCompile(`(?i)(?:^|[\s,;="'])([a-z0-9][a-z0-9.-]*[a-z0-9]):(\d{2,5})(?:$|[\s,;/?"'])`)
)

// envNameSignalsDependency returns true if the env var name looks like a runtime
// backend / upstream / database / OIDC / API target rather than a display URL.
func envNameSignalsDependency(name string) bool {
	u := strings.ToUpper(name)
	// Never treat display, CORS, redirect, or self-advertising URLs as outbound calls.
	blocked := []string{
		"CALLBACK", "REDIRECT", "ORIGIN", "DOCS", "SUPPORT", "FEEDBACK",
		"BRAND", "PUBLIC", "FRONTEND", "WEBSITE", "HOMEPAGE", "LOGO",
		"AVATAR", "HELP", "PRIVACY", "TERMS", "RETURN_URL", "WEBHOOK_URL",
		"SELF_URL", "APP_URL", "SITE_URL", "INGRESS", "CORS", "GIT_", "REPO",
		"OTEL_", "TRACES_ENDPOINT", "METRICS_ENDPOINT", "LOGS_ENDPOINT",
		"CSP_", "OG_IMAGE", "IMAGE_HOST",
	}
	for _, b := range blocked {
		if strings.Contains(u, b) {
			return false
		}
	}
	allowed := []string{
		"_URL", "_URI", "_DSN", "_ENDPOINT", "_HOST", "_HOSTNAME",
		"_ADDR", "_ADDRESS", "_ISSUER", "_UPSTREAM", "_BROKER", "_BROKERS",
		"_SERVERS", "_SERVER", "_API", "_BACKEND", "_TARGET", "_PEER",
		"DATABASE", "POSTGRES", "CLICKHOUSE", "REDIS", "KAFKA", "MONGO",
		"MYSQL", "RABBIT", "NATS", "ELASTIC", "OPENSEARCH", "MINIO", "S3_",
	}
	for _, a := range allowed {
		if strings.Contains(u, a) || u == strings.TrimPrefix(a, "_") {
			return true
		}
	}
	return false
}

// inferEnvDataTech maps an env var name (even when backed by a Secret!) to an
// implied datastore technology.
func inferEnvDataTech(envName string) (tech string, genericDB bool) {
	u := strings.ToUpper(envName)
	switch {
	case strings.Contains(u, "POSTGRES") || strings.Contains(u, "PGHOST") || strings.Contains(u, "PG_HOST") || strings.Contains(u, "PGDSN") || strings.Contains(u, "PG_URL"):
		return "postgres", false
	case strings.Contains(u, "CLICKHOUSE"):
		return "clickhouse", false
	case strings.Contains(u, "REDIS") || strings.Contains(u, "VALKEY"):
		return "redis", false
	case strings.Contains(u, "KAFKA") || strings.Contains(u, "REDPANDA"):
		return "kafka", false
	case strings.Contains(u, "MONGO"):
		return "mongodb", false
	case strings.Contains(u, "MYSQL") || strings.Contains(u, "MARIADB"):
		return "mysql", false
	case strings.Contains(u, "RABBIT") || strings.Contains(u, "AMQP"):
		return "rabbitmq", false
	case strings.Contains(u, "NATS"):
		return "nats", false
	case strings.Contains(u, "ELASTIC") || strings.Contains(u, "OPENSEARCH"):
		return "elasticsearch", false
	case strings.Contains(u, "MINIO"):
		return "minio", false
	case strings.Contains(u, "MEMCACHED"):
		return "memcached", false
	case strings.Contains(u, "DB_DSN") || strings.Contains(u, "DATABASE_URL") || strings.Contains(u, "DATABASE_URI") || strings.Contains(u, "DB_URL") || strings.Contains(u, "DB_HOST"):
		return "", true
	}
	return "", false
}

type hostCandidate struct {
	host     string
	port     int
	scheme   string
	envName  string
	rawValue string
}

const (
	maxConfigValueBytes          = 65536
	maxHostCandidatesPerWorkload = 32
)

// extractHostCandidates parses URLs, host:port pairs, and bare service hostnames
// from a workload's non-secret environment variables, referenced ConfigMaps, and args.
func extractHostCandidates(w WorkloadInput, configMaps map[string]map[string]string) []hostCandidate {
	var out []hostCandidate
	seen := map[string]bool{}
	add := func(host string, port int, scheme, envName, raw string) {
		if len(out) >= maxHostCandidatesPerWorkload {
			return
		}
		h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if h == "" || len(h) < 2 {
			return
		}
		if h == "localhost" || h == "0.0.0.0" || strings.HasPrefix(h, "127.") || h == "::1" {
			return
		}
		key := fmt.Sprintf("%s|%d|%s", h, port, envName)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, hostCandidate{
			host:     h,
			port:     port,
			scheme:   strings.ToLower(scheme),
			envName:  envName,
			rawValue: raw,
		})
	}

	scanValue := func(envName, val string) {
		if len(out) >= maxHostCandidatesPerWorkload || len(val) == 0 || len(val) > maxConfigValueBytes {
			return
		}
		v := strings.TrimSpace(val)
		if v == "" {
			return
		}
		matchedAny := false
		for _, m := range reSchemeHost.FindAllStringSubmatch(v, -1) {
			port, _ := strconv.Atoi(m[3])
			add(m[2], port, m[1], envName, v)
			matchedAny = true
		}
		if !matchedAny {
			for _, m := range reHostPort.FindAllStringSubmatch(v, -1) {
				port, _ := strconv.Atoi(m[2])
				add(m[1], port, "", envName, v)
				matchedAny = true
			}
		}
		// Bare hostname in a host-like env var (e.g. REDIS_HOST=redis-cart).
		if !matchedAny && envName != "" && !strings.ContainsAny(v, " /\t\n") && envNameSignalsDependency(envName) {
			if !strings.Contains(v, ":") {
				add(v, 0, "", envName, v)
			}
		}
	}

	for _, c := range w.Containers {
		if isSidecarContainer(c) {
			continue
		}
		for _, e := range c.Env {
			if e.Value != "" {
				scanValue(e.Name, e.Value)
			} else if e.ConfigMapRef != "" && e.ConfigMapKey != "" {
				if cm := configMaps[w.Namespace+"/"+e.ConfigMapRef]; cm != nil {
					if val, ok := cm[e.ConfigMapKey]; ok {
						scanValue(e.Name, val)
					}
				}
			}
		}
		for _, cmName := range c.EnvFromConfigMaps {
			if cm := configMaps[w.Namespace+"/"+cmName]; cm != nil {
				for k, val := range cm {
					scanValue(k, val)
				}
			}
		}
		for _, arg := range c.Args {
			// Scan explicit URLs or --flag=host:port in container args.
			for _, m := range reSchemeHost.FindAllStringSubmatch(arg, -1) {
				port, _ := strconv.Atoi(m[3])
				add(m[2], port, m[1], "arg", arg)
			}
			for _, m := range reHostPort.FindAllStringSubmatch(arg, -1) {
				port, _ := strconv.Atoi(m[2])
				add(m[1], port, "", "arg", arg)
			}
		}
	}

	// Scan known dependency-URI workload annotations (e.g. KServe storage-initializer-sourceuri
	// pointing at an in-cluster model store Service or external object bucket).
	if srcURI := strings.TrimSpace(w.Annotations["internal.serving.kserve.io/storage-initializer-sourceuri"]); srcURI != "" {
		scanValue("Annotation storage-initializer-sourceuri", srcURI)
	}

	// Scan volume-mounted ConfigMaps (e.g. application.yaml, config.json, nginx.conf)
	// for explicit URLs, host:port pairs, and *.svc(.cluster.local) cluster DNS names.
	for _, cmName := range w.MountedConfigMaps {
		cm := configMaps[w.Namespace+"/"+cmName]
		if len(cm) == 0 {
			continue
		}
		for fileKey, body := range cm {
			lowerKey := strings.ToLower(fileKey)
			if len(body) == 0 || len(body) > maxConfigValueBytes ||
				strings.HasSuffix(lowerKey, ".crt") ||
				strings.HasSuffix(lowerKey, ".pem") ||
				strings.HasSuffix(lowerKey, ".key") ||
				strings.HasSuffix(lowerKey, ".pub") {
				continue
			}
			srcLabel := "ConfigMap " + cmName + "/" + fileKey
			for _, m := range reSchemeHost.FindAllStringSubmatch(body, -1) {
				port, _ := strconv.Atoi(m[3])
				add(m[2], port, m[1], srcLabel, m[0])
			}
			for _, m := range reHostPort.FindAllStringSubmatch(body, -1) {
				port, _ := strconv.Atoi(m[2])
				add(m[1], port, "", srcLabel, m[0])
			}
		}
	}
	return out
}

// resolveClusterServiceHost checks whether a host refers to a Kubernetes Service
// in the cluster (same-ns short name, svc.ns, svc.ns.svc, svc.ns.svc.cluster.local).
func resolveClusterServiceHost(host, sourceNS string, svcIndex map[string]ServiceInput) (ServiceInput, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return ServiceInput{}, false
	}
	// Strip cluster DNS suffixes.
	for _, suf := range []string{".svc.cluster.local", ".svc"} {
		if strings.HasSuffix(h, suf) {
			h = strings.TrimSuffix(h, suf)
			break
		}
	}
	// Try <svc>.<ns>
	if dot := strings.Index(h, "."); dot > 0 {
		svcName := h[:dot]
		ns := h[dot+1:]
		if !strings.Contains(ns, ".") {
			if svc, ok := svcIndex[ns+"/"+svcName]; ok {
				return svc, true
			}
		}
		return ServiceInput{}, false
	}
	// Same-namespace short name
	if svc, ok := svcIndex[sourceNS+"/"+h]; ok {
		return svc, true
	}
	return ServiceInput{}, false
}

// externalServiceRule classifies external hostnames into clean architecture labels + tech.
type externalServiceRule struct {
	match    string // substring matched on lowercased host
	label    string
	tech     string
	category string
}

var externalServiceRules = []externalServiceRule{
	// Databases / Managed Cloud Data
	{match: ".rds.amazonaws.com", label: "AWS RDS", tech: "postgres", category: "database"},
	{match: ".redshift.amazonaws.com", label: "AWS Redshift", tech: "database", category: "database"},
	{match: ".cache.amazonaws.com", label: "AWS ElastiCache", tech: "redis", category: "cache"},
	{match: ".es.amazonaws.com", label: "AWS OpenSearch", tech: "elasticsearch", category: "search"},
	{match: ".dynamodb.", label: "AWS DynamoDB", tech: "database", category: "database"},
	{match: ".mongodb.net", label: "MongoDB Atlas", tech: "mongodb", category: "database"},
	{match: ".neon.tech", label: "Neon Postgres", tech: "postgres", category: "database"},
	{match: ".supabase.co", label: "Supabase", tech: "postgres", category: "database"},
	{match: ".snowflakecomputing.com", label: "Snowflake", tech: "database", category: "database"},
	{match: ".clickhouse.cloud", label: "ClickHouse Cloud", tech: "clickhouse", category: "database"},
	{match: ".upstash.io", label: "Upstash Redis", tech: "redis", category: "cache"},
	{match: ".confluent.cloud", label: "Confluent Kafka", tech: "kafka", category: "queue"},
	// Cloud Storage & Infra
	{match: ".s3.", label: "AWS S3", tech: "storage", category: "storage"},
	{match: "s3.amazonaws.com", label: "AWS S3", tech: "storage", category: "storage"},
	{match: ".kafka.", label: "AWS MSK", tech: "kafka", category: "queue"},
	{match: "email-smtp.", label: "AWS SES", tech: "email", category: "email"},
	{match: "sqs.", label: "AWS SQS", tech: "queue", category: "queue"},
	{match: "sns.", label: "AWS SNS", tech: "queue", category: "queue"},
	{match: ".amazonaws.com", label: "AWS API", tech: "cloud", category: "cloud"},
	{match: "storage.googleapis.com", label: "Google Cloud Storage", tech: "storage", category: "storage"},
	{match: ".googleapis.com", label: "Google Cloud API", tech: "cloud", category: "cloud"},
	{match: ".blob.core.windows.net", label: "Azure Blob Storage", tech: "storage", category: "storage"},
	{match: ".azure.com", label: "Azure API", tech: "cloud", category: "cloud"},
	// Auth / Identity
	{match: ".auth0.com", label: "Auth0", tech: "auth", category: "auth"},
	{match: ".okta.com", label: "Okta", tech: "auth", category: "auth"},
	{match: ".clerk.accounts.dev", label: "Clerk", tech: "auth", category: "auth"},
	{match: ".clerk.com", label: "Clerk", tech: "auth", category: "auth"},
	{match: "accounts.google.com", label: "Google Auth", tech: "auth", category: "auth"},
	{match: "login.microsoftonline.com", label: "Microsoft Entra ID", tech: "auth", category: "auth"},
	// Payments / Comms / Analytics / AI
	{match: "stripe.com", label: "Stripe", tech: "payment", category: "payment"},
	{match: "twilio.com", label: "Twilio", tech: "messaging", category: "messaging"},
	{match: "sendgrid.net", label: "SendGrid", tech: "email", category: "email"},
	{match: "postmarkapp.com", label: "Postmark", tech: "email", category: "email"},
	{match: "posthog.com", label: "PostHog", tech: "analytics", category: "analytics"},
	{match: "segment.io", label: "Segment", tech: "analytics", category: "analytics"},
	{match: "mixpanel.com", label: "Mixpanel", tech: "analytics", category: "analytics"},
	{match: "slack.com", label: "Slack", tech: "messaging", category: "messaging"},
	{match: "api.openai.com", label: "OpenAI", tech: "ai", category: "ai"},
	{match: "api.anthropic.com", label: "Anthropic", tech: "ai", category: "ai"},
	{match: "generativelanguage.googleapis.com", label: "Google Gemini", tech: "ai", category: "ai"},
	{match: "api.github.com", label: "GitHub API", tech: "git", category: "scm"},
	{match: "datadoghq.com", label: "Datadog", tech: "monitoring", category: "monitoring"},
	{match: "sentry.io", label: "Sentry", tech: "monitoring", category: "monitoring"},
	{match: "pagerduty.com", label: "PagerDuty", tech: "monitoring", category: "monitoring"},
}

func isKnownExternalServiceHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, rule := range externalServiceRules {
		if strings.Contains(h, rule.match) {
			return true
		}
	}
	return false
}

func isValidExternalHost(host string, selfHosts map[string]bool, clusterNS map[string]bool) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || !strings.Contains(h, ".") {
		return false
	}
	if selfHosts[h] {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		// Ignore private / loopback IPs from static env parsing (live traffic handles IPs separately).
		return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast()
	}
	if strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".cluster.local") ||
		strings.HasSuffix(h, ".example") ||
		strings.HasSuffix(h, ".example.com") ||
		strings.HasSuffix(h, ".example.org") ||
		strings.HasSuffix(h, ".invalid") ||
		strings.HasSuffix(h, ".test") ||
		h == "example.com" || h == "example.org" {
		return false
	}
	// Reject 2-label in-cluster DNS shortcuts like "opentelemetry-collector.observability"
	// where the second label is an existing cluster namespace or platform namespace.
	parts := strings.Split(h, ".")
	if len(parts) == 2 && (clusterNS[parts[1]] || isPlatformNamespace(parts[1])) {
		return false
	}
	// Must have a plausible TLD (letters only, >=2 chars).
	tld := parts[len(parts)-1]
	if len(tld) < 2 {
		return false
	}
	for _, r := range tld {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func classifyExternalEndpoint(host string, port int) (id, displayName, tech string) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	// Strip scheme if accidentally passed
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			h = strings.ToLower(u.Hostname())
		}
	}
	for _, rule := range externalServiceRules {
		if strings.Contains(h, rule.match) {
			return "external/" + strings.ToLower(strings.ReplaceAll(rule.label, " ", "-")), rule.label, rule.tech
		}
	}
	if h == "" || h == "world" || h == "internet" || h == "external" {
		if dt, ok := matchDataPort(port); ok {
			return fmt.Sprintf("external/%s-%d", dt, port), fmt.Sprintf("External %s (:%d)", strings.ToUpper(dt[:1])+dt[1:], port), dt
		}
		return "external/internet", "External Internet", "external"
	}
	// Raw IP fallback
	if ip := net.ParseIP(h); ip != nil {
		if dt, ok := matchDataPort(port); ok {
			return fmt.Sprintf("external/%s-%s", dt, h), fmt.Sprintf("%s (%s)", strings.ToUpper(dt[:1])+dt[1:], h), dt
		}
		if ip.IsPrivate() {
			return "external/private-" + h, "Private Endpoint (" + h + ")", "network"
		}
		return "external/ip-" + h, h, "external"
	}
	// Registrable domain (e.g. api.foo.com -> foo.com) for clean grouping
	parts := strings.Split(h, ".")
	domain := h
	if len(parts) >= 3 {
		// Keep last 2 labels unless co.uk / com.au style
		last2 := parts[len(parts)-2] + "." + parts[len(parts)-1]
		if len(parts[len(parts)-2]) <= 3 && len(parts[len(parts)-1]) == 2 && len(parts) >= 3 {
			domain = strings.Join(parts[len(parts)-3:], ".")
		} else {
			domain = last2
		}
	}
	tech = "external"
	if dt, ok := matchDataPort(port); ok {
		tech = dt
	} else if port == 443 {
		tech = "https"
	}
	return "external/" + domain, domain, tech
}

func protocolForPort(port int, scheme string) string {
	switch strings.ToLower(scheme) {
	case "https":
		return "HTTPS"
	case "http":
		return "HTTP"
	case "grpc", "grpcs":
		return "gRPC"
	case "postgres", "postgresql":
		return "PostgreSQL"
	case "redis", "rediss":
		return "Redis"
	case "mysql":
		return "MySQL"
	case "mongodb", "mongodb+srv":
		return "MongoDB"
	case "amqp", "amqps":
		return "AMQP"
	case "kafka":
		return "Kafka"
	}
	switch port {
	case 80, 8080, 8000, 3000, 5000:
		return "HTTP"
	case 443, 8443:
		return "HTTPS"
	case 50051, 9090:
		return "gRPC"
	case 5432:
		return "PostgreSQL"
	case 6379:
		return "Redis"
	case 3306:
		return "MySQL"
	case 27017:
		return "MongoDB"
	case 9092:
		return "Kafka"
	case 5672:
		return "AMQP"
	case 4222:
		return "NATS"
	case 8123:
		return "ClickHouse"
	case 9200:
		return "Elasticsearch"
	case 53:
		return "DNS"
	}
	return ""
}
