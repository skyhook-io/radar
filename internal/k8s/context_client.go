package k8s

import (
	"context"
	"log"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func newUserTypedClient(cfg *rest.Config) (kubernetes.Interface, error) {
	hc, err := k8score.SingleAttemptWriteHTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfigAndClient(cfg, hc)
}

func newUserDynamicClient(cfg *rest.Config) (dynamic.Interface, error) {
	hc, err := k8score.SingleAttemptWriteHTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	return dynamic.NewForConfigAndClient(cfg, hc)
}

// ClientFromContext returns a typed client scoped to the user on the context.
// When a user is attached (auth enabled), returns an impersonated client so
// K8s RBAC applies to the caller. When no user is attached (auth disabled
// or local-binary path), returns the shared ServiceAccount client.
//
// Returns nil if impersonation is required but fails — callers must handle
// nil rather than falling back to the SA client, which would silently
// escalate the user's privileges.
//
// Used by code paths that don't have access to *http.Request (e.g. MCP
// tools, which only receive ctx). REST handlers should prefer
// Server.getClientForRequest for consistency.
//
// A request admitted against a connection (WithConnection) gets that
// connection's client, never a newer connection's.
func ClientFromContext(ctx context.Context) kubernetes.Interface {
	conn := BoundOrCurrent(ctx)
	if user := pkgauth.UserFromContext(ctx); user != nil {
		if conn.Config() == nil {
			log.Printf("[auth] Impersonation failed for %s: K8s config not initialized", SanitizeForLog(user.Username))
			return nil
		}
		client, err := newUserTypedClient(UserRESTConfig(conn.Config(), user))
		if err != nil {
			log.Printf("[auth] Impersonation failed for %s: %v", SanitizeForLog(user.Username), err)
			return nil
		}
		return client
	}
	return conn.ClientInterface()
}

// DynamicClientFromContext is the dynamic-client analog of ClientFromContext.
// Same nil-on-impersonation-failure contract.
func DynamicClientFromContext(ctx context.Context) dynamic.Interface {
	conn := BoundOrCurrent(ctx)
	if user := pkgauth.UserFromContext(ctx); user != nil {
		if conn.Config() == nil {
			log.Printf("[auth] Impersonation failed for %s: K8s config not initialized", SanitizeForLog(user.Username))
			return nil
		}
		client, err := newUserDynamicClient(UserRESTConfig(conn.Config(), user))
		if err != nil {
			log.Printf("[auth] Impersonation failed for %s: %v", SanitizeForLog(user.Username), err)
			return nil
		}
		return client
	}
	return conn.Dynamic()
}

// ConfigFromContext is the REST-config analog of ClientFromContext.
// Returns nil on impersonation failure (same fail-closed contract).
func ConfigFromContext(ctx context.Context) *rest.Config {
	conn := BoundOrCurrent(ctx)
	if user := pkgauth.UserFromContext(ctx); user != nil {
		if conn.Config() == nil {
			log.Printf("[auth] Impersonation failed for %s: K8s config not initialized", SanitizeForLog(user.Username))
			return nil
		}
		return UserRESTConfig(conn.Config(), user)
	}
	return conn.ConfigCopy()
}
