package k8score

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"k8s.io/client-go/rest"
)

type singleAttemptWriteContextKey struct{}

// ErrSingleAttemptWriteRedirect is returned when a marked single-attempt
// Kubernetes write receives an HTTP redirect response.
var ErrSingleAttemptWriteRedirect = errors.New("redirects are disabled for single-attempt Kubernetes writes")

// WithSingleAttemptWrite marks ctx so Kubernetes HTTP clients wrapped by
// WrapSingleAttemptWriteHTTPClient or SingleAttemptWriteHTTPClientFor send at
// most one HTTP write attempt (suppressing client-go Retry-After retries and
// refusing net/http redirects) while leaving reads and unmarked callers
// unchanged.
func WithSingleAttemptWrite(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, singleAttemptWriteContextKey{}, struct{}{})
}

// HasSingleAttemptWrite reports whether ctx carries the single-attempt write
// marker.
func HasSingleAttemptWrite(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	_, ok := ctx.Value(singleAttemptWriteContextKey{}).(struct{})
	return ok
}

// SingleAttemptWriteHTTPClientFor builds a Kubernetes HTTP client from cfg and
// wraps it to enforce single-attempt writes when the request context carries
// WithSingleAttemptWrite. It fails closed on nil or invalid configs rather than
// falling back to an unprotected client.
func SingleAttemptWriteHTTPClientFor(cfg *rest.Config) (*http.Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("k8score: rest config must not be nil")
	}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	return WrapSingleAttemptWriteHTTPClient(hc), nil
}

// WrapSingleAttemptWriteHTTPClient returns a shallow copy of client whose
// Transport suppresses client-go Retry-After response retries and whose
// CheckRedirect refuses HTTP redirects for write requests whose context carries
// WithSingleAttemptWrite. Unmarked requests and GET/HEAD requests behave
// identically to client.
func WrapSingleAttemptWriteHTTPClient(client *http.Client) *http.Client {
	var wrapped http.Client
	if client != nil {
		wrapped = *client
	} else {
		wrapped = *http.DefaultClient
	}

	transport := wrapped.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if _, already := transport.(*singleAttemptWriteRoundTripper); !already {
		wrapped.Transport = &singleAttemptWriteRoundTripper{next: transport}
	}

	prevCheckRedirect := wrapped.CheckRedirect
	wrapped.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if isSingleAttemptWriteRedirect(req, via) {
			return ErrSingleAttemptWriteRedirect
		}
		if prevCheckRedirect != nil {
			return prevCheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}

	return &wrapped
}

type singleAttemptWriteRoundTripper struct {
	next http.RoundTripper
}

func (rt *singleAttemptWriteRoundTripper) WrappedRoundTripper() http.RoundTripper {
	return rt.next
}

func (rt *singleAttemptWriteRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.next.RoundTrip(req)
	if err != nil || resp == nil || resp.Header == nil {
		return resp, err
	}
	if HasSingleAttemptWrite(req.Context()) && isSingleAttemptWriteMethod(req.Method) {
		if len(resp.Header.Values("Retry-After")) > 0 {
			resp.Header = resp.Header.Clone()
			resp.Header.Del("Retry-After")
		}
	}
	return resp, err
}

func isSingleAttemptWriteMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "", http.MethodGet, http.MethodHead:
		return false
	default:
		return true
	}
}

func isSingleAttemptWriteRedirect(req *http.Request, via []*http.Request) bool {
	if req != nil && HasSingleAttemptWrite(req.Context()) && isSingleAttemptWriteMethod(req.Method) {
		return true
	}
	for _, prev := range via {
		if prev != nil && HasSingleAttemptWrite(prev.Context()) && isSingleAttemptWriteMethod(prev.Method) {
			return true
		}
	}
	return false
}
