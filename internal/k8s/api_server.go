package k8s

import "github.com/skyhook-io/radar/pkg/urlutil"

// SameAPIServer reports whether two Kubernetes API server URLs name the same
// endpoint. Scheme, host (case-insensitive), port (with the scheme's default
// filled in) and path all count: gateways such as Rancher serve several
// clusters from one host, told apart only by path. Query, fragment and
// userinfo don't identify a cluster.
func SameAPIServer(a, b string) bool {
	server, path := urlutil.SplitServer(a)
	other, otherPath := urlutil.SplitServer(b)
	return server != "" && server == other && path == otherPath
}

// ContextsForServer returns the kubeconfig contexts, other than the current
// one, whose cluster is served at the given API server URL.
func ContextsForServer(server string) []string {
	if origin, _ := urlutil.SplitServer(server); origin == "" {
		return nil
	}
	contexts, err := GetAvailableContexts()
	if err != nil {
		return nil
	}
	var out []string
	for _, c := range contexts {
		if !c.IsCurrent && SameAPIServer(c.Server, server) {
			out = append(out, c.Name)
		}
	}
	return out
}
