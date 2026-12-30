package k8s

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"sync"

	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// Handlers flatten Kubernetes errors into their own messages, which loses the
// Status reason RadarRefusal reads. So the constrained transport also records
// each refusal it makes in a per-request recorder, and the error writers (REST,
// YAML apply, Helm, MCP) name a refusal only when the message they write
// carries one Radar recorded for that same request. Text the API server echoes
// back is never recorded, so it is never mistaken for a refusal.

// A refusalRecord with no code is the user's own denial, which the transport
// answers with when the ceiling refuses too.
type refusalRecord struct {
	code    string
	message string
	need    *CeilingNeed
}

// Refusal is a refusal Radar's constrained impersonation made: its error
// code, the HTTP status to answer with, and for the ceiling what the operator
// would grant to allow it, when Radar could name it. Code is empty for the
// user's own denial: it keeps its 403 and carries no Radar code.
type Refusal struct {
	// Message is Radar’s recorded text for a coded refusal, never the surrounding error.
	Message string `json:"-"`
	Code    string
	Status  int
	Need    *CeilingNeed
}

type refusalRecorder struct {
	mu      sync.Mutex
	records []refusalRecord
}

type refusalRecorderKey struct{}

const maxRecordedRefusals = 16

func refusalRecorderFrom(ctx context.Context) *refusalRecorder {
	rec, _ := ctx.Value(refusalRecorderKey{}).(*refusalRecorder)
	return rec
}

// WithImpersonationRefusals returns ctx with a recorder for the refusals
// Radar's constrained transport makes for requests sent with it. Outside
// constrained mode it returns ctx unchanged.
func WithImpersonationRefusals(ctx context.Context) context.Context {
	if !pkgauth.ConstrainedImpersonation() || refusalRecorderFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, refusalRecorderKey{}, &refusalRecorder{})
}

func recordRefusal(ctx context.Context, record refusalRecord) {
	rec := refusalRecorderFrom(ctx)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.records) < maxRecordedRefusals {
		rec.records = append(rec.records, record)
	}
}

func (r *refusalRecorder) find(message string) (Refusal, bool) {
	if r == nil {
		return Refusal{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if strings.Contains(message, rec.message) {
			if rec.code == "" {
				return Refusal{Status: http.StatusForbidden}, true
			}
			code, status, ok := refusalCode(rec.code)
			return Refusal{Code: code, Status: status, Need: rec.need, Message: rec.message}, ok
		}
	}
	return Refusal{}, false
}

// ImpersonationRefusalInContext reports the refusal message carries, when
// Radar's transport made it for a request sent with ctx.
func ImpersonationRefusalInContext(ctx context.Context, message string) (Refusal, bool) {
	return refusalRecorderFrom(ctx).find(message)
}

// BindImpersonationRefusals makes cfg's requests record their refusals in
// ctx's recorder even when the caller sends them with another context, as
// Helm does.
func BindImpersonationRefusals(ctx context.Context, cfg *rest.Config) *rest.Config {
	rec := refusalRecorderFrom(ctx)
	if rec == nil || cfg == nil {
		return cfg
	}
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper { return refusalBinding{next: next, rec: rec} })
	return cfg
}

type refusalBinding struct {
	next http.RoundTripper
	rec  *refusalRecorder
}

func (b refusalBinding) RoundTrip(req *http.Request) (*http.Response, error) {
	if refusalRecorderFrom(req.Context()) == nil {
		req = req.WithContext(context.WithValue(req.Context(), refusalRecorderKey{}, b.rec))
	}
	return b.next.RoundTrip(req)
}

// RecordImpersonationRefusals gives each request a refusal recorder, reachable
// from its context and from its ResponseWriter, so ImpersonationRefusal can
// answer for the error a handler writes. Outside constrained mode it adds
// nothing.
func RecordImpersonationRefusals(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !pkgauth.ConstrainedImpersonation() {
			next.ServeHTTP(w, r)
			return
		}
		ctx := WithImpersonationRefusals(r.Context())
		next.ServeHTTP(&refusalResponseWriter{ResponseWriter: w, rec: refusalRecorderFrom(ctx)}, r.WithContext(ctx))
	})
}

// ImpersonationRefusal reports the refusal message carries, when Radar's
// transport made it while serving the request w answers.
func ImpersonationRefusal(w http.ResponseWriter, message string) (Refusal, bool) {
	for w != nil {
		if rw, isRecorder := w.(*refusalResponseWriter); isRecorder {
			return rw.rec.find(message)
		}
		u, canUnwrap := w.(interface{ Unwrap() http.ResponseWriter })
		if !canUnwrap {
			break
		}
		w = u.Unwrap()
	}
	return Refusal{}, false
}

type refusalResponseWriter struct {
	http.ResponseWriter
	rec *refusalRecorder
}

func (w *refusalResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *refusalResponseWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *refusalResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// CapabilityRefusal is a refusal a capability check found before Radar sent
// anything: the error code, HTTP status and message an error body carries,
// and for the ceiling what the operator would grant.
type CapabilityRefusal struct {
	Code    string
	Status  int
	Message string
	Need    *CeilingNeed
}

func (r *CapabilityRefusal) Error() string { return r.Message }

// RefusalForReason turns a capability check's reason into the refusal to
// report: nil for reasons that aren't Radar's (the user's own permissions, a
// failed check). need is the capability check's CeilingNeed, when it has one.
func RefusalForReason(reason AccessReason, need *CeilingNeed, user *pkgauth.User) *CapabilityRefusal {
	switch reason {
	case ReasonRadarCeiling:
		message := RadarCeilingMessage + "."
		if need != nil {
			message = RadarCeilingMessage + ": needs " + need.String() + "."
		}
		return &CapabilityRefusal{Code: ErrorCodeRadarCeiling, Status: http.StatusForbidden, Message: message, Need: need}
	case ReasonIdentityUnsupported:
		return &CapabilityRefusal{Code: ErrorCodeIdentityUnsupported, Status: http.StatusForbidden, Message: IdentityRefusal(user)}
	case ReasonImpersonationUnavailable:
		return &CapabilityRefusal{Code: ErrorCodeImpersonationUnavailable, Status: http.StatusServiceUnavailable, Message: ImpersonationUnavailableMessage}
	}
	return nil
}
