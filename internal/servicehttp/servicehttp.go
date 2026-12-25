package servicehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

const (
	curlTimeout      = 10 * time.Second
	curlMaxBodyBytes = 512 * 1024 // cap the previewed response body at 512 KiB
)

// namespace/service names are DNS-1123 subdomains; the port must be numeric (we
// dial host:port directly). Both are validated before being spliced into the
// cluster-DNS target so a crafted value can't change what we connect to.
var (
	curlNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	curlPortRe = regexp.MustCompile(`^[0-9]{1,5}$`)
)

type Request struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`   // Service name
	Port      string `json:"port"`   // numeric port
	Scheme    string `json:"scheme"` // "http" (default) or "https"
	Path      string `json:"path"`   // request path, defaults to "/"
}

type Response struct {
	Status           int               `json:"status"`
	StatusText       string            `json:"statusText"` // canonical reason phrase, e.g. "OK", "Service Unavailable"
	DurationMs       int64             `json:"durationMs"`
	Headers          map[string]string `json:"headers"`
	Body             string            `json:"body"`
	Truncated        bool              `json:"truncated"`
	BodyBytes        int               `json:"bodyBytes"` // captured bytes before MCP clipping; not the full response size
	HeadersTruncated bool              `json:"headersTruncated,omitempty"`
	BodyEncodingLoss bool              `json:"bodyEncodingLoss,omitempty"`
	// Error is set when the response was received but reading its body failed
	// (e.g. the target stalled until the timeout). Status/body still reflect
	// whatever arrived so a partial response isn't silently shown as success.
	Error string `json:"error,omitempty"`
}

// curlDialClient builds the client used to dial a Service directly. It sends no
// Kubernetes credentials (a plain HTTP client, unlike the apiserver services/proxy
// which forwards the caller's Authorization/Impersonate headers to the backend),
// disables redirect-following (don't chase a Service-controlled 3xx), and skips
// TLS verification (internal Services routinely serve self-signed/internal-CA
// certs and we're inspecting the response, not establishing trust — and nothing
// sensitive is sent).
func curlDialClient() *http.Client {
	return &http.Client{
		Timeout: curlTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			TLSClientConfig:        &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // diagnostic curl; no creds sent
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 64 * 1024,
		},
	}
}

// friendlyDialError turns a Go dial/transport error into operator-readable text.
func friendlyDialError(err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "Client.Timeout"):
		return fmt.Sprintf("No response within %s — check Service endpoints, the port, and network policies or routing from Radar's namespace.", curlTimeout)
	case strings.Contains(msg, "no such host"):
		return "Could not resolve the Service — check the name/namespace, or it may not exist."
	case strings.Contains(msg, "connection refused"):
		return "Connection refused — no pod is accepting connections on this port (the Service may have no ready endpoints)."
	default:
		return "Could not reach the Service: " + msg
	}
}

// authorizeCurl checks the caller may reach the Service. Direct-dial bypasses the
// apiserver, so we re-create the authorization it would have enforced for
// services/proxy as the calling user, or as Radar's ServiceAccount on an
// unauthenticated MCP listener. The no-auth UI retains operator access. A
// refusal by Radar's constrained impersonation, not the caller's own
// permissions, comes back as its error code.
func authorizeCurl(ctx context.Context, conn *k8s.Connection, namespace, name string, requireServiceAccountPermission bool) (allowed bool, refusalCode string, err error) {
	user := auth.UserFromContext(ctx)
	attrs := &authv1.ResourceAttributes{
		Namespace:   namespace,
		Verb:        "get",
		Resource:    "services",
		Subresource: "proxy",
		Name:        name,
	}
	if user == nil {
		// The existing no-auth UI uses the operator's network access. External
		// agents additionally need an explicit services/proxy grant to Radar.
		if !requireServiceAccountPermission {
			return true, "", nil
		}
		client := conn.Client()
		if client == nil {
			return false, "", fmt.Errorf("k8s client not initialized")
		}
		result, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: attrs}}, metav1.CreateOptions{})
		if err != nil {
			return false, "", err
		}
		return result.Status.Allowed, "", nil
	}
	if pkgauth.UserTokenMode() && !user.System {
		// No impersonation to fall back on: a person reaches a Service only
		// with their own token, and the API server answers as them.
		if user.Token == "" {
			return false, "", nil
		}
		client := k8s.ClientFromContext(ctx)
		if client == nil {
			return false, "", fmt.Errorf("k8s client not initialized")
		}
		result, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: attrs},
		}, metav1.CreateOptions{})
		if err != nil {
			return false, "", err
		}
		return result.Status.Allowed, "", nil
	}
	// Radar dials the Service itself, so in constrained mode the operator's
	// ceiling must allow what the user would have done through the proxy.
	switch k8s.ImpersonationBlockReason(ctx, user) {
	case k8s.ReasonIdentityUnsupported:
		return false, k8s.ErrorCodeIdentityUnsupported, nil
	case k8s.ReasonImpersonationUnavailable:
		return false, k8s.ErrorCodeImpersonationUnavailable, nil
	}
	client := conn.Client()
	if client == nil {
		return false, "", fmt.Errorf("k8s client not initialized")
	}
	review := &authv1.SubjectAccessReview{
		Spec: authv1.SubjectAccessReviewSpec{
			User:               user.Username,
			Groups:             user.Groups,
			ResourceAttributes: attrs,
		},
	}
	result, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil || !result.Status.Allowed {
		return false, "", err
	}
	if allowed, err = k8s.CeilingAllows(ctx, *attrs); err != nil || allowed {
		return allowed, "", err
	}
	return false, k8s.ErrorCodeRadarCeiling, nil
}

func impersonationRefusal(code string, user *auth.User, namespace string) *Error {
	switch code {
	case k8s.ErrorCodeIdentityUnsupported:
		return &Error{Status: http.StatusForbidden, Message: k8s.IdentityRefusal(user), Code: code}
	case k8s.ErrorCodeImpersonationUnavailable:
		return &Error{Status: http.StatusServiceUnavailable, Message: k8s.ImpersonationUnavailableMessage, Code: code}
	}
	message := k8s.RadarCeilingMessage + ": Radar isn't allowed to reach this Service (get services/proxy)."
	if need, ok := k8s.CeilingNeedFor(authv1.ResourceAttributes{Namespace: namespace, Resource: "services", Subresource: "proxy", Verb: "get"}); ok {
		message = k8s.RadarCeilingMessage + ": needs " + need.String() + "."
	}
	return &Error{Status: http.StatusForbidden, Message: message, Code: code}
}

// Error carries the REST status; MCP renders Message as a tool error. Code is
// set when Radar's constrained impersonation refused the request.
type Error struct {
	Status  int
	Message string
	Code    string
}

func (e *Error) Error() string { return e.Message }

// Do issues a single server-side GET to an in-cluster Service by
// dialing its Service hostname. This preserves UI support for headless, alias and
// manually routed Services. This is the Cloud-safe stand-in for
// port-forward when the question is "what does this endpoint return": the request
// originates in-cluster and the response flows back to the browser. Critically it
// dials the Service directly rather than via the apiserver services/proxy — the
// latter forwards the caller's Kubernetes credentials to the workload, which would
// leak Radar's token to anything you curl. Authorization is re-created with an
// explicit SubjectAccessReview.
func Do(ctx context.Context, req Request) (Response, error) {
	return do(ctx, req, requestService, false)
}

// DoForMCP requires a selector-backed ClusterIP Service and adds ServiceAccount
// authorization on a no-auth agent listener. Service routing is not tenant isolation.
// Signed-in users have the same caller authorization on both transports.
func DoForMCP(ctx context.Context, req Request) (Response, error) {
	return do(ctx, req, requestService, true)
}

func do(ctx context.Context, req Request, send func(context.Context, string, string) (Response, error), mcpRequest bool) (Response, error) {
	// Direct dial only works from inside the cluster network (Cloud / in-cluster).
	// Locally you'd port-forward instead.
	if !k8s.IsInCluster() {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "Service curl is only available when Radar runs in-cluster"}
	}

	req.Namespace = strings.TrimSpace(req.Namespace)
	req.Name = strings.TrimSpace(req.Name)
	req.Port = strings.TrimSpace(req.Port)
	if !curlNameRe.MatchString(req.Namespace) {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "invalid namespace"}
	}
	if !curlNameRe.MatchString(req.Name) {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "invalid service name"}
	}
	port, portErr := strconv.Atoi(req.Port)
	if !curlPortRe.MatchString(req.Port) || portErr != nil || port < 1 || port > 65535 {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "invalid port"}
	}

	scheme := strings.ToLower(strings.TrimSpace(req.Scheme))
	if scheme == "" {
		scheme = "http"
	}
	if scheme != "http" && scheme != "https" {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "scheme must be http or https"}
	}

	path := req.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.ContainsAny(path, "\r\n") {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "invalid path"}
	}

	// A blocked person reaches nothing in a blocked namespace through Radar,
	// the same as through the API server's services/proxy.
	if msg, refused := k8s.BlockedRefusal(auth.UserFromContext(ctx), req.Namespace, "get", "", "services", "proxy", req.Name); refused {
		return Response{}, &Error{Status: http.StatusForbidden, Message: msg}
	}

	conn := k8s.BoundOrCurrent(ctx)
	if allowed, refusal, err := authorizeCurl(ctx, conn, req.Namespace, req.Name, mcpRequest); err != nil {
		log.Printf("[servicehttp] Failed to authorize curl %s/%s: %v", req.Namespace, req.Name, err)
		return Response{}, &Error{Status: http.StatusInternalServerError, Message: "authorization check failed"}
	} else if refusal != "" {
		return Response{}, impersonationRefusal(refusal, auth.UserFromContext(ctx), req.Namespace)
	} else if !allowed {
		if mcpRequest && auth.UserFromContext(ctx) == nil {
			return Response{}, &Error{Status: http.StatusForbidden, Message: "Radar's ServiceAccount lacks get services/proxy on this Service; ask the operator to configure that permission."}
		}
		return Response{}, &Error{Status: http.StatusForbidden, Message: "You don't have permission to reach this Service (requires get services/proxy)."}
	}

	// Resolve the Service from cache before dialing: this confirms it exists, that
	// the requested port is real, and — critically — lets us build the dial target
	// from the trusted cache object's fields rather than the raw request, so a
	// crafted name/namespace/port can never steer where we connect.
	cache := conn.ResourceCache()
	if cache == nil || cache.Services() == nil {
		return Response{}, &Error{Status: http.StatusServiceUnavailable, Message: "Service cache not ready"}
	}
	svc, err := cache.Services().Services(req.Namespace).Get(req.Name)
	if err != nil {
		return Response{}, &Error{Status: http.StatusNotFound, Message: "Service not found"}
	}
	// Reject aliases and manual routing; selectors are not a network-isolation
	// boundary. EndpointSlice writers still control where a Service routes.
	if mcpRequest && (svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0) {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "Service curl requires a selector-backed Service; ExternalName and manually routed Services are not supported"}
	}
	matchedPort := int32(-1)
	for _, p := range svc.Spec.Ports {
		if fmt.Sprintf("%d", p.Port) == req.Port && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			matchedPort = p.Port
			break
		}
	}
	if matchedPort < 0 {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "Service has no TCP port with that number; HTTP requires TCP"}
	}

	host := fmt.Sprintf("%s.%s.svc.cluster.local", svc.Name, svc.Namespace)
	dialHost := host
	if mcpRequest {
		// MCP pins the Service IP rather than following aliases through DNS.
		ip := net.ParseIP(svc.Spec.ClusterIP)
		if ip == nil {
			return Response{}, &Error{Status: http.StatusBadRequest, Message: "Service curl requires a ClusterIP; use the Radar UI or port-forward for headless Services"}
		}
		dialHost = ip.String()
	}
	target := scheme + "://" + net.JoinHostPort(dialHost, strconv.Itoa(int(matchedPort))) + path
	return send(ctx, target, host)
}

func requestService(ctx context.Context, target, serviceHost string) (Response, error) {
	ctx, cancel := context.WithTimeout(ctx, curlTimeout)
	defer cancel()

	preq, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Response{}, &Error{Status: http.StatusBadRequest, Message: "invalid target"}
	}

	start := time.Now()
	client := curlDialClient()
	if serviceHost != "" {
		preq.Host = net.JoinHostPort(serviceHost, preq.URL.Port())
		client.Transport.(*http.Transport).TLSClientConfig.ServerName = serviceHost
	}
	resp, err := client.Do(preq)
	if err != nil {
		return Response{}, &Error{Status: http.StatusBadGateway, Message: friendlyDialError(err)}
	}
	defer resp.Body.Close()

	// Read one byte past the cap so we can flag truncation without loading a huge body.
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, curlMaxBodyBytes+1))
	truncated := len(body) > curlMaxBodyBytes
	if truncated {
		body = body[:curlMaxBodyBytes]
	}
	dur := time.Since(start).Milliseconds()

	// A read error after headers arrived means the target stalled or reset
	// mid-body. Surface it rather than passing off a partial body as a clean
	// response — diagnosing that stall is the whole point of the curl.
	var curlErr string
	if readErr != nil {
		if ctx.Err() != nil {
			curlErr = fmt.Sprintf("response timed out after %s (headers received, body incomplete)", curlTimeout)
		} else {
			curlErr = fmt.Sprintf("error reading response body: %v", readErr)
		}
	}

	headers := make(map[string]string, len(resp.Header))
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}

	return Response{
		Status:     resp.StatusCode,
		StatusText: http.StatusText(resp.StatusCode),
		DurationMs: dur,
		Headers:    headers,
		Body:       string(body),
		Truncated:  truncated,
		BodyBytes:  len(body),
		Error:      curlErr,
	}, nil
}
