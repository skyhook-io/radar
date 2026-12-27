package sveltos

import (
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Destinations is the answer of GET /api/sveltos/destinations. Coverage has
// the keys "SveltosCluster" and "Cluster" (Cluster API). It says which
// registrations were read, not whether their Secrets were.
type Destinations struct {
	Destinations []Destination                   `json:"destinations"`
	Coverage     map[string]resourceapi.Coverage `json:"coverage"`
}

// Destination is the cluster a registration claims to point to. It has either
// a Server or an UnresolvedReason.
type Destination struct {
	Registration resourceid.Ref `json:"registration"`
	// Server and PathHash come from urlutil.SplitServer. Compare both: no
	// PathHash beside a Server means the root path. One cluster can have several
	// addresses, so a different one doesn't prove a different cluster.
	Server   string `json:"server,omitempty"`
	PathHash string `json:"pathHash,omitempty"`
	// CAFingerprints are sorted "sha256:<hex>" digests of the CA bundle's certificates.
	// None means unknown, never a mismatch, and isn't explained by a reason.
	CAFingerprints   []string          `json:"caFingerprints,omitempty"`
	UnresolvedReason DestinationReason `json:"unresolvedReason,omitempty"`
}

// DestinationReason says why a registration has no Server. Treat a value you
// don't know like DestinationSecretUnreadable.
type DestinationReason string

// The registration has no usable address, so it can't be matched by address.
const (
	DestinationPullMode      DestinationReason = "pull_mode"
	DestinationNoKubeconfig  DestinationReason = "no_kubeconfig"
	DestinationNoServer      DestinationReason = "no_server"
	DestinationInvalidServer DestinationReason = "invalid_server"
)

// The registration may have an address, but Radar couldn't determine it.
const (
	DestinationAmbiguousKey     DestinationReason = "ambiguous_key"
	DestinationSecretUnreadable DestinationReason = "secret_unreadable"
)
