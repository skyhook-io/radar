package k8s

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const helmUnreachableMessage = `failed to list helm releases: Kubernetes cluster unreachable: Get "https://127.0.0.1:64287/version": dial tcp 127.0.0.1:64287: connect: connection refused`

func withClusterLivenessProbe(t *testing.T, probe func(context.Context) error) {
	t.Helper()
	// Helm's detector flags only where a reachability watcher could clear it.
	t.Cleanup(SetTestReachabilityChecks(time.Hour, time.Hour, func(context.Context, *rest.Config) error { return nil }))
	previous := clusterLivenessProbe
	clusterLivenessProbe = probe
	t.Cleanup(func() { clusterLivenessProbe = previous })
}

func TestFlagIfClusterUnreachable(t *testing.T) {
	ResetTestState()
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo", ClusterName: "demo"})
	id := ServingConnectionID()
	probeCalls := 0
	withClusterLivenessProbe(t, func(context.Context) error {
		probeCalls++
		return errors.New("still unreachable")
	})

	if !FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("FlagIfClusterUnreachable returned false for a confirmed transport failure")
	}
	got := GetConnectionStatus()
	if got.State != StateConnected || got.ConnectionID != id || got.Context != "kind-demo" {
		t.Fatalf("status = %+v, want the same connection still connected", got)
	}
	if got.APIUnreachableSince == "" {
		t.Fatal("APIUnreachableSince not published")
	}

	callbacks := 0
	OnConnectionChange(func(ConnectionStatus) { callbacks++ })
	if !FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("FlagIfClusterUnreachable returned false while already flagged")
	}
	if probeCalls != 1 || callbacks != 0 {
		t.Fatalf("probeCalls = %d, callbacks = %d; an already flagged connection needs neither", probeCalls, callbacks)
	}
}

func TestFlagIfClusterUnreachableIgnoresRecoveredCluster(t *testing.T) {
	ResetTestState()
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo"})
	withClusterLivenessProbe(t, func(context.Context) error { return nil })

	if FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("FlagIfClusterUnreachable returned true after the liveness probe answered")
	}
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("APIUnreachableSince = %q, want unset", got.APIUnreachableSince)
	}
}

func TestFlagIfClusterUnreachableHandlesRawHelmErrors(t *testing.T) {
	for _, message := range []string{
		`failed to list helm releases: Get "https://127.0.0.1:64287/api/v1/secrets": dial tcp 127.0.0.1:64287: connect: connection refused`,
		`failed to list helm releases: Get "https://127.0.0.1:64287/api/v1/secrets": context deadline exceeded`,
	} {
		ResetTestState()
		PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo"})
		withClusterLivenessProbe(t, func(context.Context) error { return errors.New("still unreachable") })
		if !FlagIfClusterUnreachable(message) {
			t.Fatalf("FlagIfClusterUnreachable returned false for %q", message)
		}
		if got := GetConnectionStatus(); got.State != StateConnected || got.APIUnreachableSince == "" {
			t.Fatalf("status = %+v, want connected and flagged", got)
		}
	}
}

func TestFlagIfClusterUnreachableNeedsAServingConnection(t *testing.T) {
	ResetTestState()
	withClusterLivenessProbe(t, func(context.Context) error { return errors.New("still unreachable") })
	if FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("FlagIfClusterUnreachable returned true with nothing serving")
	}
}

func TestFlagIfClusterUnreachableIgnoresNonClusterNetworkErrors(t *testing.T) {
	ResetTestState()
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo"})

	if FlagIfClusterUnreachable(`failed to update chart repository: Get "https://charts.example.test/index.yaml": dial tcp: no such host`) {
		t.Fatal("FlagIfClusterUnreachable returned true for chart repository network error")
	}
	if got := GetConnectionStatus(); got.State != StateConnected || got.APIUnreachableSince != "" {
		t.Fatalf("status = %+v, want connected and not flagged", got)
	}
}

func withContextExecAuth(t *testing.T, enabled bool) {
	t.Helper()
	prev := SetTestContextUsesExec(enabled)
	t.Cleanup(func() {
		SetTestContextUsesExec(prev)
	})
}

func TestClassifyError(t *testing.T) {
	tests := []struct {
		name     string
		err      string
		execAuth bool
		want     string
	}{
		{
			name: "rbac forbidden",
			err:  `deployments.apps is forbidden: User "alice" cannot list resource`,
			want: "rbac",
		},
		{
			name: "aws sso expired",
			err:  "SSOProviderInvalidToken: the SSO session has expired or is invalid; run aws sso login",
			want: "auth",
		},
		{
			name: "client-go exec credential failure is auth",
			err:  `failed to connect to cluster: Get "https://example.eks.amazonaws.com/version": getting credentials: exec: executable aws failed with exit code 255`,
			want: "auth",
		},
		{
			name: "server 401 client-go phrasing is auth-rejected",
			err:  "failed to connect to cluster: the server has asked for the client to provide credentials",
			want: "auth-rejected",
		},
		{
			name: "bare unauthorized is auth-rejected",
			err:  "Unauthorized",
			want: "auth-rejected",
		},
		{
			name: "missing context source is config",
			err:  `kubeconfig source for context "prod" is unavailable: stat: no such file or directory`,
			want: "config",
		},
		{
			name: "http 401 authentication required is auth-rejected",
			err:  `the server responded with the status code 401 but did not return more information: Authentication required`,
			want: "auth-rejected",
		},
		{
			name: "exec failure quoting server unauthorized stays auth",
			err:  "getting credentials: exec: executable aws failed with exit code 255: UnauthorizedException: invalid grant",
			want: "auth",
		},
		{
			name: "unrelated provide credentials text is not a server 401 fingerprint",
			err:  "helper failed to provide credentials",
			want: "unknown",
		},
		{
			name: "proxy authentication required is not a Kubernetes 401",
			err:  `Get "https://cluster.example/version": Proxy Authentication Required`,
			want: "unknown",
		},
		{
			name: "plain context deadline is timeout without exec auth",
			err:  "failed to connect to cluster: context deadline exceeded",
			want: "timeout",
		},
		{
			name: "cluster unreachable context deadline is timeout without exec auth",
			err:  "failed to connect to cluster: cluster unreachable: context deadline exceeded",
			want: "timeout",
		},
		{
			name:     "exec auth context deadline stays timeout",
			err:      "failed to connect to cluster: context deadline exceeded",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth plugin timeout wrapper stays timeout",
			err:      "failed to connect to cluster: auth plugin timeout: context deadline exceeded",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth cluster unreachable context deadline stays timeout",
			err:      "failed to connect to cluster: cluster unreachable: context deadline exceeded",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth cluster unreachable io timeout stays timeout",
			err:      "failed to connect to cluster: cluster unreachable: i/o timeout",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth read io timeout stays timeout",
			err:      "read tcp 10.0.0.1:443: i/o timeout",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth tls handshake timeout stays timeout",
			err:      "net/http: TLS handshake timeout",
			execAuth: true,
			want:     "timeout",
		},
		{
			name:     "exec auth connection refused is network",
			err:      "failed to connect to cluster: dial tcp 127.0.0.1:6443: connect: connection refused",
			execAuth: true,
			want:     "network",
		},
		{
			name:     "exec auth connection reset is network",
			err:      "failed to connect to cluster: read tcp 10.0.0.1:443: connection reset by peer",
			execAuth: true,
			want:     "network",
		},
		{
			name: "credentials word outside auth phrase is unknown",
			err:  "loaded kubeconfig credentials-cache metadata",
			want: "unknown",
		},
		{
			name: "missing kubeconfig is config",
			err:  "failed to build kubeconfig from /Users/alice/.kube/config: invalid configuration: no configuration has been provided, try setting KUBERNETES_MASTER environment variable",
			want: "config",
		},
		{
			name: "context switch kubeconfig load failure is config",
			err:  `failed to switch context: failed to load kubeconfig: error loading config file "/Users/alice/.kube/broken": yaml: line 3`,
			want: "config",
		},
		{
			name: "context switch missing context is config",
			err:  `failed to switch context: selected context not found: "prod"`,
			want: "config",
		},
		{
			name: "context switch client setup failure is config",
			err:  `failed to switch context: selected context client setup failed for "prod": unable to read certificate-authority /Users/alice/acme/ca.crt`,
			want: "config",
		},
		{
			name: "no context configured is config",
			err:  "no context configured",
			want: "config",
		},
		{
			name: "missing current context is config",
			err:  `context was not found for specified context: prod`,
			want: "config",
		},
		{
			name: "mtls proxy rejecting client cert is tls",
			err:  `failed to connect to cluster: Get "https://10.0.0.1:6443/version": remote error: tls: bad certificate`,
			want: "tls",
		},
		{
			name: "mtls proxy requiring client cert is tls",
			err:  `Get "https://10.0.0.1:6443/version": remote error: tls: certificate required`,
			want: "tls",
		},
		{
			name: "mtls proxy unknown certificate is tls",
			err:  `Get "https://teleport.example.com/version": remote error: tls: unknown certificate authority`,
			want: "tls",
		},
		{
			name: "oidc refresh token expired is auth",
			err:  `Get "https://api.example.com/version": failed to refresh token: oauth2: cannot fetch token: 400 Bad Request Response: {"error":"invalid_grant","error_description":"Token is not active"}`,
			want: "auth",
		},
		{
			name: "oidc no refresh token is auth",
			err:  "No valid id-token, and cannot refresh without refresh-token",
			want: "auth",
		},
		{
			name: "exec plugin cert path without wrapper is auth",
			err:  `Get "https://teleport.example.com/version": exec: executable tsh failed with exit code 1`,
			want: "auth",
		},
		{
			name: "unreadable token file is auth",
			err:  `failed to read token file "/var/run/secrets/kubernetes.io/serviceaccount/token": open /var/run/secrets/kubernetes.io/serviceaccount/token: no such file or directory`,
			want: "auth",
		},
		{
			name: "missing auth provider plugin is config",
			err:  `no Auth Provider found for name "oidc"`,
			want: "config",
		},
		{
			name: "unknown",
			err:  "something novel happened",
			want: "unknown",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withContextExecAuth(t, tt.execAuth)
			if got := ClassifyError(errors.New(tt.err)); got != tt.want {
				t.Fatalf("ClassifyError(%q) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestClassifyErrorTypedErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "typed unauthorized is auth-rejected",
			err:  apierrors.NewUnauthorized("token expired"),
			want: "auth-rejected",
		},
		{
			name: "typed forbidden is rbac",
			err:  apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("denied")),
			want: "rbac",
		},
		{
			name: "typed server timeout is timeout",
			err:  apierrors.NewServerTimeout(schema.GroupResource{Resource: "pods"}, "list", 1),
			want: "timeout",
		},
		{
			name: "typed request timeout is timeout",
			err:  apierrors.NewTimeoutError("server slow", 1),
			want: "timeout",
		},
		{
			name: "context deadline is timeout",
			err:  context.DeadlineExceeded,
			want: "timeout",
		},
		{
			name: "dns error is network",
			err:  &url.Error{Op: "Get", URL: "https://cluster.example", Err: &net.DNSError{Err: "no such host", Name: "cluster.example"}},
			want: "network",
		},
		{
			name: "url-wrapped unrecognized roundtripper failure stays unknown",
			// http.Client wraps EVERYTHING a RoundTripper returns in url.Error,
			// and the RoundTripper chain is the credential chain — an unknown
			// credential failure must not earn a confident "network" verdict.
			err:  &url.Error{Op: "Get", URL: "https://cluster.example/version", Err: errors.New("novel credential provider failure")},
			want: "unknown",
		},
		{
			name: "url-wrapped exec credential failure is auth",
			err: fmt.Errorf("failed to connect to cluster: %w", &url.Error{
				Op:  "Get",
				URL: "https://example.eks.amazonaws.com/version",
				Err: errors.New("getting credentials: exec: executable aws failed with exit code 255"),
			}),
			want: "auth",
		},
		{
			name: "url-wrapped aws sso expiry is auth",
			err: fmt.Errorf("failed to connect to cluster: %w", &url.Error{
				Op:  "Get",
				URL: "https://example.eks.amazonaws.com/version",
				Err: errors.New("SSOProviderInvalidToken: the SSO session has expired or is invalid; run aws sso login"),
			}),
			want: "auth",
		},
		{
			name: "wrapped auth plugin deadline stays timeout",
			err:  fmt.Errorf("auth plugin timeout: %w", context.DeadlineExceeded),
			want: "timeout",
		},
		{
			name: "tls unknown authority is tls",
			err: &url.Error{
				Op:  "Get",
				URL: "https://cluster.example/version",
				Err: x509.UnknownAuthorityError{Cert: &x509.Certificate{}},
			},
			want: "tls",
		},
		{
			name: "pointer tls unknown authority is tls",
			err: &url.Error{
				Op:  "Get",
				URL: "https://cluster.example/version",
				Err: &x509.UnknownAuthorityError{Cert: &x509.Certificate{}},
			},
			want: "tls",
		},
		{
			name: "stringified x509 cluster unreachable is tls",
			err:  errors.New(`Kubernetes cluster unreachable: Get "https://cluster.example/version": tls: failed to verify certificate: x509: certificate signed by unknown authority`),
			want: "tls",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClassifyError(tt.err); got != tt.want {
				t.Fatalf("ClassifyError(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestClassifyErrorNil(t *testing.T) {
	if got := ClassifyError(nil); got != "" {
		t.Fatalf("ClassifyError(nil) = %q, want empty", got)
	}
}

func TestLateConnectionPublicationsPreserveStoppedSwitch(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	t.Cleanup(SetTestReachabilityChecks(time.Hour, time.Hour, func(context.Context, *rest.Config) error { return nil }))
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "previous"})
	startup := OperationContext()
	started, release := make(chan struct{}), make(chan struct{})
	clusterLivenessProbe = func(context.Context) error {
		close(started)
		<-release
		return errors.New("previous cluster is unreachable")
	}
	done := make(chan bool, 1)
	go func() {
		done <- FlagIfClusterUnreachable("Kubernetes cluster unreachable: dial tcp: connection refused")
	}()
	<-started
	CancelOngoingOperations()
	RetireServingConnection()
	PublishTestConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: "target", ErrorType: switchStoppedErrorType})
	close(release)
	if <-done || SetConnectionStatusIfCurrent(startup, ConnectionStatus{State: StateConnected, Context: "previous"}) || GetConnectionStatus().ErrorType != switchStoppedErrorType {
		t.Fatal("old liveness or startup result overwrote a stopped switch")
	}
}

func TestFlagIfClusterUnreachableIgnoresProbeSetupFailures(t *testing.T) {
	ResetTestState()
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo"})
	withClusterLivenessProbe(t, func(context.Context) error {
		return fmt.Errorf("%w: open /ca.crt: no such file", errProbeSetup)
	})
	if FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("flagged on a probe that never reached the endpoint")
	}
	if got := GetConnectionStatus(); got.APIUnreachableSince != "" {
		t.Fatalf("status = %+v, want unflagged", got)
	}
}

func TestFlagIfClusterUnreachableNeedsReachabilityChecks(t *testing.T) {
	ResetTestState()
	PublishTestConnectionStatus(ConnectionStatus{State: StateConnected, Context: "kind-demo"})
	previous := clusterLivenessProbe
	clusterLivenessProbe = func(context.Context) error { return errors.New("still unreachable") }
	t.Cleanup(func() { clusterLivenessProbe = previous })
	if FlagIfClusterUnreachable(helmUnreachableMessage) {
		t.Fatal("flagged with no reachability watcher to clear it")
	}
}
