package upgrade

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

func fakeKubelet(t *testing.T, status int, seen *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if r.Header.Get("Authorization") != "Bearer radar-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("kubelet_cgroup_version 2\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func caPEM(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func otherCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func kubeletNode(t *testing.T, srv *httptest.Server) *corev1.Node {
	t.Helper()
	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port)
	node := &corev1.Node{}
	node.Name = "n1"
	node.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: host}}
	node.Status.DaemonEndpoints.KubeletEndpoint.Port = int32(p)
	return node
}

func failureOf(err error) upgradereadiness.NodeRuntimeFailure {
	var kerr *kubeletError
	if errors.As(err, &kerr) {
		return kerr.failure
	}
	return ""
}

func TestKubeletFetcherReadsAKubeletTheClusterCATrusts(t *testing.T) {
	var seen atomic.Int32
	srv := fakeKubelet(t, http.StatusOK, &seen)
	fetch, err := newKubeletFetcher(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: caPEM(srv)}, BearerToken: "radar-token"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := fetch(t.Context(), kubeletNode(t, srv), "metrics")
	if err != nil || string(raw) != "kubelet_cgroup_version 2\n" {
		t.Fatalf("fetch = %q, %v", raw, err)
	}
}

// The token must never reach a kubelet whose certificate the cluster CA didn't sign.
func TestKubeletFetcherSendsNothingToAnUntrustedKubelet(t *testing.T) {
	var seen atomic.Int32
	srv := fakeKubelet(t, http.StatusOK, &seen)
	fetch, err := newKubeletFetcher(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: otherCAPEM(t)}, BearerToken: "radar-token"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fetch(t.Context(), kubeletNode(t, srv), "configz")
	if failureOf(err) != upgradereadiness.NodeRuntimeKubeletUntrusted || seen.Load() != 0 {
		t.Fatalf("err = %v, requests reaching the kubelet = %d", err, seen.Load())
	}
}

func TestKubeletFetcherReportsARefusal(t *testing.T) {
	var seen atomic.Int32
	srv := fakeKubelet(t, http.StatusForbidden, &seen)
	fetch, err := newKubeletFetcher(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: caPEM(srv)}, BearerToken: "radar-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(t.Context(), kubeletNode(t, srv), "metrics"); failureOf(err) != upgradereadiness.NodeRuntimeKubeletForbidden {
		t.Fatalf("err = %v", err)
	}
}

func TestKubeletFetcherReportsAnUnreachableKubelet(t *testing.T) {
	var seen atomic.Int32
	srv := fakeKubelet(t, http.StatusOK, &seen)
	fetch, err := newKubeletFetcher(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: caPEM(srv)}, BearerToken: "radar-token"})
	if err != nil {
		t.Fatal(err)
	}
	node := kubeletNode(t, srv)
	srv.Close()
	if _, err := fetch(t.Context(), node, "metrics"); failureOf(err) != upgradereadiness.NodeRuntimeKubeletUnreachable {
		t.Fatalf("closed kubelet err = %v", err)
	}
	node.Status.Addresses = nil
	if _, err := fetch(t.Context(), node, "metrics"); failureOf(err) != upgradereadiness.NodeRuntimeKubeletUnreachable {
		t.Fatalf("no address err = %v", err)
	}
}

func TestKubeletFetcherNeedsAClusterCA(t *testing.T) {
	for _, cfg := range []*rest.Config{nil, {BearerToken: "radar-token"}, {TLSClientConfig: rest.TLSClientConfig{Insecure: true, CAData: []byte("x")}}} {
		if _, err := newKubeletFetcher(cfg); !errors.Is(err, errNoClusterCA) {
			t.Fatalf("newKubeletFetcher(%+v) err = %v", cfg, err)
		}
	}
}

func TestDirectCollectionReportsFailures(t *testing.T) {
	var seen atomic.Int32
	srv := fakeKubelet(t, http.StatusForbidden, &seen)
	fetch, err := newKubeletFetcher(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: caPEM(srv)}, BearerToken: "radar-token"})
	if err != nil {
		t.Fatal(err)
	}
	evidence, forbidden, _, failures := collectNodeRuntimeEvidence(t.Context(), []*corev1.Node{kubeletNode(t, srv)}, true, fetch)
	if forbidden || len(evidence) != 1 || evidence[0].MetricsAvailable || len(failures) != 1 || failures[0] != upgradereadiness.NodeRuntimeKubeletForbidden {
		t.Fatalf("evidence = %+v, forbidden = %v, failures = %v", evidence, forbidden, failures)
	}
}
