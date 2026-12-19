package auth

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
)

// ImpersonationMode selects how Radar's ServiceAccount impersonates users.
type ImpersonationMode string

const (
	// ImpersonationLegacy impersonates with the plain impersonate verb, so
	// Radar can do anything any user can. The default.
	ImpersonationLegacy ImpersonationMode = "legacy"
	// ImpersonationConstrained uses Kubernetes constrained impersonation:
	// every request must pass both the user's permissions and the ceiling
	// the operator granted Radar (impersonate-on:user-info:<verb>).
	ImpersonationConstrained ImpersonationMode = "constrained"
)

// ImpersonationModeEnv is the environment variable the Helm chart sets on the
// Radar container in constrained mode. An env var, not a flag, because an
// older image ignores an unknown env var but exits on an unknown flag. What
// the ceiling allows is the RBAC the chart rendered; Radar reads only the
// mode.
const ImpersonationModeEnv = "RADAR_IMPERSONATION_MODE"

// ImpersonationConfig is the impersonation mode Radar runs with.
type ImpersonationConfig struct {
	Mode ImpersonationMode
}

// ImpersonationConfigFromEnv reads the impersonation mode. An unset or empty
// mode is legacy. An unknown mode is an error: silently falling back to
// legacy would drop the ceiling the operator asked for.
func ImpersonationConfigFromEnv(getenv func(string) string) (ImpersonationConfig, error) {
	mode := ImpersonationMode(strings.ToLower(strings.TrimSpace(getenv(ImpersonationModeEnv))))
	switch mode {
	case "", ImpersonationLegacy:
		return ImpersonationConfig{Mode: ImpersonationLegacy}, nil
	case ImpersonationConstrained:
		return ImpersonationConfig{Mode: mode}, nil
	}
	return ImpersonationConfig{}, fmt.Errorf("invalid %s %q (want %q or %q)", ImpersonationModeEnv, getenv(ImpersonationModeEnv), ImpersonationLegacy, ImpersonationConstrained)
}

var impersonationConfig atomic.Pointer[ImpersonationConfig]

// SetImpersonationConfig sets the process-wide impersonation settings. Called
// once at startup.
func SetImpersonationConfig(c ImpersonationConfig) { impersonationConfig.Store(&c) }

// CurrentImpersonationConfig returns the process-wide impersonation settings.
func CurrentImpersonationConfig() ImpersonationConfig {
	if c := impersonationConfig.Load(); c != nil {
		return *c
	}
	return ImpersonationConfig{Mode: ImpersonationLegacy}
}

// ConstrainedImpersonation reports whether Radar impersonates users in
// constrained mode. User-token mode never impersonates, so it is never
// constrained.
func ConstrainedImpersonation() bool {
	return !UserTokenMode() && CurrentImpersonationConfig().Mode == ImpersonationConstrained
}

// Refusals for identities constrained impersonation can't act as.
const (
	IdentityUnsupportedErrorCode = "impersonation_identity_unsupported"
	MastersRefusalMessage        = "Radar can't act for members of the system:masters group on this cluster. Sign in with an account outside system:masters."
	ServiceAccountRefusalMessage = "Radar can't act for Kubernetes service accounts on this cluster. Sign in with a user account."
)

// CeilingNeed names what an operator would grant (auth.impersonation.grants
// in the Helm chart) for Radar's ceiling to allow a refused request: one or
// more capabilities, in a namespace. Namespace is empty for nodes, which is
// cluster-wide.
type CeilingNeed struct {
	Capabilities []string `json:"capabilities"`
	Namespace    string   `json:"namespace,omitempty"`
}

// String reads "operate in shop", "edit and secrets in staging" or "nodes".
func (n CeilingNeed) String() string {
	out := strings.Join(n.Capabilities, " and ")
	if n.Namespace != "" {
		out += " in " + n.Namespace
	}
	return out
}

// The Status reasons of refusals by the operator's ceiling and by a cluster
// without constrained impersonation.
const (
	RadarCeilingErrorCode             = "radar_ceiling"
	ImpersonationUnavailableErrorCode = "impersonation_unavailable"
)

// ConstrainedIdentityRefusal returns the refusal for an identity Radar must
// not impersonate in constrained mode, or "" when the identity is fine or the
// mode is not constrained. Kubernetes always refuses system:masters under
// constrained impersonation, and a service-account username needs a
// different rule set than the chart grants.
func ConstrainedIdentityRefusal(username string, groups []string) string {
	if !ConstrainedImpersonation() {
		return ""
	}
	if slices.Contains(groups, "system:masters") {
		return MastersRefusalMessage
	}
	if strings.HasPrefix(username, "system:serviceaccount:") {
		return ServiceAccountRefusalMessage
	}
	return ""
}
