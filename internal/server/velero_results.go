package server

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/podlogs"
	velerosvc "github.com/skyhook-io/radar/internal/velero"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	veleropkg "github.com/skyhook-io/radar/pkg/velero"
)

// A Backup's status carries how many errors and warnings a run produced, and
// nothing else about them. The messages are written to a results file in object
// storage, and the only supported way to read that file is to ask Velero for it:
// create a DownloadRequest, and the controller answers with a pre-signed URL.
//
// A count with no way to reach what it counts is a dead end, so the messages
// have to be reachable from the page. Printing the `velero` command to run
// instead would be a first for this codebase — every CLI string in it is a
// comment, never rendered — whereas fetching on demand from a button is what
// the trace probes, the Argo diff and the Helm views already do.
//
// Two things this cannot do, both reported rather than hidden: it needs Velero's
// controller running (nothing else serves a DownloadRequest), and it needs the
// object storage the URL points at to be reachable from wherever Radar runs,
// directly or through a port-forward (velero_store.go).

var downloadRequestGVR = schema.GroupVersionResource{
	Group: veleroGroup, Version: "v1", Resource: "downloadrequests",
}

// Only Backups and Restores have run artifacts.
var veleroRunKinds = func() map[string]string {
	m := make(map[string]string)
	for _, rk := range velerosvc.RunKinds() {
		m[rk.Resource] = rk.Kind
	}
	return m
}()

// VeleroMessage is one warning or error, with the scope Velero filed it under.
type VeleroMessage struct {
	// Scope is "velero", "cluster", or a namespace name — Velero's own three
	// buckets. Kept rather than flattened: "could not restore X" means something
	// different against a namespace than against the installation.
	Scope   string `json:"scope"`
	Message string `json:"message"`
}

// VeleroRunMessagesResponse is what a run actually reported.
type VeleroRunMessagesResponse struct {
	Warnings []VeleroMessage `json:"warnings"`
	Errors   []VeleroMessage `json:"errors"`
	// Truncated is set when the results file held more messages than are
	// returned. A silently capped list would read as the whole story.
	Truncated bool `json:"truncated,omitempty"`
}

// veleroResults is the on-disk shape Velero writes: two named result sets, each
// bucketed into velero-level, cluster-level and per-namespace messages.
type veleroResults struct {
	Velero     []string            `json:"velero"`
	Cluster    []string            `json:"cluster"`
	Namespaces map[string][]string `json:"namespaces"`
}

// The failure modes of reading the results file, as sentinels rather than
// strings. The reader is sent somewhere different by each one, and the handler
// needs to distinguish them without matching on error text.
var (
	errStorageMissing      = errors.New("the object store has no file for this run")
	errStorageUnreachable  = errors.New("the object store did not answer")
	errStorageRefused      = errors.New("the object store refused the request")
	errStorageRedirected   = errors.New("the object store redirected, which is not followed")
	errNotAResultsFile     = errors.New("what came back is not a Velero results file")
	errDownloadDestination = errors.New("download destination is not allowed")
	errMalformedURL        = errors.New("Velero returned a URL that cannot be parsed")
	errStorageUntrusted    = errors.New("the object store's certificate could not be verified")
	errStoragePlainHTTP    = errors.New("the object store answered an https link without TLS")
	errStorageInterrupted  = errors.New("the download ended before the whole file arrived")
	// The connection the run was read on has closed.
	errVeleroConnectionChanged = errors.New("the cluster connection changed during the download")
)

// urlSafeCause strips the URL out of an HTTP client error.
//
// The URL here is Velero's pre-signed one, and a pre-signed URL IS the
// credential: anything holding it can read the results file until it expires.
// Go wraps transport failures in *url.Error, whose Error() embeds the full URL
// — so returning or logging that error as-is publishes the credential to
// whoever can read a response body or a log line. Only the underlying cause
// travels.
func urlSafeCause(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

const (
	// The controller normally answers in under a second. This bounds the wait
	// for the case that matters — a controller that is not going to answer at
	// all — without giving up on a busy one.
	downloadRequestTimeout = 20 * time.Second
	// Bounds the fetch from object storage. The results file is small; anything
	// approaching this is not a results file.
	maxResultsBytes = 8 << 20
	maxMessages     = 500
	// Covers the whole transfer, body included.
	veleroFetchTimeout = 30 * time.Second
)

// handleVeleroRunMessages returns the warnings and errors behind a run's counts.
//
//	POST /api/velero/{kind}/{namespace}/{name}/messages     kind: backups|restores
//
// POST because it creates a DownloadRequest. Impersonated, so the apiserver
// decides whether this caller may ask — a reader who cannot create
// DownloadRequests gets the apiserver's own answer rather than Radar's guess.
func (s *Server) handleVeleroRunMessages(w http.ResponseWriter, r *http.Request) {
	s.handleVeleroRunArtifact(w, r, "messages", "Results", maxResultsBytes, maxResultsBytes, decodeVeleroMessages)
}

// All run artifacts use the same run-read gate and impersonated DownloadRequest
// lifecycle, including on unauthenticated shared listeners.
func (s *Server) handleVeleroRunArtifact(w http.ResponseWriter, r *http.Request, artifact, suffix string, compressedLimit, decodedLimit int64, decode func(io.Reader) (any, error)) {
	run, ok := s.openVeleroRun(w, r, artifact)
	if !ok {
		return
	}
	result, failure := s.downloadVeleroRunArtifact(r.Context(), run, artifact, suffix, compressedLimit, decodedLimit, decode)
	if failure != nil {
		s.writeError(w, failure.status, failure.message)
		return
	}
	s.writeJSON(w, result)
}

// veleroRun is a Backup or Restore the caller may read, with the caller's
// client for the DownloadRequests that fetch its files.
type veleroRun struct {
	client    dynamic.Interface
	kind      string
	namespace string
	name      string
	object    *unstructured.Unstructured
}

type veleroArtifactFailure struct {
	status  int
	message string
}

// openVeleroRun applies the gates every run artifact shares, writing the
// refusal itself when it refuses.
func (s *Server) openVeleroRun(w http.ResponseWriter, r *http.Request, artifact string) (veleroRun, bool) {
	if !s.requireConnected(w) {
		return veleroRun{}, false
	}
	kindParam := strings.ToLower(chi.URLParam(r, "kind"))
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	targetKind, ok := veleroRunKinds[kindParam]
	if !ok {
		s.writeError(w, http.StatusBadRequest, "only backups and restores have run "+artifact)
		return veleroRun{}, false
	}
	if namespace == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "namespace and name are required")
		return veleroRun{}, false
	}
	if s.refuseOutsideVeleroPin(w, r, namespace) {
		return veleroRun{}, false
	}

	// Creating a DownloadRequest is the mechanism, not the permission being
	// asked about. The apiserver will enforce `create downloadrequests` below,
	// but that is a grant Velero's own CLI needs and is often held broadly —
	// on its own it would let someone read the errors of a Backup they cannot
	// open. Gate on the run itself, the way the sibling lookup gates on
	// listing Backups.
	if !s.canRead(r, veleroGroup, kindParam, namespace, "get") {
		s.writeError(w, http.StatusForbidden, "no access to this Velero "+targetKind)
		return veleroRun{}, false
	}

	auth.AuditLog(r, namespace, name)
	client := s.getDynamicClientForRequest(r)
	if client == nil {
		log.Printf("[velero] Dynamic client unavailable for %s %s %s/%s",
			targetKind, artifact, sanitizeForLog(namespace), sanitizeForLog(name))
		s.writeError(w, http.StatusServiceUnavailable, "dynamic client not available")
		return veleroRun{}, false
	}
	// Read the run itself as the caller. Velero issues no download link for a
	// run that is gone or that it has not started, so either would otherwise
	// wait out the full timeout and read as a silent controller.
	object, err := client.Resource(schema.GroupVersionResource{Group: veleroGroup, Version: "v1", Resource: kindParam}).
		Namespace(namespace).Get(r.Context(), name, metav1.GetOptions{})
	switch {
	case err == nil:
	case apierrors.IsNotFound(err):
		s.writeError(w, http.StatusNotFound, "Velero "+targetKind+" not found")
		return veleroRun{}, false
	case apierrors.IsForbidden(err):
		s.writeError(w, http.StatusForbidden, "no access to this Velero "+targetKind)
		return veleroRun{}, false
	default:
		log.Printf("[velero] Failed to read %s %s/%s: %v", targetKind, sanitizeForLog(namespace), sanitizeForLog(name), err)
		s.writeError(w, http.StatusServiceUnavailable, "could not read this Velero "+targetKind)
		return veleroRun{}, false
	}
	// A run not yet started may not have its storage location resolved, and
	// Velero writes no files for it before it starts.
	switch phase, _, _ := unstructured.NestedString(object.Object, "status", "phase"); phase {
	case "", "New", "Queued", "ReadyToStart":
		s.writeError(w, http.StatusNotFound, "Velero has not started this "+strings.ToLower(targetKind)+" yet, so it has no "+artifact)
		return veleroRun{}, false
	}
	// Only the Velero server answers a DownloadRequest. When the caller can see
	// that it is not running, say so now rather than after the full wait.
	if deployments, read := s.veleroDeployments(r, k8s.BoundOrCurrent(r.Context()).ResourceCache(), namespace); read {
		if server := veleropkg.ServerConfigFromDeployments(deployments, true); server.Down() {
			s.writeError(w, http.StatusServiceUnavailable,
				fmt.Sprintf("The Velero server (Deployment %s in namespace %s) has no pods, and only it can serve the run %s. Start it, then try again.",
					server.Deployment, namespace, artifact))
			return veleroRun{}, false
		}
	}

	return veleroRun{client: client, kind: targetKind, namespace: namespace, name: name, object: object}, true
}

// downloadVeleroRunArtifact asks Velero for one of the run's files and decodes it.
func (s *Server) downloadVeleroRunArtifact(ctx context.Context, run veleroRun, artifact, suffix string, compressedLimit, decodedLimit int64, decode func(io.Reader) (any, error)) (any, *veleroArtifactFailure) {
	client, targetKind, namespace, name := run.client, run.kind, run.namespace, run.name
	req := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": veleroGroup + "/v1",
		"kind":       "DownloadRequest",
		"metadata": map[string]interface{}{
			// generateName, not a name built here: two readers opening the same
			// backup at once would otherwise collide on AlreadyExists.
			"generateName": name + "-",
			"namespace":    namespace,
		},
		"spec": map[string]interface{}{
			"target": map[string]interface{}{"kind": targetKind + suffix, "name": name},
		},
	}}

	created, err := client.Resource(downloadRequestGVR).Namespace(namespace).
		Create(ctx, req, metav1.CreateOptions{})
	if _, status, ok := k8s.RadarRefusal(err); ok {
		return nil, &veleroArtifactFailure{status, err.Error()}
	}
	switch {
	case err == nil:
	case apierrors.IsForbidden(err):
		return nil, &veleroArtifactFailure{http.StatusForbidden, "no access to create Velero download requests"}
	case (suffix == "VolumeInfos" || suffix == "VolumeInfo") && invalidDownloadTarget(err):
		return nil, &veleroArtifactFailure{http.StatusUnprocessableEntity, "Velero rejected the volume-information DownloadRequest. Its CRD must support " + targetKind + suffix + " (Backup volumes require Velero 1.13+, Restore volumes require 1.14+)."}
	case apierrors.IsNotFound(err):
		// No DownloadRequest CRD — Velero is not installed, or predates it.
		return nil, &veleroArtifactFailure{http.StatusNotFound, "this cluster has no Velero download requests"}
	default:
		log.Printf("[velero] Failed to create DownloadRequest for %s %s/%s: %v",
			targetKind, sanitizeForLog(namespace), sanitizeForLog(name), err)
		return nil, &veleroArtifactFailure{http.StatusServiceUnavailable, "could not ask Velero for the " + artifact}
	}

	// Best-effort cleanup. Velero garbage-collects processed DownloadRequests on
	// its own TTL, so a leaked one is untidy rather than harmful — but only if
	// the controller is running, which is exactly what is in doubt here.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Resource(downloadRequestGVR).Namespace(namespace).
			Delete(cleanup, created.GetName(), metav1.DeleteOptions{})
	}()

	downloadURL, err := awaitDownloadURL(ctx, client, namespace, created.GetName(), downloadRequestTimeout)
	if err != nil {
		log.Printf("[velero] No download URL for %s %s/%s: %v",
			targetKind, sanitizeForLog(namespace), sanitizeForLog(name), err)
		// A denial is not a silent controller. Reading back the DownloadRequest
		// needs `get downloadrequests`, and a caller who can create but not get
		// them would otherwise be told Velero is down — sending them to look at
		// a controller that is running fine.
		if _, status, ok := k8s.RadarRefusal(err); ok {
			return nil, &veleroArtifactFailure{status, err.Error()}
		}
		if apierrors.IsForbidden(err) {
			return nil, &veleroArtifactFailure{http.StatusForbidden, "no access to read Velero download requests"}
		}
		// 503 rather than 500: nothing is wrong with the request, something in
		// the cluster is not answering, and the message says which.
		// The namespace is worth naming and the workload is not: the run's own
		// namespace is where Velero is installed, but the controller's name
		// varies by distribution (OADP does not call it `velero`), so pointing
		// at one would be a guess dressed as a fact.
		return nil, &veleroArtifactFailure{http.StatusServiceUnavailable,
			fmt.Sprintf("Velero issued no download link within %s. The Velero controller in namespace %s issues it — check that it is running. Velero also issues none when the run's backup or its storage location no longer exists.",
				downloadRequestTimeout, namespace)}
	}

	results, err := s.fetchFromVeleroStore(ctx, namespace, downloadURL, compressedLimit, decodedLimit, decode)
	if err != nil {
		log.Printf("[velero] Failed to fetch %s for %s %s/%s: %s",
			artifact, targetKind, sanitizeForLog(namespace), sanitizeForLog(name), sanitizeForLog(err.Error()))
		// Which failure it was decides where the reader goes, so they are
		// distinguished — but from sentinels, never by pasting the error in.
		// The error can carry Velero's pre-signed URL, which is a credential
		// for the results file, and a response body is not a place to publish
		// one.
		if errors.Is(err, errStorageMissing) {
			return nil, &veleroArtifactFailure{http.StatusNotFound, "Velero has no " + artifact + " for this run"}
		}
		return nil, &veleroArtifactFailure{http.StatusServiceUnavailable, veleroArtifactFetchMessage(err, artifact, downloadURL)}
	}
	return results, nil
}

// veleroFetchMessage turns a results-fetch failure into what the reader should
// do about it. Each branch sends them somewhere different: the object store is
// a different thing to check from the Velero controller, and a store that
// answered with the wrong bytes is different again.
func veleroFetchMessage(err error) string {
	return veleroArtifactFetchMessage(err, "messages", "")
}

func veleroArtifactFetchMessage(err error, artifact, rawURL string) string {
	link := "Velero returned a link to the " + artifact
	address, orOwnAddress := veleroLinkWording(rawURL)
	pointing := "Velero's link to the " + artifact + " points at " + address
	checkStore := "Check that the object store is running and reachable from where Radar runs" + orOwnAddress + "."
	file := "a Velero " + artifact + " file"
	if artifact == "messages" {
		file = "a results file"
	}
	var blocked *veleroForwardBlocked
	var unresolved *net.DNSError
	switch {
	case errors.Is(err, errVeleroConnectionChanged):
		return "Radar's connection to the cluster changed while it was reading the " + artifact + ". Try again."
	case errors.Is(err, errDownloadDestination):
		return "Radar refused the " + artifact + " download destination: link-local, unspecified and multicast addresses are never allowed, and loopback is allowed only on a local private listener."
	case errors.Is(err, errVeleroCompressedLimit), errors.Is(err, errVeleroDecodedLimit):
		return "The Velero file exceeds Radar’s download or decoded size limit; its complete counts could not be read."
	case errors.As(err, &blocked):
		if !blocked.ownAddress {
			orOwnAddress = ""
		}
		return pointing + ". Radar could not reach it directly, and " + blocked.reason + ". " + blocked.step + orOwnAddress + "."
	case errors.Is(err, errStorageUnreachable) && errors.As(err, &unresolved):
		return pointing + ", a name Radar could not resolve. " + veleroMakeReachable + orOwnAddress + "."
	case errors.Is(err, errStorageUnreachable):
		return pointing + ", which did not answer. " + checkStore
	case errors.Is(err, errStorageUntrusted):
		return pointing + ", whose certificate Radar could not verify. It must be current, issued for that name and signed by an authority trusted where Radar runs. Radar does not use the storage location's caCert or insecureSkipTLSVerify."
	case errors.Is(err, errStoragePlainHTTP):
		return "Velero's link to the " + artifact + " uses https, but the object store at " + address + " does not use TLS. Change that address to http in the storage location's config."
	case errors.Is(err, errStorageInterrupted) && veleroTimedOut(err):
		return link + fmt.Sprintf(", but the file did not arrive within Radar's %d-second limit.", int(veleroFetchTimeout.Seconds()))
	case errors.Is(err, errStorageInterrupted):
		return link + ", but the connection to the object store broke before the whole file arrived. Try again."
	case errors.Is(err, errStorageRefused):
		return link + ", but the object store refused it. " +
			"A pre-signed link is only valid for a short window, and the credentials Velero signed it with must still be valid."
	case errors.Is(err, errStorageRedirected):
		return link + ", but the object store redirected it. " +
			"Radar does not follow redirects on a signed link, because that is how a link reaches a host nobody named."
	case errors.Is(err, errNotAResultsFile):
		return link + ", but what came back is not " + file + "."
	case errors.Is(err, errMalformedURL):
		return link + " that Radar could not parse."
	default:
		return link + ", but Radar could not read it. " + checkStore
	}
}

// awaitDownloadURL polls the DownloadRequest until the controller fills in the
// URL. Watch would be tidier; this handler is already bounded and a poll keeps
// the failure mode ("nothing ever answered") trivially readable.
func awaitDownloadURL(ctx context.Context, client dynamic.Interface, namespace, name string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		got, err := client.Resource(downloadRequestGVR).Namespace(namespace).
			Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", err
		}
		if u, _, _ := unstructured.NestedString(got.Object, "status", "downloadURL"); u != "" {
			return u, nil
		}
		if time.Now().After(deadline) {
			phase, _, _ := unstructured.NestedString(got.Object, "status", "phase")
			if phase == "" {
				phase = "no status at all"
			}
			return "", fmt.Errorf("download request still %s after %s", phase, timeout)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func fetchVeleroResults(ctx context.Context, rawURL string, destinationAllowed func(net.IP) bool) (VeleroRunMessagesResponse, error) {
	result, err := fetchVeleroArtifact(ctx, rawURL, veleroPolicyDial(destinationAllowed), maxResultsBytes, maxResultsBytes, decodeVeleroMessages)
	if err != nil {
		return VeleroRunMessagesResponse{}, err
	}
	return result.(VeleroRunMessagesResponse), nil
}

// Signed object-store links must answer directly. Redirects and proxies could
// reach a destination that dial never checked.
func fetchVeleroArtifact(ctx context.Context, rawURL string, dial veleroDial, compressedLimit, decodedLimit int64, decode func(io.Reader) (any, error)) (any, error) {
	var out any

	parsed, err := url.Parse(rawURL)
	if err != nil {
		// Deliberately not wrapping err: url.Parse embeds the URL it failed on.
		return out, errMalformedURL
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return out, fmt.Errorf("refusing to fetch a %q URL", parsed.Scheme)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		// url.Parse above rejects the same inputs, so nothing is known to reach
		// here — but this is the last path in the function that could return an
		// error carrying the URL, and the guarantee is worth more than the one
		// line it costs. NewRequest wraps its parse failure in *url.Error.
		return out, errMalformedURL
	}
	transport := &http.Transport{DialContext: dial, TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   veleroFetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errDownloadDestination) {
			return out, errDownloadDestination
		}
		if errors.Is(err, http.ErrSchemeMismatch) {
			return out, errStoragePlainHTTP
		}
		var untrusted *tls.CertificateVerificationError
		if errors.As(err, &untrusted) {
			return out, fmt.Errorf("%w: %w", errStorageUntrusted, urlSafeCause(err))
		}
		return out, fmt.Errorf("%w: %w", errStorageUnreachable, urlSafeCause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// The Location is not repeated: a redirect target can itself be a signed
		// URL, and it is chosen by whatever answered rather than by us.
		return out, errStorageRedirected
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errStorageMissing
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("%w: %s", errStorageRefused, resp.Status)
	}

	body := &veleroBody{Reader: resp.Body}
	gz, err := gzip.NewReader(&veleroLimitReader{reader: body, remaining: compressedLimit, limitError: errVeleroCompressedLimit})
	if err != nil {
		if errors.Is(err, errVeleroCompressedLimit) {
			return nil, err
		}
		if body.err != nil {
			return nil, fmt.Errorf("%w: %w", errStorageInterrupted, body.err)
		}
		return out, fmt.Errorf("%w: not gzip", errNotAResultsFile)
	}
	defer gz.Close()

	result, err := decode(&veleroLimitReader{reader: gz, remaining: decodedLimit, limitError: errVeleroDecodedLimit})
	if err != nil {
		if errors.Is(err, errVeleroCompressedLimit) || errors.Is(err, errVeleroDecodedLimit) {
			return nil, err
		}
		if body.err != nil {
			return nil, fmt.Errorf("%w: %w", errStorageInterrupted, body.err)
		}
		return nil, fmt.Errorf("%w: unreadable", errNotAResultsFile)
	}
	return result, nil
}

func decodeVeleroMessages(reader io.Reader) (any, error) {
	var out VeleroRunMessagesResponse
	var raw map[string]veleroResults
	if err := json.NewDecoder(reader).Decode(&raw); err != nil {
		return out, fmt.Errorf("%w: unreadable", errNotAResultsFile)
	}

	out.Warnings, out.Truncated = flattenVeleroResult(raw["warnings"])
	errs, truncated := flattenVeleroResult(raw["errors"])
	out.Errors = errs
	out.Truncated = out.Truncated || truncated
	return out, nil
}

// flattenVeleroResult turns Velero's three buckets into one ordered list,
// keeping the bucket as the message's scope.
func flattenVeleroResult(r veleroResults) ([]VeleroMessage, bool) {
	out := make([]VeleroMessage, 0, len(r.Velero)+len(r.Cluster))
	add := func(scope string, msgs []string) {
		for _, m := range msgs {
			out = append(out, VeleroMessage{Scope: scope, Message: m})
		}
	}
	add("velero", r.Velero)
	add("cluster", r.Cluster)

	// Map iteration order is random, and a list that reshuffles on every click
	// reads as changing data.
	namespaces := make([]string, 0, len(r.Namespaces))
	for ns := range r.Namespaces {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	for _, ns := range namespaces {
		add(ns, r.Namespaces[ns])
	}

	truncated := len(out) > maxMessages
	out = out[:min(len(out), maxMessages)]
	for i := range out {
		out[i].Message = podlogs.RedactLog(out[i].Message)
	}
	return out, truncated
}

// veleroDownloadPolicy is the destination check every Velero download dials
// through: loopback only for a local Radar on a private listener.
func (s *Server) veleroDownloadPolicy() func(net.IP) bool {
	allowLoopback := s.veleroPrivateListener()
	return func(ip net.IP) bool { return veleroDownloadAddressAllowed(ip, allowLoopback) }
}

// The transport does not use proxies, which would hide the destination.
func veleroDownloadAddressAllowed(ip net.IP, allowLoopback bool) bool {
	return ip != nil && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast() && (allowLoopback || !ip.IsLoopback())
}

// invalidDownloadTarget reports the apiserver refusing spec.target.kind, which
// an older DownloadRequest CRD's enum does for a target it predates. Any other
// invalid request is not a version question.
func invalidDownloadTarget(err error) bool {
	var status apierrors.APIStatus
	if !apierrors.IsInvalid(err) || !errors.As(err, &status) || status.Status().Details == nil {
		return false
	}
	for _, cause := range status.Status().Details.Causes {
		if cause.Field == "spec.target.kind" && cause.Type == metav1.CauseTypeFieldValueNotSupported {
			return true
		}
	}
	return false
}
