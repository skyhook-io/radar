package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

// Velero signs a download link for the address it uses itself, often a Service
// name that resolves only inside the cluster. A private local Radar fetches
// such a link through a port-forward that lives as long as the download. Only
// the dial changes: the signature covers the link's host, and TLS checks it.

type veleroDial func(ctx context.Context, network, address string) (net.Conn, error)

// Tests replace these. A nil resolver is the system's. It gives a dead name
// server 5 seconds before it asks the next one.
var (
	veleroStoreResolver *net.Resolver
	veleroLookupTimeout = 8 * time.Second
)

// veleroPolicyDial dials the link's own address. Control receives the resolved
// address, so DNS changes cannot bypass the destination check.
func veleroPolicyDial(allowed func(net.IP) bool) veleroDial {
	return (&net.Dialer{Timeout: 30 * time.Second, Resolver: veleroStoreResolver, Control: func(network, address string, _ syscall.RawConn) error {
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
	name := strings.ReplaceAll(strings.TrimSuffix(host, "."), "_", "-")
	valid := net.ParseIP(host) != nil || len(validation.IsDNS1123Subdomain(name)) == 0
	return host, int(parsed), err == nil && parsed > 0 && valid
}

type veleroStoreService struct {
	namespace, name string
	port            int
	// serviceOnly is a host that can be nothing but a Service name. A one- or
	// two-label host may also be a machine or a public name, such as minio.dev.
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

// veleroForwardBlocked is why a port-forward could not carry a download, in
// words that follow "Radar could not reach it directly, and".
type veleroForwardBlocked struct {
	reason string
	step   string
	// ownAddress marks a cause that a different address for Radar gets around.
	ownAddress bool
	direct     error
}

func (e *veleroForwardBlocked) Error() string {
	return e.direct.Error() + "; port-forward: " + e.reason
}
func (e *veleroForwardBlocked) Unwrap() error { return e.direct }

// forwardToVeleroStore opens a port-forward to the Service a link's host
// names. Both results are nil when Radar would not forward to that host, or
// when ctx was cancelled. With authentication on, Radar's identity, which
// opens the tunnel, is not the caller's.
func (s *Server) forwardToVeleroStore(ctx context.Context, conn *k8s.Connection, veleroNamespace, rawURL string) (*portforward.Handle, *veleroForwardBlocked) {
	if !s.veleroPrivateListener() || s.authConfig.Enabled() {
		return nil, nil
	}
	link, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil
	}
	target, ok := veleroStoreServiceFor(link, veleroNamespace)
	if !ok {
		return nil, nil
	}
	if !target.serviceOnly && (portforward.AutoDisabled() || !veleroHostUnknown(ctx, link.Hostname())) {
		return nil, nil
	}
	if portforward.AutoDisabled() {
		return nil, &veleroForwardBlocked{reason: portforward.ErrAutoDisabled.Error(), step: "Restart Radar without --disable-auto-port-forward (disableAutoPortForward in its config file)", ownAddress: true}
	}

	ctx, cancel := context.WithTimeout(ctx, portforward.EstablishTimeout)
	defer cancel()
	failed := func(err error) *veleroForwardBlocked {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		if grant := portforward.DeniedGrant(err); grant != "" {
			return &veleroForwardBlocked{
				reason:     fmt.Sprintf("your cluster access does not allow %s in namespace %s", grant, target.namespace),
				step:       "A port-forward needs get services, list pods and create pods/portforward there. Ask for that access",
				ownAddress: true,
			}
		}
		log.Printf("[velero] Port-forward to %s/%s failed: %s", target.namespace, target.name, sanitizeForLog(err.Error()))
		reason := "a port-forward to it failed (the reason is in Radar's log)"
		if ctx.Err() != nil {
			reason = fmt.Sprintf("a port-forward to it did not open within %d seconds", int(portforward.EstablishTimeout.Seconds()))
		}
		return &veleroForwardBlocked{reason: reason, step: "Try again", ownAddress: true}
	}

	client := conn.ClientInterface()
	svc, err := client.CoreV1().Services(target.namespace).Get(ctx, target.name, metav1.GetOptions{})
	if err != nil && !target.serviceOnly {
		if apierrors.IsForbidden(err) {
			return nil, &veleroForwardBlocked{
				reason:     "it could not check for a Service of that name: your cluster access does not allow get services in namespace " + target.namespace,
				step:       "If it is a Service in this cluster, ask for that access; otherwise make the object store reachable from where Radar runs",
				ownAddress: true,
			}
		}
		if !apierrors.IsNotFound(err) && !errors.Is(ctx.Err(), context.Canceled) {
			log.Printf("[velero] Could not check whether %s/%s is a Service: %s", target.namespace, target.name, sanitizeForLog(err.Error()))
		}
		return nil, nil
	}
	if apierrors.IsNotFound(err) {
		return nil, &veleroForwardBlocked{reason: fmt.Sprintf("the cluster has no Service %s in namespace %s", target.name, target.namespace), step: veleroCorrectAddress}
	}
	if err != nil {
		return nil, failed(err)
	}
	// Kubernetes ignores an ExternalName Service's selector, so the Pods it
	// matches are not what the name leads to.
	if svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 {
		return nil, &veleroForwardBlocked{reason: fmt.Sprintf("Service %s has no Pods of its own to forward to", target.name), step: veleroMakeReachable, ownAddress: true}
	}
	svc.Spec.Ports = slices.DeleteFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool {
		return int(p.Port) != target.port || (p.Protocol != "" && p.Protocol != corev1.ProtocolTCP)
	})
	// A headless name leads straight to the Pods, whatever ports it declares.
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		svc.Spec.Ports = []corev1.ServicePort{{Port: int32(target.port)}}
	}
	if len(svc.Spec.Ports) == 0 {
		return nil, &veleroForwardBlocked{reason: fmt.Sprintf("Service %s has no port %d", target.name, target.port), step: veleroCorrectAddress}
	}
	pod, port, _, err := findPodForServicePort(ctx, client, svc, target.port)
	if err != nil {
		// Only a failed read wraps a cause; the rest is about the Pods it found.
		if errors.Unwrap(err) == nil {
			return nil, &veleroForwardBlocked{reason: fmt.Sprintf("Service %s has no running Pod that serves port %d", target.name, target.port), step: "Check that the object store is running"}
		}
		return nil, failed(err)
	}
	forward, err := conn.PortForwards().StartPod(ctx, portforward.OwnerVelero, target.namespace, target.name, pod.Name, port)
	if err != nil {
		return nil, failed(err)
	}
	return forward, nil
}

// veleroHostUnknown reports whether this machine's resolver answers that a host
// does not exist. A timeout or a temporary failure is no such answer.
func veleroHostUnknown(ctx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(ctx, veleroLookupTimeout)
	defer cancel()
	_, err := veleroStoreResolver.LookupNetIP(ctx, "ip", host)
	var failure *net.DNSError
	return errors.As(err, &failure) && failure.IsNotFound
}

// fetchFromVeleroStore downloads and decodes one of Velero's files. A full
// Service name goes through a port-forward first: every cluster shares those
// names, so on a VPN a direct dial can reach another cluster's store, whose
// answer would read as this run's. A shorter name is forwarded only when it
// does not exist on this machine.
func (s *Server) fetchFromVeleroStore(ctx context.Context, veleroNamespace, rawURL string, compressedLimit, decodedLimit int64, decode func(io.Reader) (any, error)) (any, error) {
	conn := k8s.BoundOrCurrent(ctx)
	// One limit for the port-forward and both attempts: the request itself has
	// only a minute.
	ctx, cancel := context.WithTimeout(ctx, veleroFetchTimeout)
	defer cancel()
	forward, blocked := s.forwardToVeleroStore(ctx, conn, veleroNamespace, rawURL)
	if forward != nil {
		defer forward.Stop()
		result, err := fetchVeleroArtifact(ctx, rawURL, veleroForwardDial(forward.Info().LocalPort), compressedLimit, decodedLimit, decode)
		switch {
		case ctx.Err() != nil:
			return result, err
		case errors.Is(err, errStorageUnreachable):
			// A tunnel opens before its Pod is contacted, so a store that listens
			// only on its Pod's address shows up here, and a direct dial may still
			// reach it.
			blocked = &veleroForwardBlocked{reason: "a port-forward to it opened but got no usable answer", step: "Check that the object store is running and that the address has the right port and scheme", ownAddress: true}
		case errors.Is(err, errStoragePlainHTTP):
			// Something in front of the Pod may add the TLS the link asks for.
			blocked = &veleroForwardBlocked{reason: "the port a port-forward reaches does not use TLS, while the link uses https", step: "If the object store has no TLS, change the address to http in the storage location's config", ownAddress: true}
		default:
			return result, err
		}
		forward.Stop()
		log.Printf("[velero] No usable answer from the object store through a port-forward: %s", sanitizeForLog(err.Error()))
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}
	if blocked != nil && conn.PortForwards().Closed() {
		return nil, errVeleroConnectionChanged
	}
	result, err := fetchVeleroArtifact(ctx, rawURL, veleroPolicyDial(s.veleroDownloadPolicy()), compressedLimit, decodedLimit, decode)
	if blocked != nil && errors.Is(err, errStorageUnreachable) {
		blocked.direct = err
		return result, blocked
	}
	if blocked != nil && err != nil {
		log.Printf("[velero] The object store was dialed directly because %s", blocked.reason)
	}
	return result, err
}

func veleroTimedOut(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

const (
	veleroCorrectAddress = "Correct the address in the storage location's config"
	veleroMakeReachable  = "Make the object store reachable from where Radar runs"
)

// veleroLinkWording is what a failure may say about the link: where it points,
// never its path or query, and the setting that gives Radar an address of its
// own, to append to a step.
func veleroLinkWording(rawURL string) (address, orOwnAddress string) {
	address = "an address that is not a valid host name"
	link, err := url.Parse(rawURL)
	if err != nil {
		return address, ""
	}
	if _, _, ok := veleroLinkHost(link); ok {
		address = strings.ToLower(link.Host)
	}
	// publicUrl belongs to Velero's AWS plugin. The Azure and GCP plugins
	// refuse a storage location that has it, which stops its backups.
	if link.Query().Has("X-Amz-Signature") {
		orOwnAddress = ", or set publicUrl in the storage location's config to an address Radar can reach"
	}
	return address, orOwnAddress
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
