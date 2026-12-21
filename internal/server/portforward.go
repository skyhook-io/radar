package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/portforward"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	pfpkg "github.com/skyhook-io/radar/pkg/portforward"
)

// PortForwardSession represents an active port forward
type PortForwardSession struct {
	ID            string    `json:"id"`
	Namespace     string    `json:"namespace"`
	PodName       string    `json:"podName"`
	PodPort       int       `json:"podPort"`
	LocalPort     int       `json:"localPort"`
	ListenAddress string    `json:"listenAddress"`         // "127.0.0.1" or "0.0.0.0"
	ServiceName   string    `json:"serviceName,omitempty"` // If forwarding to a service
	ServicePort   int       `json:"servicePort,omitempty"` // Original service port the user picked, when service-resolved (PodPort holds the resolved container port)
	Scheme        string    `json:"scheme,omitempty"`      // "https", "http", "tcp" (known not HTTP), or "" if unknown
	StartedAt     time.Time `json:"startedAt"`
	Status        string    `json:"status"` // "running", "stopped", "error"
	Error         string    `json:"error,omitempty"`

	admissionID string
	cancel      context.CancelFunc
	stopCh      chan struct{}
	restConfig  *rest.Config         // impersonated or shared config
	k8sClient   kubernetes.Interface // impersonated or shared client
}

// PortForwardManager manages active port forward sessions
type PortForwardManager struct {
	sessions map[string]*PortForwardSession
	mu       sync.RWMutex
	nextID   int
}

func newPortForwardManager() *PortForwardManager {
	return &PortForwardManager{
		sessions: make(map[string]*PortForwardSession),
	}
}

var errPortForwardStoppedWhileStarting = errors.New("port forward stopped while starting")

// countForAdmission counts the admission's live forwards. Ended ones stay
// listed for their error but have nothing left for a switch to stop.
func (m *PortForwardManager) countForAdmission(admissionID string) int {
	if m == nil || admissionID == "" {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	count := 0
	for _, session := range m.sessions {
		if session.admissionID == admissionID && (session.Status == "starting" || session.Status == "running") {
			count++
		}
	}
	return count
}

func (m *PortForwardManager) listForAdmission(admissionID string) []*PortForwardSession {
	if m == nil || admissionID == "" {
		return []*PortForwardSession{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	sessions := make([]*PortForwardSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		if session.admissionID == admissionID {
			cp := *session
			sessions = append(sessions, &cp)
		}
	}
	return sessions
}

// holdsLocalPort reports whether a live forward owns the local port,
// including one still starting that has not bound it yet.
func (m *PortForwardManager) holdsLocalPort(port int) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, session := range m.sessions {
		if session.LocalPort == port && (session.Status == "starting" || session.Status == "running") {
			return true
		}
	}
	return false
}

// autoLocalPort picks the local port for a forward that did not ask for one:
// the remote port when free (see findLocalPort), otherwise an ephemeral one.
// A forward binds only after its Kubernetes connection is set up, so a port
// another forward has chosen can still look free to the probe.
func (m *PortForwardManager) autoLocalPort(remotePort int, listenAddr string) (int, error) {
	if m.holdsLocalPort(remotePort) {
		remotePort = 0
	}
	return findLocalPort(remotePort, listenAddr)
}

func (m *PortForwardManager) stopForAdmission(sessionID, admissionID string) bool {
	if m == nil || admissionID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[sessionID]
	if !ok || session.admissionID != admissionID {
		return false
	}
	stopPortForwardSessionLocked(session)
	delete(m.sessions, sessionID)
	return true
}

func (m *PortForwardManager) register(session *PortForwardSession, admission k8s.Admission) (string, bool) {
	m.mu.Lock()
	if m.sessions == nil {
		m.sessions = make(map[string]*PortForwardSession)
	}
	m.nextID++
	sessionID := fmt.Sprintf("pf-%d", m.nextID)
	session.ID = sessionID
	session.admissionID = admission.ID()
	done := admission.Done()
	if done != nil {
		select {
		case <-done:
			stopPortForwardSessionLocked(session)
			m.mu.Unlock()
			return sessionID, false
		default:
		}
	}
	m.sessions[sessionID] = session
	m.mu.Unlock()

	if done != nil {
		go m.watchAdmission(sessionID, session, done, session.stopCh)
	}
	return sessionID, true
}

// watchAdmission outlives the tunnel: an ended session stays listed with its
// error until the user stops it (closing stopCh) or its admission retires.
func (m *PortForwardManager) watchAdmission(sessionID string, session *PortForwardSession, admissionDone, stopped <-chan struct{}) {
	select {
	case <-admissionDone:
	case <-stopped:
		return
	}
	m.mu.Lock()
	if m.sessions[sessionID] == session {
		log.Printf("Stopping port forward %s (%s/%s)", sessionID, session.Namespace, session.PodName)
		stopPortForwardSessionLocked(session)
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
}

func (m *PortForwardManager) stopAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, session := range m.sessions {
		log.Printf("Stopping port forward %s (%s/%s)", id, session.Namespace, session.PodName)
		stopPortForwardSessionLocked(session)
		delete(m.sessions, id)
	}
}

func stopPortForwardSessionLocked(session *PortForwardSession) {
	if session.cancel != nil {
		session.cancel()
	}
	if session.stopCh != nil {
		select {
		case <-session.stopCh:
		default:
			close(session.stopCh)
		}
	}
	session.Status = "stopped"
}

func (m *PortForwardManager) finishStart(sessionID string) (*PortForwardSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	session, ok := m.sessions[sessionID]
	if !ok || session.Status == "stopped" {
		return nil, errPortForwardStoppedWhileStarting
	}
	if session.Status == "error" {
		return nil, errors.New(session.Error)
	}

	session.Status = "running"
	response := *session
	return &response, nil
}

// handleListPortForwards returns all active port forward sessions for the serving admission
func (s *Server) handleListPortForwards(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, s.portForwards.listForAdmission(k8s.ServingConnectionID()))
}

// PortForwardRequest is the request body for creating a port forward
type PortForwardRequest struct {
	Namespace     string `json:"namespace"`
	PodName       string `json:"podName,omitempty"`
	ServiceName   string `json:"serviceName,omitempty"`
	PodPort       int    `json:"podPort"`
	LocalPort     int    `json:"localPort,omitempty"`     // 0 = auto-assign
	ListenAddress string `json:"listenAddress,omitempty"` // "127.0.0.1" (default) or "0.0.0.0"
}

// handleStartPortForward creates a new port forward session
func (s *Server) handleStartPortForward(w http.ResponseWriter, r *http.Request) {
	// Port-forward opens a local TCP listener on the radar host. In-cluster the
	// listener lives on the radar pod, unreachable from the user's browser, so
	// the feature can't work — refuse rather than create a session that proxies
	// to nowhere. The capability is reported false here too, so the UI never
	// offers this; this guards direct/stale callers.
	if k8s.RunsAsServer() {
		s.writeError(w, http.StatusBadRequest, "Port forwarding is unavailable when Radar runs in a pod")
		return
	}

	var req PortForwardRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.Namespace == "" || req.PodPort == 0 {
		s.writeError(w, http.StatusBadRequest, "namespace and podPort are required")
		return
	}

	if req.PodName == "" && req.ServiceName == "" {
		s.writeError(w, http.StatusBadRequest, "either podName or serviceName is required")
		return
	}

	// Audit before the client check so attempted-but-denied requests still
	// leave a trail for security review.
	auth.AuditLog(r, req.Namespace, req.PodName)
	// The person's own client would refuse it too; this says why up front.
	// A Service is refused by its namespace, the same as the Pod behind it.
	if msg, refused := k8s.BlockedRefusal(auth.UserFromContext(r.Context()), req.Namespace, "create", "", "pods", "portforward", req.PodName); refused {
		s.writeError(w, http.StatusForbidden, msg)
		return
	}
	client := s.getClientForRequest(r)
	config := s.getConfigForRequest(r)
	if client == nil || config == nil {
		s.writeError(w, http.StatusServiceUnavailable, "K8s client not initialized")
		return
	}

	// If service name provided, find a pod backing it and resolve the target port
	podName := req.PodName
	podPort := req.PodPort
	scheme := ""
	servicePort := 0
	serviceResolved := false
	if req.ServiceName != "" && podName == "" {
		foundPod, containerPort, svcScheme, err := findPodForService(r.Context(), client, req.Namespace, req.ServiceName, req.PodPort)
		if err != nil {
			s.writeError(w, http.StatusNotFound, fmt.Sprintf("No pod found for service %s: %v", req.ServiceName, err))
			return
		}
		servicePort = req.PodPort
		podName = foundPod
		podPort = containerPort
		scheme = svcScheme
		serviceResolved = true
	}

	// Validate that the pod actually exposes this port (skip for service-resolved ports
	// since the service spec is authoritative and containers may not declare ports)
	if !serviceResolved {
		podScheme, err := validatePodPort(r.Context(), client, req.Namespace, podName, podPort)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		scheme = podScheme
	}

	listenAddr, err := normalizePortForwardAddress(req.ListenAddress)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// If no local port was requested, mirror kubectl port-forward and use the
	// remote port the user picked when it is available on this machine. This
	// keeps the common case (for example 9898 -> 9898) from needing an edit
	// after the forward starts. Fall back to an ephemeral port when the local
	// port is already taken or cannot be bound.
	localPort := req.LocalPort
	if localPort == 0 {
		port, err := s.portForwards.autoLocalPort(req.PodPort, listenAddr)
		if err != nil {
			s.writeError(w, http.StatusInternalServerError, "Failed to find free port")
			return
		}
		localPort = port
	}

	admission, ok := k8s.AdmissionFrom(r.Context())
	if !ok {
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable,
			"Nothing was changed: Radar has no usable cluster connection right now. Try again once it is connected.")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopCh := make(chan struct{})

	session := &PortForwardSession{
		Namespace:     req.Namespace,
		PodName:       podName,
		PodPort:       podPort,
		LocalPort:     localPort,
		ListenAddress: listenAddr,
		ServiceName:   req.ServiceName,
		ServicePort:   servicePort,
		Scheme:        scheme,
		StartedAt:     time.Now(),
		Status:        "starting",
		cancel:        cancel,
		stopCh:        stopCh,
		restConfig:    config,
		k8sClient:     client,
	}
	sessionID, registered := s.portForwards.register(session, admission)
	if registered {
		go func() {
			defer cancel()
			err := s.portForwards.runPortForward(ctx, session)
			s.portForwards.mu.Lock()
			if session.Status != "stopped" {
				if err != nil {
					session.Status = "error"
					// Make error message more user-friendly
					errMsg := err.Error()
					if strings.Contains(errMsg, "connection refused") {
						errMsg = fmt.Sprintf("Connection refused - nothing listening on port %d in the pod", session.PodPort)
					} else if strings.Contains(errMsg, "lost connection") {
						errMsg = fmt.Sprintf("Lost connection to pod - port %d may not be available", session.PodPort)
					}
					session.Error = errMsg
					log.Printf("Port forward %s error: %v", sessionID, err)
				} else {
					session.Status = "stopped"
				}
			}
			s.portForwards.mu.Unlock()
		}()

		// Wait briefly for port forward to start
		time.Sleep(100 * time.Millisecond)
	}

	response, err := s.portForwards.finishStart(sessionID)
	if errors.Is(err, errPortForwardStoppedWhileStarting) {
		s.writeError(w, http.StatusConflict, "Port forward was stopped while starting")
		return
	}
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, response)
}

// handleStopPortForward stops an active port forward session
func (s *Server) handleStopPortForward(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "id")
	if !s.portForwards.stopForAdmission(sessionID, k8s.ServingConnectionID()) {
		s.writeError(w, http.StatusNotFound, "Session not found")
		return
	}
	s.writeJSON(w, map[string]string{"status": "stopped"})
}

func (m *PortForwardManager) runPortForward(ctx context.Context, session *PortForwardSession) error {
	client := session.k8sClient
	config := session.restConfig

	// Build port forward request
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(session.PodName).
		Namespace(session.Namespace).
		SubResource("portforward").
		VersionedParams(&corev1.PodPortForwardOptions{
			Ports: []int32{int32(session.PodPort)},
		}, scheme.ParameterCodec)

	dialer, err := pfpkg.NewDialerWithContext(ctx, config, req.URL())
	if err != nil {
		return err
	}

	ports := []string{fmt.Sprintf("%d:%d", session.LocalPort, session.PodPort)}
	addresses := []string{session.ListenAddress}
	readyCh := make(chan struct{})

	// Discard output - in production you might want to capture this
	out := io.Discard
	errOut := io.Discard

	pf, err := portforward.NewOnAddresses(dialer, addresses, ports, session.stopCh, readyCh, out, errOut)
	if err != nil {
		return fmt.Errorf("failed to create port forwarder: %w", err)
	}

	// Run in goroutine and wait for ready or error
	errCh := make(chan error, 1)
	go func() {
		errCh <- pf.ForwardPorts()
	}()

	select {
	case <-readyCh:
		m.mu.Lock()
		if session.Status == "starting" {
			session.Status = "running"
		}
		m.mu.Unlock()
		log.Printf("Port forward %s: %s:%d -> %s/%s:%d",
			session.ID, session.ListenAddress, session.LocalPort, session.Namespace, session.PodName, session.PodPort)
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return nil
	}

	// Wait for completion
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return nil
	}
}

// findPodForService resolves a service port to a backing pod and the container target port.
// It returns the pod name, the resolved container port to forward to, and the
// inferred scheme (see servicePortScheme).
// This follows the same resolution logic as kubectl port-forward:
//   - Headless services (ClusterIP=None): use the service port directly
//   - Integer targetPort: use the targetPort value (defaults to service port if unset)
//   - Named targetPort: look up the container port by name from the pod spec
//
// Callers pass the impersonated client from getClientForRequest so the
// service/pod reads are subject to the user's K8s RBAC.
func findPodForService(ctx context.Context, client kubernetes.Interface, namespace, serviceName string, servicePort int) (string, int, string, error) {
	if client == nil {
		return "", 0, "", fmt.Errorf("cluster client not available")
	}

	// Get service
	svc, err := client.CoreV1().Services(namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to get service: %w", err)
	}

	return findPodForServicePort(ctx, client, svc, servicePort)
}

// findPodForServicePort is findPodForService for a Service already read.
func findPodForServicePort(ctx context.Context, client kubernetes.Interface, svc *corev1.Service, servicePort int) (string, int, string, error) {
	if len(svc.Spec.Selector) == 0 {
		return "", 0, "", fmt.Errorf("service has no selector")
	}

	// Find the matching service port entry
	var servicePortSpec corev1.ServicePort
	found := false
	for _, port := range svc.Spec.Ports {
		if int(port.Port) == servicePort {
			servicePortSpec = port
			found = true
			break
		}
	}
	if !found {
		return "", 0, "", fmt.Errorf("service does not expose port %d", servicePort)
	}

	// Find pods matching selector
	pods, err := client.CoreV1().Pods(svc.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set(svc.Spec.Selector).String(),
	})
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to list pods: %w", err)
	}

	if len(pods.Items) == 0 {
		return "", 0, "", fmt.Errorf("no pods found matching selector")
	}

	scheme := servicePortScheme(svc, servicePortSpec, pods.Items)

	// Headless services (ClusterIP=None) skip targetPort resolution (matches kubectl behavior)
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		if serving := pfpkg.ServingPods(pods.Items); len(serving) > 0 {
			return serving[0].Name, servicePort, scheme, nil
		}
		return "", 0, "", fmt.Errorf("no running pod found (pods being deleted are skipped)")
	}

	if servicePortSpec.TargetPort.Type == intstr.String && servicePortSpec.TargetPort.StrVal != "" {
		for _, pod := range pfpkg.ServingPods(pods.Items) {
			if resolved, ok := k8score.ResolveServiceTargetPort(servicePortSpec, pod.Spec.Containers); ok {
				return pod.Name, resolved, scheme, nil
			}
		}
		return "", 0, "", fmt.Errorf("no running pod found with named port %q (pods being deleted are skipped)", servicePortSpec.TargetPort.StrVal)
	}

	containerPort, _ := k8score.ResolveServiceTargetPort(servicePortSpec, nil)

	// The service spec is authoritative for the port, and containers can listen
	// on ports without declaring them in the pod spec.
	if serving := pfpkg.ServingPods(pods.Items); len(serving) > 0 {
		return serving[0].Name, containerPort, scheme, nil
	}

	return "", 0, "", fmt.Errorf("no running pod found (pods being deleted are skipped)")
}

// servicePortScheme infers a scheme from the Service port and the container port
// the tunnel reaches, names before numbers. A container port named exactly http
// or https comes before the Service port's name, because the tunnel bypasses any
// TLS terminated in front of the Service. An appProtocol that names a protocol
// describes the pod, so it stands.
func servicePortScheme(svc *corev1.Service, port corev1.ServicePort, pods []corev1.Pod) string {
	appProtocol := ""
	if port.AppProtocol != nil {
		appProtocol = *port.AppProtocol
	}
	if port.Name == "grpc-web" { // serves browsers, even in front of a container port named grpc
		return k8score.InferPortScheme(port.Name, appProtocol, port.Port)
	}
	scheme := k8score.InferPortScheme(port.Name, appProtocol, 0)
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		port.TargetPort = intstr.FromInt32(port.Port)
	}
	for _, pod := range pfpkg.ServingPods(pods) {
		target, ok := k8score.ResolveServiceTargetPort(port, pod.Spec.Containers)
		if !ok {
			continue
		}
		name := port.TargetPort.StrVal
		if name == "" {
			name = containerPortName(pod, target)
		}
		if (name == "http" || name == "https") && k8score.InferPortScheme("", appProtocol, 0) == "" {
			return name
		}
		return cmp.Or(
			scheme,
			k8score.InferPortScheme(name, "", 0),
			k8score.InferPortScheme("", "", port.Port),
			k8score.InferPortScheme("", "", int32(target)),
		)
	}
	return scheme
}

// containerPortName reads TCP ports only: the tunnel is TCP, and a UDP port can
// share its number, as http3 does with https.
func containerPortName(pod *corev1.Pod, port int) string {
	for _, container := range pod.Spec.Containers {
		for _, p := range container.Ports {
			if int(p.ContainerPort) == port && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
				return p.Name
			}
		}
	}
	return ""
}

// validatePodPort checks if the pod actually exposes the requested port and
// returns the scheme inferred from the matching container port.
// Uses the caller-supplied impersonated client so the pod read is subject
// to the user's K8s RBAC.
func validatePodPort(ctx context.Context, client kubernetes.Interface, namespace, podName string, port int) (string, error) {
	if client == nil {
		return "", fmt.Errorf("cluster client not available")
	}

	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to get pod: %w", err)
	}

	if pod.Status.Phase != corev1.PodRunning {
		return "", fmt.Errorf("pod is not running (status: %s)", pod.Status.Phase)
	}

	scheme, ok := podPortScheme(pod, port)
	if !ok {
		// List available ports for better error message
		var availablePorts []string
		for _, container := range pod.Spec.Containers {
			for _, p := range container.Ports {
				availablePorts = append(availablePorts, fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol))
			}
		}
		if len(availablePorts) == 0 {
			return "", fmt.Errorf("pod does not expose any ports")
		}
		return "", fmt.Errorf("pod does not expose port %d. Available ports: %s", port, strings.Join(availablePorts, ", "))
	}

	return scheme, nil
}

// podPortScheme finds the container port matching `port` and returns the
// inferred scheme. Second return is false if no container exposes the port.
// ContainerPort has no AppProtocol field (unlike ServicePort), so we infer
// from name + number only.
func podPortScheme(pod *corev1.Pod, port int) (string, bool) {
	for _, container := range pod.Spec.Containers {
		for _, p := range container.Ports {
			if int(p.ContainerPort) == port {
				return k8score.InferPortScheme(p.Name, "", p.ContainerPort), true
			}
		}
	}
	return "", false
}

// findLocalPort returns preferred when nothing on this machine holds it and an
// ephemeral port otherwise. The probe listeners are closed before returning so
// the forwarder can bind the selected port itself.
func findLocalPort(preferred int, listenAddr string) (int, error) {
	if preferred > 0 && preferred <= 65535 && localPortFree(preferred, listenAddr) {
		return preferred, nil
	}

	l, err := net.Listen("tcp", net.JoinHostPort(listenAddr, "0"))
	if err != nil {
		return 0, err
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port, nil
}

// localPortFree reports whether port can be bound on listenAddr and is not
// held on another local address. A bind on 127.0.0.1 succeeds even while a
// process (a Docker-published port, a dev server on ::1) listens on the
// wildcard or on ::1, and that process would then answer some connections to
// localhost:<port>. A machine without IPv6 loopback skips the ::1 check.
func localPortFree(port int, listenAddr string) bool {
	for _, addr := range []string{listenAddr, "127.0.0.1", "0.0.0.0", "::1"} {
		if !canListen(addr, port) && (addr != "::1" || canListen(addr, 0)) {
			return false
		}
	}
	return true
}

func canListen(addr string, port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// AvailablePort represents a port that can be forwarded
type AvailablePort struct {
	Port          int    `json:"port"`
	Protocol      string `json:"protocol"`
	ContainerName string `json:"containerName"`
	Name          string `json:"name,omitempty"`   // Named port
	Scheme        string `json:"scheme,omitempty"` // "https", "http", "tcp" (known not HTTP), or "" if unknown
}

// AvailablePortsResponse is the response for the available ports endpoint
type AvailablePortsResponse struct {
	Ports []AvailablePort `json:"ports"`
}

// handleGetAvailablePorts returns the ports available for forwarding on a pod or service
func (s *Server) handleGetAvailablePorts(w http.ResponseWriter, r *http.Request) {
	namespace := chi.URLParam(r, "namespace")
	resourceType := chi.URLParam(r, "type") // "pod" or "service"
	name := chi.URLParam(r, "name")

	client := s.getClientForRequest(r)
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "cluster client not available — check cluster connection")
		return
	}

	var ports []AvailablePort

	switch resourceType {
	case "pod", "pods":
		pod, err := client.CoreV1().Pods(namespace).Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			s.writeError(w, http.StatusNotFound, fmt.Sprintf("Pod not found: %v", err))
			return
		}

		for _, container := range pod.Spec.Containers {
			for _, p := range container.Ports {
				ports = append(ports, AvailablePort{
					Port:          int(p.ContainerPort),
					Protocol:      string(p.Protocol),
					ContainerName: container.Name,
					Name:          p.Name,
					Scheme:        k8score.InferPortScheme(p.Name, "", p.ContainerPort),
				})
			}
		}

	case "service", "services":
		svc, err := client.CoreV1().Services(namespace).Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			s.writeError(w, http.StatusNotFound, fmt.Sprintf("Service not found: %v", err))
			return
		}

		for _, p := range svc.Spec.Ports {
			appProto := ""
			if p.AppProtocol != nil {
				appProto = *p.AppProtocol
			}
			port := AvailablePort{
				Port:     int(p.Port),
				Protocol: string(p.Protocol),
				Name:     p.Name,
				Scheme:   k8score.InferPortScheme(p.Name, appProto, p.Port),
			}
			// If targetPort is different, note it
			if p.TargetPort.Type == intstr.String && p.TargetPort.StrVal != "" {
				port.Name = fmt.Sprintf("%s (-> %s)", p.Name, p.TargetPort.StrVal)
			} else if p.TargetPort.IntVal > 0 && int(p.TargetPort.IntVal) != int(p.Port) {
				port.Name = fmt.Sprintf("%s (-> %d)", p.Name, p.TargetPort.IntVal)
			}
			ports = append(ports, port)
		}

	default:
		s.writeError(w, http.StatusBadRequest, "Invalid resource type. Use 'pod' or 'service'")
		return
	}

	s.writeJSON(w, AvailablePortsResponse{Ports: ports})
}
