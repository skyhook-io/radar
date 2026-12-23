package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

// Velero signs a download link for the address it uses itself, often a Service
// name that resolves only inside the cluster. A private local Radar fetches
// such a link through a port-forward that lives as long as the download. Only
// the dial changes: the signature covers the link's host, and TLS checks it.

type veleroDial func(ctx context.Context, network, address string) (net.Conn, error)

// veleroPolicyDial dials the link's own address. Control receives the resolved
// address, so DNS changes cannot bypass the destination check.
func veleroPolicyDial(allowed func(net.IP) bool) veleroDial {
	return (&net.Dialer{Timeout: 30 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !allowed(net.ParseIP(host)) {
			return errDownloadDestination
		}
		return nil
	}}).DialContext
}

func veleroForwardDial(localPort int) veleroDial {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	}
}

// veleroLinkHost returns a link's host and port when both are well formed.
// Whoever controls the link chooses that text, and Go accepts almost anything
// percent-encoded there, so a host that fails this is never repeated.
func veleroLinkHost(link *url.URL) (host string, port int, ok bool) {
	host = strings.ToLower(link.Hostname())
	number := link.Port()
	if number == "" {
		number = map[string]string{"http": "80", "https": "443"}[link.Scheme]
	}
	parsed, err := strconv.ParseUint(number, 10, 16)
	valid := net.ParseIP(host) != nil || len(validation.IsDNS1123Subdomain(strings.TrimSuffix(host, "."))) == 0
	return host, int(parsed), err == nil && parsed > 0 && valid
}

type veleroStoreService struct {
	namespace, name string
	port            int
	// serviceOnly is a host that can be nothing but a Service name. A one- or
	// two-label host may also be a machine or a public name.
	serviceOnly bool
}

// veleroStoreServiceFor reads a link's host the way Velero's own Pod resolves
// it: Kubernetes DNS tries a short name as a Service before anything else. A
// trailing dot turns that search off, so only a full name may have one.
func veleroStoreServiceFor(link *url.URL, veleroNamespace string) (veleroStoreService, bool) {
	host, port, ok := veleroLinkHost(link)
	if !ok || net.ParseIP(host) != nil || (link.Scheme != "http" && link.Scheme != "https") {
		return veleroStoreService{}, false
	}
	name, absolute := strings.CutSuffix(host, ".")
	labels := strings.Split(name, ".")
	switch {
	case len(labels) == 5 && strings.HasSuffix(name, ".svc.cluster.local"),
		len(labels) == 3 && labels[2] == "svc" && !absolute:
		return veleroStoreService{labels[1], labels[0], port, true}, true
	case len(labels) == 2 && !absolute:
		return veleroStoreService{labels[1], labels[0], port, false}, true
	case len(labels) == 1 && !absolute && name != "localhost":
		return veleroStoreService{veleroNamespace, labels[0], port, false}, true
	}
	return veleroStoreService{}, false
}

// veleroPrivateListener reports a Radar on one person's machine that only they
// reach.
func (s *Server) veleroPrivateListener() bool {
	return !k8s.RunsAsServer() && !s.sharedListener()
}

// forwardToVeleroStore opens a port-forward to the Service a link's host
// names. Without one, blocked says why; it is empty when the host names no
// Service Radar would forward to. With authentication on, Radar's identity,
// which opens the tunnel, is not the caller's.
func (s *Server) forwardToVeleroStore(ctx context.Context, conn *k8s.Connection, veleroNamespace, rawURL string) (forward *portforward.Handle, blocked string) {
	if !s.veleroPrivateListener() || s.authConfig.Enabled() {
		return nil, ""
	}
	link, err := url.Parse(rawURL)
	if err != nil {
		return nil, ""
	}
	svc, ok := veleroStoreServiceFor(link, veleroNamespace)
	if !ok {
		return nil, ""
	}
	if portforward.AutoDisabled() {
		return nil, portforward.ErrAutoDisabled.Error() + ", see --disable-auto-port-forward"
	}

	ctx, cancel := context.WithTimeout(ctx, portforward.EstablishTimeout)
	defer cancel()
	pod, port, _, err := findPodForService(ctx, conn.ClientInterface(), svc.namespace, svc.name, svc.port)
	if err == nil {
		if forward, err = conn.PortForwards().StartPod(ctx, portforward.OwnerVelero, svc.namespace, svc.name, pod, port); err == nil {
			return forward, ""
		}
	}
	grant := portforward.DeniedGrant(err)
	switch {
	case apierrors.IsNotFound(err) && !svc.serviceOnly:
		return nil, ""
	case apierrors.IsNotFound(err):
		return nil, fmt.Sprintf("the cluster has no Service %s in namespace %s", svc.name, svc.namespace)
	case grant != "":
		return nil, fmt.Sprintf("it needs %s in namespace %s", grant, svc.namespace)
	case ctx.Err() != nil:
		return nil, fmt.Sprintf("it did not open within %d seconds", int(portforward.EstablishTimeout.Seconds()))
	}
	return nil, err.Error()
}

// veleroForwardBlocked is a direct download that got no answer where a
// port-forward could not help either.
type veleroForwardBlocked struct {
	direct error
	reason string
}

func (e *veleroForwardBlocked) Error() string {
	return e.direct.Error() + "; port-forward: " + e.reason
}
func (e *veleroForwardBlocked) Unwrap() error { return e.direct }

// fetchFromVeleroStore downloads and decodes one of Velero's files. A Service
// name goes through a port-forward first: every cluster shares those names, so
// on a VPN a direct dial can reach another cluster's store, whose answer would
// read as this run's.
func (s *Server) fetchFromVeleroStore(ctx context.Context, veleroNamespace, rawURL string, compressedLimit, decodedLimit int64, decode func(io.Reader) (any, error)) (any, error) {
	conn := k8s.BoundOrCurrent(ctx)
	forward, blocked := s.forwardToVeleroStore(ctx, conn, veleroNamespace, rawURL)
	if forward != nil {
		defer forward.Stop()
		result, err := fetchVeleroArtifact(ctx, rawURL, veleroForwardDial(forward.Info().LocalPort), compressedLimit, decodedLimit, decode)
		// A tunnel opens before its Pod is contacted, so a store that listens
		// only on its Pod's address shows up here, and a direct dial may still
		// reach it. After a timeout there is no time left for one.
		if !errors.Is(err, errStorageUnreachable) || veleroTimedOut(err) {
			return result, err
		}
		blocked = "it opened, but nothing answered through it"
		log.Printf("[velero] No answer from the object store through a port-forward: %s", sanitizeForLog(err.Error()))
	}
	if blocked != "" && conn.PortForwards().Closed() {
		return nil, errVeleroConnectionChanged
	}
	result, err := fetchVeleroArtifact(ctx, rawURL, veleroPolicyDial(s.veleroDownloadPolicy()), compressedLimit, decodedLimit, decode)
	if blocked != "" && errors.Is(err, errStorageUnreachable) {
		err = &veleroForwardBlocked{direct: err, reason: blocked}
	}
	return result, err
}

func veleroTimedOut(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// veleroLinkWording is what a failure may say about the link: where it points,
// never its path or query, and what to do when Radar cannot use that address.
func veleroLinkWording(rawURL string) (address, remedy string) {
	address, remedy = "an address that is not a valid host name", "The object store has to be reachable from where Radar runs."
	link, err := url.Parse(rawURL)
	if err != nil {
		return address, remedy
	}
	if _, _, ok := veleroLinkHost(link); ok {
		address = strings.ToLower(link.Host)
	}
	// publicUrl belongs to Velero's AWS plugin. The Azure and GCP plugins
	// refuse a storage location that has it, which stops its backups.
	if link.Query().Has("X-Amz-Signature") {
		remedy = "If Radar cannot use that address from where it runs, set publicUrl in the storage location's config to one it can."
	}
	return address, remedy
}

// veleroBody remembers why the transfer ended early, which the decoders above
// it can only report as a malformed file.
type veleroBody struct {
	io.Reader
	err error
}

func (b *veleroBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}
