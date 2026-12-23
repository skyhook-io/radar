// Package forwardtest serves a single Service and Pod for port-forward lifecycle tests.
package forwardtest

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/rest"
)

func Server(t *testing.T, upgrade http.HandlerFunc) *rest.Config {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/ns/services/svc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"kind":"Service","apiVersion":"v1","spec":{"selector":{"app":"svc"}}}`))
	})
	mux.HandleFunc("GET /api/v1/namespaces/ns/pods", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod"},"status":{"phase":"Running"}}]}`))
	})
	mux.HandleFunc("/api/v1/namespaces/ns/pods/pod/portforward", upgrade)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &rest.Config{Host: server.URL}
}

// ServeTunnel accepts the tunnel and drops whatever is sent through it.
func ServeTunnel(w http.ResponseWriter, r *http.Request) {
	serve(w, r, func(httpstream.Stream) {})
}

// ServeTunnelTo carries the tunnel's connections to a TCP address, and reports
// a refused one on the error stream as the kubelet does.
func ServeTunnelTo(address string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var mu sync.Mutex
		errorStreams := map[string]httpstream.Stream{}
		serve(w, r, func(stream httpstream.Stream) {
			id := stream.Headers().Get(corev1.PortForwardRequestIDHeader)
			if stream.Headers().Get(corev1.StreamType) == corev1.StreamTypeError {
				mu.Lock()
				errorStreams[id] = stream
				mu.Unlock()
				return
			}
			// The client opens a connection's error stream before its data stream.
			mu.Lock()
			errorStream := errorStreams[id]
			mu.Unlock()
			go func() {
				defer errorStream.Close()
				defer stream.Close()
				target, err := net.Dial("tcp", address)
				if err != nil {
					_, _ = errorStream.Write([]byte(err.Error()))
					return
				}
				go func() {
					defer target.Close()
					_, _ = io.Copy(target, stream)
				}()
				_, _ = io.Copy(stream, target)
			}()
		})
	}
}

func serve(w http.ResponseWriter, r *http.Request, accept func(httpstream.Stream)) {
	if r.Method != http.MethodPost {
		http.Error(w, "use SPDY", http.StatusBadRequest)
		return
	}
	if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
		return
	}
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, _ <-chan struct{}) error {
		accept(stream)
		return nil
	})
	if conn != nil {
		<-conn.CloseChan()
	}
}
