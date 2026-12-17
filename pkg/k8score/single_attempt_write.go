package k8score

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

type singleAttemptWriteContextKey struct{}

var errSingleAttemptWriteRedirect = errors.New("redirects are disabled for single-attempt Kubernetes writes")

// WithSingleAttemptWrite marks ctx so Kubernetes transports wrapped with
// WrapSingleAttemptWrite send at most one HTTP write attempt: any 3xx redirect
// response is rejected before net/http can follow it, and Retry-After headers
// are stripped so client-go does not resend on 429/5xx. Reads (GET/HEAD) and
// unmarked callers pass through unchanged.
func WithSingleAttemptWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, singleAttemptWriteContextKey{}, struct{}{})
}

// WrapSingleAttemptWrite wraps next so write requests whose context carries
// WithSingleAttemptWrite reject 3xx responses before net/http handles redirects
// and strip Retry-After before client-go evaluates response retries. Unmarked
// traffic and GET/HEAD reads pass through untouched, preserving each caller's
// original CheckRedirect policy.
func WrapSingleAttemptWrite(next http.RoundTripper) http.RoundTripper {
	if _, already := next.(*singleAttemptWriteRoundTripper); already {
		return next
	}
	return &singleAttemptWriteRoundTripper{next: next}
}

type singleAttemptWriteRoundTripper struct {
	next http.RoundTripper
}

func (rt *singleAttemptWriteRoundTripper) WrappedRoundTripper() http.RoundTripper {
	return rt.next
}

func (rt *singleAttemptWriteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if !isMarkedSingleAttemptWrite(req) {
		return rt.next.RoundTrip(req)
	}
	resp, err := rt.next.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("%w (HTTP %d)", errSingleAttemptWriteRedirect, resp.StatusCode)
	}
	if len(resp.Header.Values("Retry-After")) > 0 {
		resp.Header = resp.Header.Clone()
		resp.Header.Del("Retry-After")
	}
	return resp, nil
}

func isSingleAttemptWriteContext(ctx context.Context) bool {
	_, ok := ctx.Value(singleAttemptWriteContextKey{}).(struct{})
	return ok
}

func isMarkedSingleAttemptWrite(req *http.Request) bool {
	if !isSingleAttemptWriteContext(req.Context()) {
		return false
	}
	switch req.Method {
	case "", http.MethodGet, http.MethodHead:
		return false
	default:
		return true
	}
}
