package cloud

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/skyhook-io/radar/internal/clusterid"
)

// DiscoverAPIServerURL reads `kube-public/cluster-info` and returns the
// external API server URL the cluster advertises to clients. The hub
// stores this so the fleet GitOps view can correlate Argo CD's
// `destination.server` references against the hub's connected clusters.
//
// Returns "" (not an error) when:
//   - the ConfigMap doesn't exist (typical on managed K8s services —
//     EKS, GKE, AKS don't run the kubeadm bootstrap step that creates it)
//   - RBAC denies the read (cluster-info is system:unauthenticated-readable
//     by convention but some hardened deployments lock it down)
//   - the embedded kubeconfig has no clusters or no server URL
//
// All of the empty-string cases are fine: the hub falls back to name-based
// correlation. A non-empty URL just gives correlation a stronger signal.
//
// Practical reach: since EKS/GKE/AKS omit cluster-info, URL correlation
// is dormant on the cloud-K8s majority and only fires for kubeadm-style
// installs (kind, k3d, on-prem, kubeadm). Closing this gap is a chart-
// level escape hatch (helm value -> RADAR_API_SERVER_URL env var fed in
// at install time from the operator's kubeconfig), not an in-cluster
// discovery problem — pods can't see the external API server URL
// without external input. Tracked as a follow-up; not blocking.
//
// Caller should pass a short timeout via ctx — a single ConfigMap GET
// should resolve in well under a second.
func DiscoverAPIServerURL(ctx context.Context, client kubernetes.Interface) string {
	// The agent connect path is best-effort for this field: a transient
	// read error is as silent as a missing ConfigMap.
	u, _ := LookupAPIServerURL(ctx, client)
	return u
}

// DiscoverClusterCAFingerprints uses the CA configured for the active
// Kubernetes connection. In-cluster config sets CAFile to the mounted
// ServiceAccount ca.crt, while kubeconfig supplies inline CAData or a CAFile.
// Unlike the API server URL, this works on managed clusters that omit
// cluster-info.
func DiscoverClusterCAFingerprints(config *rest.Config) []string {
	if config == nil || config.Insecure {
		return nil
	}
	if len(config.CAData) != 0 {
		return clusterid.CAFingerprints(config.CAData)
	}
	if config.CAFile == "" {
		return nil
	}
	bundle, err := readCAFile(config.CAFile)
	if err != nil {
		return nil
	}
	return clusterid.CAFingerprints(bundle)
}

// maxCAFileBytes is far above any real CA bundle; it only bounds a bad path.
const maxCAFileBytes = 1 << 20

// readCAFile runs on every tunnel dial, so a path that is not a regular file
// (a FIFO would block the open) or is implausibly large reports nothing rather
// than stalling or bloating the handshake.
func readCAFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCAFileBytes {
		return nil, fmt.Errorf("CA file %s is not a regular file under %d bytes", path, maxCAFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxCAFileBytes))
}

// LookupAPIServerURL is DiscoverAPIServerURL, except that a read that failed
// for another reason than the ConfigMap being absent or forbidden returns an
// error instead of "". An enrolling Radar names the cluster from this URL, and
// a name built while the API server was briefly unreachable would rename the
// cluster in the Hub.
func LookupAPIServerURL(ctx context.Context, client kubernetes.Interface) (string, error) {
	if client == nil {
		return "", nil
	}
	cm, err := client.CoreV1().ConfigMaps("kube-public").Get(ctx, "cluster-info", metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read kube-public/cluster-info: %w", err)
	}
	kubeconfig, ok := cm.Data["kubeconfig"]
	if !ok || kubeconfig == "" {
		return "", nil
	}
	// clientcmd.Load parses the embedded kubeconfig YAML; we want the
	// canonical external API server URL that kubeadm writes for THIS
	// cluster (the one the agent is running in).
	cfg, err := clientcmd.Load([]byte(kubeconfig))
	if err != nil {
		return "", nil
	}
	// Prefer the cluster CurrentContext points at — for kubeadm-generated
	// cluster-info, CurrentContext is set and resolves unambiguously. If
	// that path doesn't yield a valid URL, fall back to picking from the
	// remaining clusters in sorted-key order (rare: federated kubeadm
	// configs with multiple cluster entries). Iterating cfg.Clusters
	// directly was non-deterministic — different invocations could return
	// different URLs on a multi-cluster kubeconfig, flaking hub correlation.
	if cfg.CurrentContext != "" {
		if kubeCtx := cfg.Contexts[cfg.CurrentContext]; kubeCtx != nil && kubeCtx.Cluster != "" {
			if cluster := cfg.Clusters[kubeCtx.Cluster]; cluster != nil {
				if u := validClusterServer(cluster.Server); u != "" {
					return u, nil
				}
			}
		}
	}
	keys := make([]string, 0, len(cfg.Clusters))
	for k := range cfg.Clusters {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cluster := cfg.Clusters[k]
		if cluster == nil {
			continue
		}
		if u := validClusterServer(cluster.Server); u != "" {
			return u, nil
		}
	}
	return "", nil
}

// validClusterServer returns the trimmed server URL when it has an
// http(s) scheme, else empty. Keeps the wire clean — the hub validates
// again, but pruning garbage here avoids sending obvious junk.
func validClusterServer(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return ""
	}
	return s
}

// validateAPIServerURL is a defensive header-value check. We send what
// DiscoverAPIServerURL returns, but a corrupted ConfigMap shouldn't be
// able to inject newlines / null bytes / oversized garbage into the
// X-Radar-API-Server-URL header. Returns the input on success, "" on
// rejection. Caller logs at info level when it rejects so operators have
// a breadcrumb without spamming.
func validateAPIServerURL(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if len(s) > 512 {
		return "", fmt.Errorf("api server url too long (%d > 512)", len(s))
	}
	if strings.ContainsAny(s, "\n\r\x00") {
		return "", fmt.Errorf("api server url contains control characters")
	}
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return "", fmt.Errorf("api server url missing scheme")
	}
	return s, nil
}
