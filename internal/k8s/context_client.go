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

func userWriteGuardedRESTConfig(base *rest.Config, user *pkgauth.User) *rest.Config {
	cfg := UserRESTConfig(base, user)
	cfg.Wrap(k8score.WrapSingleAttemptWrite)
	return cfg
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
		client, err := kubernetes.NewForConfig(BindImpersonationRefusals(ctx, userWriteGuardedRESTConfig(conn.Config(), user)))
		if err != nil {
			log.Printf("[auth] Impersonation failed for %s: %v", SanitizeForLog(user.Username), err)
			return nil
		}
		return client
	}
	return conn.ClientInterface()
}

// WithSecretWrite marks a Secret mutation and its verification reads. Admission
// warnings can echo the object. Keep them out of client-go's default log.
func WithSecretWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, secretWriteContextKey{}, true)
}

type secretWriteContextKey struct{}

type dynamicWarnings struct {
	next   rest.WarningHandlerWithContext
	legacy rest.WarningHandler
}

func (w dynamicWarnings) HandleWarningHeaderWithContext(ctx context.Context, code int, agent, text string) {
	if ctx.Value(secretWriteContextKey{}) == true {
		text = "Secret write warning omitted"
		agent = ""
	}
	switch {
	case w.next != nil:
		w.next.HandleWarningHeaderWithContext(ctx, code, agent, text)
	case w.legacy != nil:
		w.legacy.HandleWarningHeader(code, agent, text)
	default:
		rest.WarningLogger{}.HandleWarningHeaderWithContext(ctx, code, agent, text)
	}
}

func dynamicWriteConfig(base *rest.Config) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.WarningHandlerWithContext = dynamicWarnings{cfg.WarningHandlerWithContext, cfg.WarningHandler}
	return cfg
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
		client, err := dynamic.NewForConfig(dynamicWriteConfig(BindImpersonationRefusals(ctx, userWriteGuardedRESTConfig(conn.Config(), user))))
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
		return BindImpersonationRefusals(ctx, UserRESTConfig(conn.Config(), user))
	}
	return conn.ConfigCopy()
}
