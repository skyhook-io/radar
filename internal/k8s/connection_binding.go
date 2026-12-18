package k8s

import (
	"context"
	"errors"
)

// ErrNoServingConnection means no connection can be admitted against right
// now: a switch, rescope or rebuild is between its point of no return and its
// admission, or Radar is shutting down.
var ErrNoServingConnection = errors.New("no cluster connection is serving")

// Admission is a write's admission: the serving connection and the ID it was
// serving under, read together. A build admitted again after a retirement is
// the same connection under a new ID, and a request admitted before is no
// longer "still bound".
type Admission struct {
	conn *Connection
	id   string
	done <-chan struct{}
}

// Connection returns the admitted connection.
func (a Admission) Connection() *Connection { return a.conn }

// ID returns the connection ID the write was admitted under.
func (a Admission) ID() string { return a.id }

func (a Admission) Done() <-chan struct{} { return a.done }

// Bind binds a request to the admission; ClientFromContext, the Helm write
// path and kind lookups then use its connection's clients and discovery, not
// the installed ones.
func (a Admission) Bind(ctx context.Context) context.Context {
	return context.WithValue(ctx, connectionKey{}, a)
}

// CaptureServingConnection returns the serving connection a write is admitted
// against. Refused while a context operation is queued or running so nothing
// is admitted against a connection that is being torn down.
func CaptureServingConnection() (Admission, error) {
	var a Admission
	if !CaptureClusterReads(func() {
		connectionStatusMu.RLock()
		if serving != nil {
			a = Admission{conn: serving, id: serving.id, done: serving.done}
		}
		connectionStatusMu.RUnlock()
	}) || a.conn == nil {
		return Admission{}, ErrNoServingConnection
	}
	return a, nil
}

// ServingAdmission returns the serving connection's admission even while a
// context operation holds the gate, for owners that only watch it retire and
// never write through it. Writes use CaptureServingConnection.
func ServingAdmission() (Admission, bool) {
	connectionStatusMu.RLock()
	defer connectionStatusMu.RUnlock()
	if serving == nil {
		return Admission{}, false
	}
	return Admission{conn: serving, id: serving.id, done: serving.done}, true
}

type connectionKey struct{}

// WithConnection binds a request to c under the ID c holds now, for reads
// that need one connection throughout. Writes bind their Admission instead.
func WithConnection(ctx context.Context, c *Connection) context.Context {
	if c == nil {
		return Admission{}.Bind(ctx)
	}
	connectionStatusMu.RLock()
	defer connectionStatusMu.RUnlock()
	return Admission{conn: c, id: c.id, done: c.done}.Bind(ctx)
}

// CaptureConnection keeps an existing admission or captures the installed connection once for a read.
func CaptureConnection(ctx context.Context) context.Context {
	if _, bound := ctx.Value(connectionKey{}).(Admission); bound {
		return ctx
	}
	return WithConnection(ctx, Current())
}

// AdmissionFrom returns the admission bound to ctx, if any.
func AdmissionFrom(ctx context.Context) (Admission, bool) {
	if ctx == nil {
		return Admission{}, false
	}
	a, ok := ctx.Value(connectionKey{}).(Admission)
	return a, ok && a.conn != nil
}

// BoundServingAdmission returns the Admission already bound to ctx (or captures
// the current connection once if ctx is unbound) and checks inside
// CaptureClusterReads that it is still the serving connection. Unlike
// CaptureServingConnection, it never replaces an existing binding with a newer
// serving connection.
func BoundServingAdmission(ctx context.Context) (Admission, context.Context, error) {
	boundCtx := CaptureConnection(ctx)
	a, ok := AdmissionFrom(boundCtx)
	if !ok || a.conn == nil {
		return Admission{}, boundCtx, ErrNoServingConnection
	}
	stillServing := false
	if !CaptureClusterReads(func() {
		connectionStatusMu.RLock()
		stillServing = a.conn == serving && a.id == servingIDLocked()
		connectionStatusMu.RUnlock()
	}) || !stillServing {
		return Admission{}, boundCtx, ErrNoServingConnection
	}
	return a, boundCtx, nil
}

// ConnectionFrom returns the connection a request was bound to, or nil.
func ConnectionFrom(ctx context.Context) *Connection {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(connectionKey{}).(Admission)
	return b.conn
}

// StillBound reports whether a request's connection is still serving (true for
// an unbound request). Composite services that also read state not yet on the
// Connection (the caches) check it inside their CaptureClusterReads callback.
func StillBound(ctx context.Context) bool {
	b, ok := ctx.Value(connectionKey{}).(Admission)
	connectionStatusMu.RLock()
	defer connectionStatusMu.RUnlock()
	return !ok || b.conn == nil || (b.conn == serving && b.id == servingIDLocked())
}
