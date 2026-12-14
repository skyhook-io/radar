package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	Scheme        string    `json:"scheme,omitempty"`      // "https", "http", or "" if unknown
	StartedAt     time.Time `json:"startedAt"`
	Status        string    `json:"status"` // "starting", "running", "reconnecting", "stopped", "error"
	Error         string    `json:"error,omitempty"`

	admissionID string
	cancel      context.CancelFunc
	stopCh      chan struct{}
	restConfig  *rest.Config         // impersonated or shared config
	k8sClient   kubernetes.Interface // impersonated or shared client
}

const (
	defaultPortForwardBackoffInitial = 1 * time.Second
	defaultPortForwardBackoffMax     = 30 * time.Second
	portForwardErrBufLimit           = 4096
)

type portForwardRunner func(ctx context.Context, session PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, errOut io.Writer) error

// PortForwardManager manages active port forward sessions
type PortForwardManager struct {
	sessions            map[string]*PortForwardSession
	mu                  sync.RWMutex
	nextID              int
	runForward          portForwardRunner
	subscribePodChanges func(k8s.ResourceObserver) func()
	backoffInitial      time.Duration
	backoffMax          time.Duration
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
		if session.admissionID == admissionID && (session.Status == "starting" || session.Status == "running" || session.Status == "reconnecting") {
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

	// Find available local port if not specified
	localPort := req.LocalPort
	if localPort == 0 {
		port, err := findFreePort()
		if err != nil {
			s.writeError(w, http.StatusInternalServerError, "Failed to find free port")
			return
		}
		localPort = port
	}

	listenAddr, err := normalizePortForwardAddress(req.ListenAddress)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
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
			s.portForwards.runSession(ctx, session)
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

func (m *PortForwardManager) forwardRunner() portForwardRunner {
	if m.runForward != nil {
		return m.runForward
	}
	return defaultRunPortForward
}

func (m *PortForwardManager) initialBackoff() time.Duration {
	if m.backoffInitial > 0 {
		return m.backoffInitial
	}
	return defaultPortForwardBackoffInitial
}

func (m *PortForwardManager) maxBackoff() time.Duration {
	if m.backoffMax > 0 {
		return m.backoffMax
	}
	return defaultPortForwardBackoffMax
}

func (m *PortForwardManager) isSessionStopped(session *PortForwardSession) bool {
	m.mu.RLock()
	stopped := session.Status == "stopped"
	m.mu.RUnlock()
	if stopped {
		return true
	}
	if session.stopCh != nil {
		select {
		case <-session.stopCh:
			return true
		default:
		}
	}
	return false
}

func (m *PortForwardManager) subscribePod(namespace, podName string, podGoneCh chan<- string) func() {
	subscribe := m.subscribePodChanges
	if subscribe == nil {
		cache := k8s.GetResourceCache()
		if cache == nil {
			return func() {}
		}
		subscribe = cache.SubscribeObservedChanges
	}
	return subscribe(func(_ kubernetes.Interface, change k8s.ResourceChange, obj, _ any) {
		if change.Kind != "Pod" || change.Namespace != namespace || change.Name != podName {
			return
		}
		var reason string
		switch change.Operation {
		case "delete":
			reason = fmt.Sprintf("Pod %s was deleted", podName)
		case "update":
			if pod, ok := obj.(*corev1.Pod); ok {
				reason = podUnavailableReason(pod)
			}
		}
		if reason == "" {
			return
		}
		select {
		case podGoneCh <- reason:
		default:
		}
	})
}

func podUnavailableReason(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if pod.DeletionTimestamp != nil {
		return fmt.Sprintf("Pod %s is terminating", pod.Name)
	}
	if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
		return fmt.Sprintf("Pod %s is no longer running (%s)", pod.Name, pod.Status.Phase)
	}
	return ""
}

func (m *PortForwardManager) runSession(ctx context.Context, session *PortForwardSession) {
	hasEstablished := false
	backoff := m.initialBackoff()
	maxBackoff := m.maxBackoff()

	for {
		established, podGoneReason, attemptErr, stderrLine := m.runAttempt(ctx, session, hasEstablished)
		if established {
			hasEstablished = true
			backoff = m.initialBackoff()
		}

		if ctx.Err() != nil || m.isSessionStopped(session) {
			return
		}

		cause := podGoneReason
		if cause == "" && attemptErr != nil {
			cause = m.describeTunnelError(ctx, session, attemptErr, stderrLine)
		}
		if cause == "" {
			m.mu.RLock()
			podName := session.PodName
			m.mu.RUnlock()
			cause = fmt.Sprintf("Port forward to pod %s ended unexpectedly", podName)
		}

		m.mu.Lock()
		if session.Status == "stopped" {
			m.mu.Unlock()
			return
		}
		serviceName := session.ServiceName
		sessionID := session.ID
		namespace := session.Namespace
		if !hasEstablished || serviceName == "" {
			session.Status = "error"
			session.Error = cause
			m.mu.Unlock()
			log.Printf("Port forward %s error: %s", sessionID, cause)
			return
		}
		session.Status = "reconnecting"
		session.Error = cause
		servicePort := session.ServicePort
		if servicePort == 0 {
			servicePort = session.PodPort
		}
		client := session.k8sClient
		m.mu.Unlock()

		log.Printf("Port forward %s (%s/%s) disconnected (%s); reconnecting", sessionID, namespace, serviceName, cause)

		if !established {
			backoff = min(backoff*2, maxBackoff)
		}

		if !m.reconnectService(ctx, session, client, namespace, serviceName, servicePort, &backoff, maxBackoff) {
			return
		}
	}
}

func (m *PortForwardManager) reconnectService(
	ctx context.Context,
	session *PortForwardSession,
	client kubernetes.Interface,
	namespace, serviceName string,
	servicePort int,
	backoff *time.Duration,
	maxBackoff time.Duration,
) bool {
	for {
		timer := time.NewTimer(*backoff)
		select {
		case <-timer.C:
		case <-session.stopCh:
			timer.Stop()
			return false
		case <-ctx.Done():
			timer.Stop()
			return false
		}

		newPod, newPort, newScheme, err := findPodForService(ctx, client, namespace, serviceName, servicePort)
		if err == nil {
			m.mu.Lock()
			if session.Status == "stopped" {
				m.mu.Unlock()
				return false
			}
			session.PodName = newPod
			session.PodPort = newPort
			session.Scheme = newScheme
			m.mu.Unlock()
			return true
		}

		if ctx.Err() != nil || m.isSessionStopped(session) {
			return false
		}

		if isPermanentReconnectError(err) {
			errMsg := fmt.Sprintf("Cannot reconnect service %s: %v", serviceName, err)
			m.mu.Lock()
			if session.Status != "stopped" {
				session.Status = "error"
				session.Error = errMsg
			}
			sessionID := session.ID
			m.mu.Unlock()
			log.Printf("Port forward %s error: %s", sessionID, errMsg)
			return false
		}

		m.mu.Lock()
		if session.Status == "stopped" {
			m.mu.Unlock()
			return false
		}
		session.Status = "reconnecting"
		session.Error = fmt.Sprintf("Waiting for a ready pod for service %s: %v", serviceName, err)
		m.mu.Unlock()

		*backoff = min(*backoff*2, maxBackoff)
	}
}

func isPermanentReconnectError(err error) bool {
	return apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err)
}

func (m *PortForwardManager) runAttempt(ctx context.Context, session *PortForwardSession, reconnecting bool) (bool, string, error, string) {
	m.mu.RLock()
	snap := *session
	m.mu.RUnlock()

	attemptCtx, attemptCancel := context.WithCancel(ctx)
	defer attemptCancel()

	attemptStopCh := make(chan struct{})
	var closeStopOnce sync.Once
	stopAttempt := func() {
		attemptCancel()
		closeStopOnce.Do(func() { close(attemptStopCh) })
	}
	defer stopAttempt()

	podGoneCh := make(chan string, 1)
	unsubscribe := m.subscribePod(snap.Namespace, snap.PodName, podGoneCh)
	defer unsubscribe()

	errBuf := newPFTailBuffer(portForwardErrBufLimit)
	readyCh := make(chan struct{})
	errCh := make(chan error, 1)

	go func() {
		errCh <- m.forwardRunner()(attemptCtx, snap, attemptStopCh, readyCh, errBuf)
	}()

	// Waiting for errCh after stopAttempt ensures client-go closes the local
	// TCP listener before a reconnect attempt tries to rebind the same port.
	select {
	case <-readyCh:
		m.mu.Lock()
		if session.Status == "starting" || session.Status == "reconnecting" {
			session.Status = "running"
			session.Error = ""
		}
		m.mu.Unlock()
		if reconnecting {
			log.Printf("Port forward %s reconnected: %s:%d -> %s/%s:%d",
				snap.ID, snap.ListenAddress, snap.LocalPort, snap.Namespace, snap.PodName, snap.PodPort)
		} else {
			log.Printf("Port forward %s: %s:%d -> %s/%s:%d",
				snap.ID, snap.ListenAddress, snap.LocalPort, snap.Namespace, snap.PodName, snap.PodPort)
		}
	case reason := <-podGoneCh:
		stopAttempt()
		<-errCh
		return false, reason, nil, errBuf.LastLine()
	case err := <-errCh:
		return false, "", err, errBuf.LastLine()
	case <-session.stopCh:
		stopAttempt()
		<-errCh
		return false, "", nil, ""
	case <-ctx.Done():
		stopAttempt()
		<-errCh
		return false, "", nil, ""
	}

	select {
	case reason := <-podGoneCh:
		stopAttempt()
		<-errCh
		return true, reason, nil, errBuf.LastLine()
	case err := <-errCh:
		return true, "", err, errBuf.LastLine()
	case <-session.stopCh:
		stopAttempt()
		<-errCh
		return true, "", nil, ""
	case <-ctx.Done():
		stopAttempt()
		<-errCh
		return true, "", nil, ""
	}
}

func defaultRunPortForward(ctx context.Context, session PortForwardSession, stopCh <-chan struct{}, readyCh chan struct{}, errOut io.Writer) error {
	req := session.k8sClient.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(session.PodName).
		Namespace(session.Namespace).
		SubResource("portforward").
		VersionedParams(&corev1.PodPortForwardOptions{
			Ports: []int32{int32(session.PodPort)},
		}, scheme.ParameterCodec)

	dialer, err := pfpkg.NewDialerWithContext(ctx, session.restConfig, req.URL())
	if err != nil {
		return err
	}

	ports := []string{fmt.Sprintf("%d:%d", session.LocalPort, session.PodPort)}
	addresses := []string{session.ListenAddress}

	pf, err := portforward.NewOnAddresses(dialer, addresses, ports, stopCh, readyCh, io.Discard, errOut)
	if err != nil {
		return fmt.Errorf("failed to create port forwarder: %w", err)
	}

	return pf.ForwardPorts()
}

func (m *PortForwardManager) describeTunnelError(ctx context.Context, session *PortForwardSession, err error, stderrLine string) string {
	m.mu.RLock()
	ns := session.Namespace
	podName := session.PodName
	podPort := session.PodPort
	client := session.k8sClient
	m.mu.RUnlock()

	if strings.Contains(strings.ToLower(err.Error()), "lost connection") && client != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		pod, getErr := client.CoreV1().Pods(ns).Get(checkCtx, podName, metav1.GetOptions{})
		cancel()
		if apierrors.IsNotFound(getErr) {
			return fmt.Sprintf("Pod %s was deleted", podName)
		}
		if getErr == nil {
			if reason := podUnavailableReason(pod); reason != "" {
				return reason
			}
		}
	}

	return formatPortForwardError(podName, podPort, err, stderrLine)
}

func formatPortForwardError(podName string, podPort int, err error, stderrLine string) string {
	errMsg := err.Error()
	detail := strings.TrimSpace(stderrLine)
	combined := strings.ToLower(errMsg + " " + detail)

	if strings.Contains(combined, "connection refused") {
		return fmt.Sprintf("Connection refused on %s:%d (nothing listening on that port)", podName, podPort)
	}
	if strings.Contains(strings.ToLower(errMsg), "lost connection") {
		if detail != "" && !strings.EqualFold(detail, errMsg) {
			return fmt.Sprintf("Lost connection to pod %s: %s", podName, detail)
		}
		return fmt.Sprintf("Lost connection to pod %s", podName)
	}
	if detail != "" && !strings.Contains(errMsg, detail) {
		return fmt.Sprintf("%s: %s", errMsg, detail)
	}
	return errMsg
}

type pfTailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func newPFTailBuffer(limit int) *pfTailBuffer {
	return &pfTailBuffer{limit: limit}
}

func (b *pfTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}

func (b *pfTailBuffer) LastLine() string {
	b.mu.Lock()
	raw := string(b.data)
	b.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

// findPodForService resolves a service port to a backing pod and the container target port.
// It returns the pod name, the resolved container port to forward to, and the
// inferred URL scheme ("https"/"http"/"") guessed from the matching service
// port's appProtocol/name/number.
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

	if len(svc.Spec.Selector) == 0 {
		return "", 0, "", fmt.Errorf("service has no selector")
	}

	// Find the matching service port entry
	var servicePortSpec corev1.ServicePort
	var scheme string
	found := false
	for _, port := range svc.Spec.Ports {
		if int(port.Port) == servicePort {
			servicePortSpec = port
			appProto := ""
			if port.AppProtocol != nil {
				appProto = *port.AppProtocol
			}
			scheme = k8score.InferPortScheme(port.Name, appProto, port.Port)
			found = true
			break
		}
	}
	if !found {
		return "", 0, "", fmt.Errorf("service does not expose port %d", servicePort)
	}

	// Find pods matching selector
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set(svc.Spec.Selector).String(),
	})
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to list pods: %w", err)
	}

	if len(pods.Items) == 0 {
		return "", 0, "", fmt.Errorf("no pods found matching selector")
	}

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

// validatePodPort checks if the pod actually exposes the requested port and
// returns the URL scheme inferred from the matching container port.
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
// inferred URL scheme. Second return is false if no container exposes the port.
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

func findFreePort() (int, error) {
	addr, err := net.ResolveTCPAddr("tcp", "localhost:0")
	if err != nil {
		return 0, err
	}

	l, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return 0, err
	}
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port, nil
}

// AvailablePort represents a port that can be forwarded
type AvailablePort struct {
	Port          int    `json:"port"`
	Protocol      string `json:"protocol"`
	ContainerName string `json:"containerName"`
	Name          string `json:"name,omitempty"`   // Named port
	Scheme        string `json:"scheme,omitempty"` // "https", "http", or "" if unknown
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
