package traffic

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/traffic/goldmanepb"
)

const (
	goldmaneService   = "goldmane"
	goldmanePort      = 7443
	goldmaneNamespace = "calico-system"
	// The Tigera operator issues Goldmane's server certificate and only trusts
	// clients signed by its own CA, with no check on the client's name. Radar
	// presents Calico Whisker's client certificate, which is the one the
	// operator issues for reading Goldmane.
	whiskerClientSecret = "whisker-backend-key-pair"
	whiskerCABundle     = "whisker-ca-bundle"

	// Goldmane aggregates into 15-second buckets, so polling faster only reads
	// the same data again.
	calicoPollInterval = 15 * time.Second
	calicoPageSize     = 1000
	calicoMaxRecords   = 20_000
	calicoPingTimeout  = 3 * time.Second
)

const whiskerEnableCommand = `kubectl apply -f - <<EOF
apiVersion: operator.tigera.io/v1
kind: Whisker
metadata:
  name: default
EOF`

// calicoRetryInterval spaces reconnect attempts made from flow reads.
const calicoRetryInterval = 10 * time.Second

// errWhiskerMissing: Goldmane needs a client certificate and the one Radar
// borrows, Whisker's, does not exist because Whisker is off.
var errWhiskerMissing = errors.New("Calico Goldmane only accepts clients with a certificate, and Radar uses Calico Whisker's. Whisker is turned off")

// CalicoSource reads flows from Calico Goldmane, the flow aggregator Calico
// 3.30+ runs next to Felix.
type CalicoSource struct {
	k8sClient kubernetes.Interface
	// dynamic reads the FelixConfiguration that says where Calico sends its
	// flows. Nil when Radar has no dynamic client.
	dynamic   dynamic.Interface
	forwards  *portforward.Manager
	handles   *portforward.Handles
	inCluster bool
	// workloadFor resolves a Calico aggregated pod name (a pod generateName)
	// to the workload that owns those pods. Nil when Radar has no pod cache.
	workloadFor func(namespace, generateName string) (kind, name string, ok bool)

	mu             sync.Mutex
	namespace      string
	clusterIP      string
	targetPort     int
	mtls           bool
	currentContext string
	conn           *grpc.ClientConn
	client         goldmanepb.FlowsClient
	forward        *portforward.Handle
	addr           string
	closed         bool
	// needsWhisker is set by the last Detect when Whisker being off is all
	// that stops Radar from connecting.
	needsWhisker bool
	// versionMismatch caches versionMismatchSentence's answer for a minute.
	versionMismatch  string
	versionCheckedAt time.Time
	retryAfter       time.Time
}

func NewCalicoSource(client kubernetes.Interface) *CalicoSource {
	return &CalicoSource{k8sClient: client, inCluster: k8s.IsInCluster()}
}

func (c *CalicoSource) Name() string { return "calico" }

// NeedsWhisker reports whether the last detection found Goldmane usable once
// Whisker is turned on.
func (c *CalicoSource) NeedsWhisker() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.needsWhisker
}

// Detect looks for the goldmane Service, then for a ready Goldmane pod behind
// it, and decides from that pod whether Goldmane requires mTLS.
func (c *CalicoSource) Detect(ctx context.Context) (*DetectionResult, error) {
	c.mu.Lock()
	c.needsWhisker = false
	c.mu.Unlock()
	svc, err := c.findService(ctx)
	if err != nil {
		return nil, err
	}
	if svc == nil {
		return &DetectionResult{Message: "Calico Goldmane not found."}, nil
	}
	result := &DetectionResult{Present: true}

	var pod *corev1.Pod
	if len(svc.Spec.Selector) > 0 {
		pods, err := c.k8sClient.CoreV1().Pods(svc.Namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
		})
		if err != nil {
			return nil, fmt.Errorf("listing Goldmane pods in %s: %w", svc.Namespace, err)
		}
		pod = readyPod(pods.Items)
	}
	if pod == nil {
		result.Message = fmt.Sprintf("Calico Goldmane is installed in %s but not running. Check the goldmane pods there.", svc.Namespace)
		return result, nil
	}
	container := goldmaneContainer(pod)
	result.Version = imageTag(container.Image)
	mtls := false
	for _, env := range container.Env {
		if env.Name == "SERVER_CERT_PATH" && env.Value != "" {
			mtls = true
		}
	}
	if mtls {
		_, err := c.loadClientTLS(ctx, svc.Namespace)
		c.mu.Lock()
		c.needsWhisker = errors.Is(err, errWhiskerMissing)
		c.mu.Unlock()
		if err != nil {
			result.Message = err.Error()
			return result, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.namespace != svc.Namespace || c.mtls != mtls || c.clusterIP != svc.Spec.ClusterIP {
		c.closeConnectionLocked()
	}
	c.namespace = svc.Namespace
	c.clusterIP = svc.Spec.ClusterIP
	c.targetPort = goldmaneTargetPort(svc, pod)
	c.mtls = mtls
	c.mu.Unlock()

	result.Available = true
	security := "plaintext"
	if mtls {
		security = "mTLS"
	}
	result.Message = fmt.Sprintf("Calico Goldmane found in %s (%s)", svc.Namespace, security)
	return result, nil
}

// findService returns the goldmane Service serving port 7443, looking in
// calico-system first. Nil when there is none.
func (c *CalicoSource) findService(ctx context.Context) (*corev1.Service, error) {
	svc, err := c.k8sClient.CoreV1().Services(goldmaneNamespace).Get(ctx, goldmaneService, metav1.GetOptions{})
	if err == nil && servesGoldmanePort(svc) {
		return svc, nil
	}
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
		return nil, fmt.Errorf("reading Service %s/%s: %w", goldmaneNamespace, goldmaneService, err)
	}
	list, err := c.k8sClient.CoreV1().Services("").List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + goldmaneService})
	if apierrors.IsForbidden(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("searching for the goldmane Service: %w", err)
	}
	for i := range list.Items {
		if list.Items[i].Name == goldmaneService && servesGoldmanePort(&list.Items[i]) {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

func servesGoldmanePort(svc *corev1.Service) bool {
	for _, p := range svc.Spec.Ports {
		if p.Port == goldmanePort {
			return true
		}
	}
	return false
}

func readyPod(pods []corev1.Pod) *corev1.Pod {
	for i := range pods {
		if pods[i].Status.Phase != corev1.PodRunning || pods[i].DeletionTimestamp != nil {
			continue
		}
		for _, cond := range pods[i].Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				return &pods[i]
			}
		}
	}
	return nil
}

func goldmaneContainer(pod *corev1.Pod) corev1.Container {
	for _, container := range pod.Spec.Containers {
		if container.Name == "goldmane" {
			return container
		}
	}
	return pod.Spec.Containers[0]
}

// goldmaneTargetPort is the pod port behind the Service's 7443, which a
// port-forward dials since it bypasses the Service.
func goldmaneTargetPort(svc *corev1.Service, pod *corev1.Pod) int {
	for _, p := range svc.Spec.Ports {
		if p.Port != goldmanePort {
			continue
		}
		if p.TargetPort.IntValue() > 0 {
			return p.TargetPort.IntValue()
		}
		for _, container := range pod.Spec.Containers {
			for _, cp := range container.Ports {
				if p.TargetPort.StrVal != "" && cp.Name == p.TargetPort.StrVal {
					return int(cp.ContainerPort)
				}
			}
		}
	}
	return goldmanePort
}

// imageTag returns the tag of an image reference, ignoring any digest.
func imageTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[i+1:]
	}
	return ""
}

// loadClientTLS builds the mTLS client config from Calico Whisker's client
// certificate and CA bundle. It runs on every connect, so a certificate the
// operator renewed is picked up without restarting Radar. Its errors are
// written for the user.
func (c *CalicoSource) loadClientTLS(ctx context.Context, namespace string) (*tls.Config, error) {
	if k8s.ForceDisableSecretCollection {
		return nil, fmt.Errorf("Radar can't load Calico Whisker's client certificate from Secret %s/%s, so it can't connect to Calico Goldmane. %s.", namespace, whiskerClientSecret, k8s.SecretCollectionDisabledMessage)
	}
	secret, err := c.k8sClient.CoreV1().Secrets(namespace).Get(ctx, whiskerClientSecret, metav1.GetOptions{})
	if err != nil {
		return nil, whiskerReadError(err, "Secret", namespace, whiskerClientSecret)
	}
	bundle, err := c.k8sClient.CoreV1().ConfigMaps(namespace).Get(ctx, whiskerCABundle, metav1.GetOptions{})
	if err != nil {
		return nil, whiskerReadError(err, "ConfigMap", namespace, whiskerCABundle)
	}
	cert, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
	if err != nil {
		return nil, fmt.Errorf("Calico Whisker's certificate in Secret %s/%s can't be used: %v. The Tigera operator manages it; check that the operator is running.", namespace, whiskerClientSecret, err)
	}
	if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil && time.Now().After(leaf.NotAfter) {
		return nil, fmt.Errorf("Calico Whisker's certificate in Secret %s/%s expired on %s. The Tigera operator renews it; check that the operator is running.", namespace, whiskerClientSecret, leaf.NotAfter.UTC().Format(time.DateOnly))
	}
	pem := bundle.Data["tigera-ca-bundle.crt"]
	if pem == "" {
		pem = bundle.Data["ca-bundle.crt"]
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(pem)) {
		return nil, fmt.Errorf("ConfigMap %s/%s holds no CA certificate Radar can use to verify Calico Goldmane. The Tigera operator manages it; check that the operator is running.", namespace, whiskerCABundle)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ServerName:   fmt.Sprintf("%s.%s.svc", goldmaneService, namespace),
		MinVersion:   tls.VersionTLS12,
	}, nil
}

func whiskerReadError(err error, kind, namespace, name string) error {
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w, so %s %s/%s is missing. Turn on Whisker: the steps are below", errWhiskerMissing, kind, namespace, name)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("Radar can't read %s %s/%s, which it needs to connect to Calico Goldmane. Give Radar get access to it (in the Helm chart, keep rbac.traffic on; under rbac.secretAccess=manual, grant it outside the chart).", kind, namespace, name)
	}
	return fmt.Errorf("reading %s %s/%s: %v", kind, namespace, name, err)
}

// Connect dials Goldmane: the Service directly when Radar runs in the
// cluster, with a port-forward as the fallback, and a port-forward only when
// Radar runs outside it, where a ClusterIP is usually unroutable.
func (c *CalicoSource) Connect(ctx context.Context, contextName string) (*portforward.ConnectionInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return &portforward.ConnectionInfo{Error: "traffic source closed (context switched)"}, nil
	}
	if c.forwards.Closed() {
		return nil, portforward.ErrClosed
	}
	if c.client != nil && c.currentContext == contextName && (c.forward == nil || c.forward.Alive()) {
		if err := c.pingLocked(ctx); err == nil {
			return c.connectionInfoLocked(), nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	c.closeConnectionLocked()
	c.currentContext = contextName
	if c.namespace == "" {
		return &portforward.ConnectionInfo{Error: "Calico Goldmane has not been detected in this cluster."}, nil
	}

	creds := insecure.NewCredentials()
	if c.mtls {
		cfg, err := c.loadClientTLS(ctx, c.namespace)
		if err != nil {
			return &portforward.ConnectionInfo{Error: err.Error()}, nil
		}
		creds = credentials.NewTLS(cfg)
	}

	var directErr error
	if c.inCluster && c.clusterIP != "" && c.clusterIP != corev1.ClusterIPNone {
		addr := net.JoinHostPort(c.clusterIP, fmt.Sprint(goldmanePort))
		if directErr = c.dialLocked(ctx, addr, creds); directErr == nil {
			log.Printf("[calico] Connected to Goldmane directly at %s", addr)
			return c.connectionInfoLocked(), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	forward, err := c.forwards.Start(ctx, portforward.OwnerTraffic, c.namespace, goldmaneService, c.targetPort)
	if err == nil && c.handles != nil {
		err = c.handles.Track(forward)
	}
	if err != nil {
		if portforward.IsMemberClosed(ctx, err) {
			return nil, err
		}
		forward.Stop()
		return &portforward.ConnectionInfo{Namespace: c.namespace, ServiceName: goldmaneService, Error: calicoConnectError(directErr, err)}, nil
	}
	if err := c.dialLocked(ctx, fmt.Sprintf("localhost:%d", forward.Info().LocalPort), creds); err != nil {
		forward.Stop()
		return &portforward.ConnectionInfo{Namespace: c.namespace, ServiceName: goldmaneService, Error: calicoConnectError(directErr, err)}, nil
	}
	c.forward = forward
	log.Printf("[calico] Connected to Goldmane via port-forward at %s", c.addr)
	return c.connectionInfoLocked(), nil
}

func calicoConnectError(directErr, forwardErr error) string {
	if directErr != nil {
		return fmt.Sprintf("Radar can't connect to Calico Goldmane. Direct connection: %v. Port-forward: %v.", directErr, forwardErr)
	}
	if errors.Is(forwardErr, portforward.ErrAutoDisabled) {
		return "Radar can't reach Calico Goldmane from this machine, and automatic port-forwarding is turned off."
	}
	return fmt.Sprintf("Radar can't connect to Calico Goldmane through a port-forward: %v", forwardErr)
}

// dialLocked opens a gRPC connection and keeps it only if Goldmane answers.
func (c *CalicoSource) dialLocked(ctx context.Context, addr string, creds credentials.TransportCredentials) error {
	conn, err := dialRelay(addr, creds)
	if err != nil {
		return err
	}
	c.conn, c.client, c.addr = conn, goldmanepb.NewFlowsClient(conn), addr
	if err := c.pingLocked(ctx); err != nil {
		c.closeConnectionLocked()
		return err
	}
	return nil
}

func (c *CalicoSource) pingLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, calicoPingTimeout)
	defer cancel()
	_, err := c.client.List(ctx, &goldmanepb.FlowListRequest{PageSize: 1})
	return err
}

func (c *CalicoSource) connectionInfoLocked() *portforward.ConnectionInfo {
	info := &portforward.ConnectionInfo{
		Connected:   true,
		Address:     c.addr,
		Namespace:   c.namespace,
		ServiceName: goldmaneService,
		ContextName: c.currentContext,
	}
	if c.forward != nil {
		info.LocalPort = c.forward.Info().LocalPort
	}
	return info
}

// ConnectionInfo implements ConnectionReporter.
func (c *CalicoSource) ConnectionInfo() *portforward.ConnectionInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client == nil || (c.forward != nil && !c.forward.Alive()) {
		return &portforward.ConnectionInfo{}
	}
	return c.connectionInfoLocked()
}

func (c *CalicoSource) closeConnectionLocked() {
	c.forward.Stop()
	c.forward = nil
	if c.conn != nil {
		c.conn.Close()
	}
	c.conn, c.client, c.addr = nil, nil, ""
}

func (c *CalicoSource) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeConnectionLocked()
	c.currentContext = ""
	c.namespace = ""
	c.closed = true
	return nil
}

// GetFlows reads one fixed window from Goldmane. It does not filter by
// namespace: Goldmane's namespace filters must match both ends, and Radar
// shows a flow when either end is visible, which the server checks for every
// source.
func (c *CalicoSource) GetFlows(ctx context.Context, opts FlowOptions) (*FlowsResponse, error) {
	c.mu.Lock()
	client, contextName := c.client, c.currentContext
	c.mu.Unlock()
	// A reconnect that failed, say while a restarted Goldmane was still
	// starting, leaves no client; retry on a later read instead of waiting
	// for someone to connect again (unless the caller asked for no reconnect).
	if client == nil && contextName != "" && !opts.NoReconnect {
		client = c.reconnect(ctx, contextName)
	}
	response := &FlowsResponse{Source: "calico", Timestamp: time.Now(), Flows: []Flow{}}
	if client == nil {
		response.Warning = "Not connected to Calico Goldmane yet."
		response.WarningKind = WarningTransient
		return response, nil
	}

	since := opts.Since
	if since <= 0 {
		since = DefaultFlowOptions().Since
	}
	end := time.Now()
	start := end.Add(-since)

	records, incomplete, err := listGoldmaneFlows(ctx, client, start, end)
	if err != nil && ctx.Err() == nil && !opts.NoReconnect {
		// A rotated certificate or a restarted Goldmane fails every call on
		// the old connection; reconnecting reloads both.
		log.Printf("[calico] Listing flows failed, reconnecting: %v", err)
		if client := c.reconnect(ctx, contextName); client != nil {
			records, incomplete, err = listGoldmaneFlows(ctx, client, start, end)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		response.Warning = fmt.Sprintf("Couldn't read flows from Calico Goldmane: %v", err)
		response.WarningKind = WarningTransient
		return response, nil
	}
	response.Flows = c.convertGoldmaneFlows(records)
	if incomplete != "" {
		response.Warning = incomplete
		response.WarningKind = WarningIncomplete
	}
	// Both problems are fixed by running the GKE setup again; the version
	// mismatch comes first, since with an empty map it is the likely reason.
	var setup []string
	if mismatch := c.versionMismatchSentence(ctx); mismatch != "" {
		setup = append(setup, mismatch)
	}
	if len(records) == 0 && c.felixNotSending(ctx) {
		setup = append(setup, "Calico isn't sending flows to Goldmane, so there is no traffic to show.")
	}
	if len(setup) > 0 {
		response.Warning = strings.TrimSpace(strings.Join(setup, " ") + " Radar's GKE setup needs to run again. " + response.Warning)
		response.WarningKind = WarningSetup
		response.WarningDocsURL = calicoGKESetupAgainDocsURL
	}
	return response, nil
}

var felixConfigurations = schema.GroupVersionResource{Group: "crd.projectcalico.org", Version: "v1", Resource: "felixconfigurations"}

// felixNotSending reports whether Calico is not set up to send flows to the
// Goldmane Radar found. Only a plaintext Goldmane, the one Radar's GKE
// manifest runs, is set up by hand: its FelixConfiguration must point at the
// goldmane Service, and a GKE change or a failed setup Job can leave it not
// doing so. When the configuration can't be read, Radar can't tell and says
// nothing.
func (c *CalicoSource) felixNotSending(ctx context.Context) bool {
	c.mu.Lock()
	mtls, clusterIP := c.mtls, c.clusterIP
	c.mu.Unlock()
	if mtls || c.dynamic == nil || clusterIP == "" || clusterIP == corev1.ClusterIPNone {
		return false
	}
	felix, err := c.dynamic.Resource(felixConfigurations).Get(ctx, "default", metav1.GetOptions{})
	if err != nil {
		return false
	}
	server, _, _ := unstructured.NestedString(felix.Object, "spec", "flowLogsGoldmaneServer")
	return server != net.JoinHostPort(clusterIP, fmt.Sprint(goldmanePort))
}

// versionMismatchSentence says when the Goldmane of Radar's GKE manifest (the
// only plaintext one) runs a different Calico release than calico-node, which
// happens when GKE upgrades Calico after the setup ran. It reads both
// versions afresh, at most once a minute, so it clears once fixed.
func (c *CalicoSource) versionMismatchSentence(ctx context.Context) string {
	c.mu.Lock()
	mtls, namespace := c.mtls, c.namespace
	if time.Since(c.versionCheckedAt) < time.Minute {
		defer c.mu.Unlock()
		return c.versionMismatch
	}
	c.mu.Unlock()
	sentence := ""
	if !mtls && namespace != "" {
		goldmane := c.goldmaneVersion(ctx, namespace)
		if node := calicoNodeTag(ctx, c.k8sClient); goldmane != "" && node != "" && !sameCalicoMinor(goldmane, node) {
			sentence = fmt.Sprintf("Goldmane %s is from a different Calico release than calico-node (%s).", goldmane, node)
		}
	}
	c.mu.Lock()
	c.versionMismatch, c.versionCheckedAt = sentence, time.Now()
	c.mu.Unlock()
	return sentence
}

// goldmaneVersion is the image tag of a ready Goldmane pod behind the
// goldmane Service, or "" when Radar can't tell.
func (c *CalicoSource) goldmaneVersion(ctx context.Context, namespace string) string {
	svc, err := c.k8sClient.CoreV1().Services(namespace).Get(ctx, goldmaneService, metav1.GetOptions{})
	if err != nil || len(svc.Spec.Selector) == 0 {
		return ""
	}
	pods, err := c.k8sClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
	})
	if err != nil {
		return ""
	}
	pod := readyPod(pods.Items)
	if pod == nil {
		return ""
	}
	return imageTag(goldmaneContainer(pod).Image)
}

// listGoldmaneFlows reads every page of the window. Goldmane's pages move
// when flows arrive or expire between requests, so records are deduplicated
// and a moved page set is reported, since a record may have been skipped.
// reconnect connects again unless an attempt was made in the last
// calicoRetryInterval, and returns the new client, or nil when there is none:
// the attempt failed, was skipped, or a context switch closed the source.
func (c *CalicoSource) reconnect(ctx context.Context, contextName string) goldmanepb.FlowsClient {
	c.mu.Lock()
	if time.Now().Before(c.retryAfter) {
		c.mu.Unlock()
		return nil
	}
	c.retryAfter = time.Now().Add(calicoRetryInterval)
	c.mu.Unlock()
	if info, err := c.Connect(ctx, contextName); err != nil || !info.Connected {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

func listGoldmaneFlows(ctx context.Context, client goldmanepb.FlowsClient, start, end time.Time) ([]*goldmanepb.Flow, string, error) {
	seen := map[string]bool{}
	var records []*goldmanepb.Flow
	var total int64 = -1
	shifted := false
	for page := int64(0); ; page++ {
		resp, err := client.List(ctx, &goldmanepb.FlowListRequest{
			StartTimeGte: start.Unix(),
			StartTimeLt:  end.Unix(),
			Page:         page,
			PageSize:     calicoPageSize,
		})
		if err != nil {
			return nil, "", err
		}
		meta := resp.GetMeta()
		if total >= 0 && meta.GetTotalResults() != total {
			shifted = true
		}
		total = meta.GetTotalResults()
		for _, result := range resp.GetFlows() {
			flow := result.GetFlow()
			if flow == nil || flow.GetKey() == nil {
				continue
			}
			key, err := proto.MarshalOptions{Deterministic: true}.Marshal(flow.GetKey())
			if err != nil {
				return nil, "", err
			}
			id := fmt.Sprintf("%s\x00%d", key, flow.GetStartTime())
			if seen[id] {
				shifted = true
				continue
			}
			seen[id] = true
			records = append(records, flow)
			if len(records) >= calicoMaxRecords {
				return records, fmt.Sprintf("Calico reported more than %d flow records for this time range. Radar read the first %d, so the map may be missing some connections. A shorter time range reads fewer.", calicoMaxRecords, calicoMaxRecords), nil
			}
		}
		if page+1 >= meta.GetTotalPages() || len(resp.GetFlows()) == 0 {
			break
		}
	}
	if shifted {
		return records, "Calico's flow list changed while Radar was reading it, so the map may be missing some connections. The next refresh reads it again.", nil
	}
	return records, "", nil
}

// calicoGroup is one connection as Radar draws it. Goldmane reports a
// connection from each end (reporter Src and Dst) with its own action and
// policy trace; action and Service stay in the key so a mixed allow/deny and
// two Services in front of the same pods stay apart.
type calicoGroup struct {
	srcType, srcNamespace, srcName       string
	dstType, dstNamespace, dstName       string
	port                                 int64
	proto, serviceNamespace, serviceName string
	action                               goldmanepb.Action
}

func (g calicoGroup) withoutService(action goldmanepb.Action) calicoGroup {
	g.serviceNamespace, g.serviceName, g.action = "", "", action
	return g
}

type calicoTotals struct {
	src, dst            calicoCounters
	hasSrc              bool
	lastSeen            int64
	allowed, denied     []PolicyRef
	seenAllow, seenDeny map[PolicyRef]bool
}

type calicoCounters struct{ bytesIn, bytesOut, connections int64 }

func (c *CalicoSource) convertGoldmaneFlows(records []*goldmanepb.Flow) []Flow {
	groups := map[calicoGroup]*calicoTotals{}
	var order []calicoGroup
	for _, f := range records {
		k := f.GetKey()
		g := calicoGroup{
			srcType: k.GetSourceType().String(), srcNamespace: calicoValue(k.GetSourceNamespace()), srcName: k.GetSourceName(),
			dstType: k.GetDestType().String(), dstNamespace: calicoValue(k.GetDestNamespace()), dstName: k.GetDestName(),
			port: k.GetDestPort(), proto: strings.ToLower(k.GetProto()),
			serviceNamespace: calicoValue(k.GetDestServiceNamespace()), serviceName: calicoValue(k.GetDestServiceName()),
			action: k.GetAction(),
		}
		t := groups[g]
		if t == nil {
			t = &calicoTotals{seenAllow: map[PolicyRef]bool{}, seenDeny: map[PolicyRef]bool{}}
			groups[g] = t
			order = append(order, g)
		}
		counters := &t.dst
		if k.GetReporter() == goldmanepb.Reporter_Src {
			counters, t.hasSrc = &t.src, true
		}
		counters.bytesIn += f.GetBytesIn()
		counters.bytesOut += f.GetBytesOut()
		counters.connections += f.GetNumConnectionsStarted()
		t.lastSeen = max(t.lastSeen, f.GetEndTime())
		for _, hit := range k.GetPolicies().GetEnforcedPolicies() {
			ref, action, ok := calicoPolicyRef(hit)
			switch {
			case !ok:
			case action == goldmanepb.Action_Allow && !t.seenAllow[ref]:
				t.seenAllow[ref] = true
				t.allowed = append(t.allowed, ref)
			case action == goldmanepb.Action_Deny && !t.seenDeny[ref]:
				t.seenDeny[ref] = true
				t.denied = append(t.denied, ref)
			}
		}
	}

	// A source's egress policy can allow a connection that the destination's
	// ingress policy then denies; the source still reports it as allowed.
	// Those connections, and the bytes the destination received of them,
	// belong to the drop, so they leave the allowed record. A destination
	// reached from another node often reports no Service: a deny with its
	// Service is matched to that Service first, one without to any Service of
	// the pair, taking attempts that got nothing back first. A destination's
	// own record of an allowed connection the source also reported is the
	// same traffic counted again, so only its policies are kept.
	type deniedAtDst struct{ connections, bytes int64 }
	denied := map[calicoGroup]*deniedAtDst{}
	firstSrc := map[calicoGroup]calicoGroup{}
	for _, g := range order {
		t := groups[g]
		pair := g.withoutService(g.action)
		if _, ok := firstSrc[pair]; t.hasSrc && !ok {
			firstSrc[pair] = g
		}
		if g.action == goldmanepb.Action_Deny && t.dst.connections > 0 {
			key := g
			key.action = goldmanepb.Action_Allow
			if g.serviceName == "" {
				key = g.withoutService(goldmanepb.Action_Allow)
			}
			if denied[key] == nil {
				denied[key] = &deniedAtDst{}
			}
			denied[key].connections += t.dst.connections
			denied[key].bytes += t.dst.bytesIn
		}
	}

	duplicate := map[calicoGroup]bool{}
	for _, g := range order {
		t := groups[g]
		src, ok := firstSrc[g.withoutService(g.action)]
		if t.hasSrc || g.action != goldmanepb.Action_Allow || !ok {
			continue
		}
		duplicate[g] = true
		into := groups[src]
		for _, ref := range t.allowed {
			if !into.seenAllow[ref] {
				into.seenAllow[ref] = true
				into.allowed = append(into.allowed, ref)
			}
		}
	}

	var allowedAtSrc []calicoGroup
	started := map[calicoGroup]int64{}
	for _, g := range order {
		if t := groups[g]; t.hasSrc && g.action == goldmanepb.Action_Allow && t.src.connections > 0 {
			allowedAtSrc = append(allowedAtSrc, g)
			started[g] = t.src.connections
		}
	}
	slices.SortStableFunc(allowedAtSrc, func(a, b calicoGroup) int {
		return cmp.Compare(min(groups[a].src.bytesIn, 1), min(groups[b].src.bytesIn, 1))
	})
	for _, exact := range []bool{true, false} {
		for _, g := range allowedAtSrc {
			key := g
			if !exact {
				key = g.withoutService(goldmanepb.Action_Allow)
			} else if g.serviceName == "" {
				// Without a Service the exact key is the fallback key; leave
				// it to the fallback pass, where unanswered attempts go first.
				continue
			}
			d, t := denied[key], groups[g]
			if d == nil || d.connections == 0 || t.src.connections == 0 {
				continue
			}
			taken := min(d.connections, t.src.connections)
			// Rounded up, so bytes too few to split across the taken
			// connections still leave the allowed side rather than show on both.
			takenBytes := min(d.bytes, (d.bytes*taken+d.connections-1)/d.connections)
			d.connections -= taken
			d.bytes -= takenBytes
			t.src.connections -= taken
			t.src.bytesOut = max(0, t.src.bytesOut-takenBytes)
		}
	}

	resolve := c.workloadResolver()
	flows := make([]Flow, 0, len(order))
	for _, g := range order {
		t := groups[g]
		if duplicate[g] {
			continue
		}
		// Every connection this source started was denied downstream and
		// nothing came back: none of it got through. (Calico still counts a
		// denied attempt as open while its SYN is unanswered, so the open
		// count can't tell.)
		if started[g] > 0 && t.src.connections == 0 && t.src.bytesIn == 0 {
			continue
		}
		flow := Flow{
			Source:           resolve(g.srcType, g.srcNamespace, g.srcName),
			Destination:      resolve(g.dstType, g.dstNamespace, g.dstName),
			Protocol:         g.proto,
			Port:             int(g.port),
			DestService:      g.serviceName,
			LastSeen:         time.Unix(t.lastSeen, 0),
			TrafficDirection: "ingress",
			// A destination's reporter counts bytes_in as what it received.
			BytesSent:   t.dst.bytesIn,
			BytesRecv:   t.dst.bytesOut,
			Connections: t.dst.connections,
		}
		// The source's own count is what it sent, and exists whenever the
		// source runs under Calico; the destination's stands in only for a
		// source outside it, such as the internet or a node.
		if t.hasSrc {
			flow.TrafficDirection = "egress"
			flow.BytesSent, flow.BytesRecv, flow.Connections = t.src.bytesOut, t.src.bytesIn, t.src.connections
			// Denied at the source and at the destination are different
			// attempts: the ones the destination saw got past the source.
			if g.action == goldmanepb.Action_Deny {
				flow.Connections += t.dst.connections
				flow.BytesSent += t.dst.bytesIn
				flow.BytesRecv += t.dst.bytesOut
			}
		}
		switch g.action {
		case goldmanepb.Action_Allow:
			flow.Verdict = "forwarded"
		case goldmanepb.Action_Deny:
			flow.Verdict = "dropped"
		}
		if len(t.allowed) > 0 || len(t.denied) > 0 {
			flow.PolicyVerdict = &PolicyVerdict{AllowedBy: t.allowed, DeniedBy: t.denied}
		}
		flows = append(flows, flow)
	}
	return flows
}

// calicoValue maps Goldmane's "-" placeholder for an empty field to "".
func calicoValue(v string) string {
	if v == "-" {
		return ""
	}
	return v
}

// calicoPolicyRef names the policy behind an enforced hit. Profiles (a
// namespace's or ServiceAccount's defaults) and Pass actions decide nothing a
// reader can open, so they are skipped. An end-of-tier deny names the policy
// that pulled the flow into the tier, marked as the tier's default deny.
func calicoPolicyRef(hit *goldmanepb.PolicyHit) (PolicyRef, goldmanepb.Action, bool) {
	action := hit.GetAction()
	tierDefault := false
	if hit.GetKind() == goldmanepb.PolicyKind_EndOfTier {
		hit, tierDefault = hit.GetTrigger(), true
	}
	if hit == nil || hit.GetName() == "" {
		return PolicyRef{}, action, false
	}
	ref := PolicyRef{Namespace: hit.GetNamespace(), Name: hit.GetName(), TierDefault: tierDefault}
	switch hit.GetKind() {
	case goldmanepb.PolicyKind_CalicoNetworkPolicy:
		ref.Group, ref.Kind = PolicyGroupCalico, "NetworkPolicy"
	case goldmanepb.PolicyKind_GlobalNetworkPolicy:
		ref.Group, ref.Kind = PolicyGroupCalico, "GlobalNetworkPolicy"
	case goldmanepb.PolicyKind_NetworkPolicy:
		ref.Kind = "NetworkPolicy"
	case goldmanepb.PolicyKind_AdminNetworkPolicy:
		ref.Group, ref.Kind = PolicyGroupAdminNetworkPolicy, "AdminNetworkPolicy"
	case goldmanepb.PolicyKind_BaselineAdminNetworkPolicy:
		ref.Group, ref.Kind = PolicyGroupAdminNetworkPolicy, "BaselineAdminNetworkPolicy"
	default:
		return PolicyRef{}, action, false
	}
	return ref, action, true
}

// workloadResolver turns a Goldmane endpoint into a Radar endpoint, resolving
// each aggregated pod name once per call.
func (c *CalicoSource) workloadResolver() func(endpointType, namespace, name string) Endpoint {
	type workload struct {
		kind, name string
		ok         bool
	}
	memo := map[string]workload{}
	return func(endpointType, namespace, name string) Endpoint {
		switch endpointType {
		case goldmanepb.EndpointType_Network.String():
			if name == "pub" {
				return Endpoint{Kind: EndpointKindExternal, Name: "Public network", Network: EndpointNetworkPublic}
			}
			return Endpoint{Kind: EndpointKindExternal, Name: "Private network", Network: EndpointNetworkPrivate}
		case goldmanepb.EndpointType_NetworkSet.String():
			// A NetworkSet is a range the cluster's owner named, so it is not
			// folded into the internet with unnamed public addresses.
			return Endpoint{Kind: EndpointKindExternal, Name: name, Network: EndpointNetworkPrivate}
		case goldmanepb.EndpointType_HostEndpoint.String():
			return Endpoint{Kind: EndpointKindHost, Name: name}
		}
		// Felix names a pod with a generateName by that prefix plus "*", which
		// stands for every pod sharing it; any other pod by its own name.
		prefix, aggregated := strings.CutSuffix(name, "*")
		if !aggregated {
			return Endpoint{Kind: EndpointKindPod, Namespace: namespace, Name: name}
		}
		key := namespace + "/" + prefix
		w, seen := memo[key]
		if !seen && c.workloadFor != nil {
			w.kind, w.name, w.ok = c.workloadFor(namespace, prefix)
			memo[key] = w
		}
		if !w.ok {
			return Endpoint{Kind: EndpointKindUnknown, Namespace: namespace, Name: name}
		}
		return Endpoint{Kind: EndpointKindWorkload, Namespace: namespace, Name: w.name, Workload: w.name, WorkloadKind: w.kind}
	}
}

// cachedCalicoWorkload finds the workload behind a pod generateName in Radar's
// cache: through a live pod with that generateName, or, once its pods are
// gone, through the object that names its pods that way. A ReplicaSet,
// StatefulSet, DaemonSet or Job gives its pods its own name plus "-".
func cachedCalicoWorkload(cache *k8s.ResourceCache, namespace, generateName string) (string, string, bool) {
	if cache == nil {
		return "", "", false
	}
	if lister := cache.Pods(); lister != nil {
		if pods, err := lister.Pods(namespace).List(labels.Everything()); err == nil {
			for _, pod := range pods {
				if pod.GenerateName != generateName {
					continue
				}
				if top := k8s.TopOwnerForPod(cache, pod); top != nil && top.Kind != "Node" {
					return top.Kind, top.Name, true
				}
			}
		}
	}
	name, ok := strings.CutSuffix(generateName, "-")
	if !ok || name == "" {
		return "", "", false
	}
	for _, kind := range []string{"ReplicaSet", "StatefulSet", "DaemonSet", "Job"} {
		if top, ok := k8s.CachedWorkloadTopOwner(cache, kind, namespace, name); ok {
			return top.Kind, top.Name, true
		}
	}
	return "", "", false
}

// StreamFlows polls Goldmane, the way Caretta's source does.
func (c *CalicoSource) StreamFlows(ctx context.Context, opts FlowOptions) (<-chan Flow, error) {
	flowCh := make(chan Flow, 100)
	go func() {
		defer close(flowCh)
		ticker := time.NewTicker(calicoPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				response, err := c.GetFlows(ctx, opts)
				if err != nil {
					continue
				}
				for _, flow := range response.Flows {
					select {
					case flowCh <- flow:
					case <-ctx.Done():
						return
					default:
					}
				}
			}
		}
	}()
	return flowCh, nil
}

const (
	calicoDocsURL        = "https://github.com/skyhook-io/radar/blob/main/docs/traffic-calico.md"
	calicoGKEManifestURL = "https://raw.githubusercontent.com/skyhook-io/radar/main/deploy/calico-goldmane/gke.yaml"
	// calicoGKESetupAgainDocsURL is the docs section with the commands that
	// run the GKE setup again.
	calicoGKESetupAgainDocsURL = calicoDocsURL + "#run-the-setup-again"
	goldmaneEnableCommand      = `kubectl apply -f - <<EOF
apiVersion: operator.tigera.io/v1
kind: Goldmane
metadata:
  name: default
---
apiVersion: operator.tigera.io/v1
kind: Whisker
metadata:
  name: default
EOF`
)

// calicoInstall is what the recommendation needs to know about Calico.
type calicoInstall struct {
	// operator is set when the Tigera operator manages Calico, which turns
	// Goldmane on through a custom resource.
	operator bool
	// goldmane is set when calico-node is 3.30 or later, the first release
	// whose Felix sends flows to Goldmane.
	goldmane bool
}

func (m *Manager) detectCalicoInstall(ctx context.Context) calicoInstall {
	var install calicoInstall
	install.goldmane = calicoAtLeast330(calicoNodeTag(ctx, m.k8sClient))
	_, err := m.k8sClient.AppsV1().Deployments("tigera-operator").Get(ctx, "tigera-operator", metav1.GetOptions{})
	install.operator = err == nil
	return install
}

// calicoNodeTag is the image tag of the calico-node DaemonSet, in
// calico-system (operator installs) or kube-system (GKE), or "" when Radar
// can't read one.
func calicoNodeTag(ctx context.Context, client kubernetes.Interface) string {
	for _, ns := range []string{"calico-system", "kube-system"} {
		ds, err := client.AppsV1().DaemonSets(ns).Get(ctx, "calico-node", metav1.GetOptions{})
		if err != nil {
			continue
		}
		for _, container := range ds.Spec.Template.Spec.Containers {
			if container.Name == "calico-node" {
				return imageTag(container.Image)
			}
		}
		return ""
	}
	return ""
}

// calicoMinor reads the release of a Calico tag such as v3.30.4 or
// v3.30.4-gke.4.
func calicoMinor(tag string) (major, minor int, ok bool) {
	if _, err := fmt.Sscanf(strings.TrimPrefix(tag, "v"), "%d.%d", &major, &minor); err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func calicoAtLeast330(tag string) bool {
	major, minor, ok := calicoMinor(tag)
	return ok && (major > 3 || major == 3 && minor >= 30)
}

// sameCalicoMinor reports whether two tags are the same Calico release, or
// whether either can't be read, in which case there is nothing to say.
func sameCalicoMinor(a, b string) bool {
	aMajor, aMinor, aOK := calicoMinor(a)
	bMajor, bMinor, bOK := calicoMinor(b)
	return !aOK || !bOK || aMajor == bMajor && aMinor == bMinor
}

func (i calicoInstall) recommendation(platform string) *Recommendation {
	switch {
	case !i.goldmane:
		return nil
	case i.operator:
		return &Recommendation{
			Name:           "calico",
			Reason:         "Your Calico can report traffic through its Goldmane flow service, which is turned off. Turn on Goldmane and Whisker, then open this view again.",
			InstallCommand: goldmaneEnableCommand,
			DocsURL:        calicoDocsURL,
		}
	case platform == "gke":
		return &Recommendation{
			Name:           "calico",
			Reason:         "GKE's Calico can report traffic, but GKE doesn't run Calico's Goldmane flow service. Radar's manifest adds it without TLS: any pod in the cluster can then read the flow data and send fake flows. Read the docs before applying it.",
			InstallCommand: "kubectl apply -f " + calicoGKEManifestURL,
			DocsURL:        calicoDocsURL + "#calico-on-gke",
		}
	}
	return nil
}
