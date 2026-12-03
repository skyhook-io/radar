package upgrade

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

// kubeletError is a direct kubelet read that failed for a reason the scan
// reports.
type kubeletError struct {
	failure upgradereadiness.NodeRuntimeFailure
	err     error
}

func (e *kubeletError) Error() string { return string(e.failure) + ": " + e.err.Error() }
func (e *kubeletError) Unwrap() error { return e.err }

var errNoClusterCA = errors.New("Radar has no cluster CA to verify kubelets against")

// newKubeletFetcher reads a kubelet's /metrics or /configz from the kubelet
// itself, as Radar's own identity. In constrained mode the chart grants that
// identity nodes/metrics and nodes/configz instead of nodes/proxy, which would
// also open exec to every pod on the node. The kubelet must present a
// certificate the cluster CA signed: the bearer token is never sent over a
// connection Radar couldn't verify.
func newKubeletFetcher(base *rest.Config) (func(context.Context, *corev1.Node, string) ([]byte, error), error) {
	if base == nil || base.Insecure || (base.CAFile == "" && len(base.CAData) == 0) {
		return nil, errNoClusterCA
	}
	transport, err := rest.TransportFor(&rest.Config{
		TLSClientConfig: rest.TLSClientConfig{
			CAFile:   base.CAFile,
			CAData:   base.CAData,
			CertFile: base.CertFile,
			CertData: base.CertData,
			KeyFile:  base.KeyFile,
			KeyData:  base.KeyData,
		},
		BearerToken:     base.BearerToken,
		BearerTokenFile: base.BearerTokenFile,
	})
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context, node *corev1.Node, endpoint string) ([]byte, error) {
		host, ok := kubeletHost(node)
		if !ok {
			return nil, &kubeletError{upgradereadiness.NodeRuntimeKubeletUnreachable, errors.New("node reports no InternalIP or kubelet port")}
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/"+endpoint, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, classifyKubeletError(err)
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusUnauthorized, http.StatusForbidden:
			_ = resp.Body.Close()
			return nil, &kubeletError{upgradereadiness.NodeRuntimeKubeletForbidden, fmt.Errorf("kubelet answered %d", resp.StatusCode)}
		default:
			_ = resp.Body.Close()
			return nil, fmt.Errorf("kubelet answered %d", resp.StatusCode)
		}
		return readBoundedUpgradeResponse(resp.Body, upgradeNodeEvidenceResponseLimit)
	}, nil
}

func kubeletHost(node *corev1.Node) (string, bool) {
	port := node.Status.DaemonEndpoints.KubeletEndpoint.Port
	if port <= 0 {
		return "", false
	}
	for _, address := range node.Status.Addresses {
		if address.Type == corev1.NodeInternalIP && address.Address != "" {
			return net.JoinHostPort(address.Address, strconv.Itoa(int(port))), true
		}
	}
	return "", false
}

func classifyKubeletError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return &kubeletError{upgradereadiness.NodeRuntimeKubeletUntrusted, err}
	}
	return &kubeletError{upgradereadiness.NodeRuntimeKubeletUnreachable, err}
}
