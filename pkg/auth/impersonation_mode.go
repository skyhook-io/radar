package auth

import (
	"fmt"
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

// Environment variables the Helm chart sets on the Radar container. They are
// env vars, not flags, because an older image ignores an unknown env var but
// exits on an unknown flag.
const (
	ImpersonationModeEnv    = "RADAR_IMPERSONATION_MODE"
	ImpersonationProfileEnv = "RADAR_IMPERSONATION_PROFILE"
	ImpersonationTiersEnv   = "RADAR_IMPERSONATION_TIERS"
)

// ImpersonationConfig is the impersonation mode Radar runs with, plus the
// profile and opt-in tiers the chart reports for constrained mode. Profile and
// tiers are reported, not enforced: Kubernetes enforces the RBAC the chart
// rendered.
type ImpersonationConfig struct {
	Mode    ImpersonationMode
	Profile string
	Tiers   []string
}

// ImpersonationConfigFromEnv reads the impersonation settings. An unset or
// empty mode is legacy, and legacy ignores profile and tiers. An unknown mode
// is an error: silently falling back to legacy would drop the ceiling the
// operator asked for. Unknown profiles and tiers are kept, since a newer chart
// may name ones this binary doesn't know.
func ImpersonationConfigFromEnv(getenv func(string) string) (ImpersonationConfig, error) {
	mode := ImpersonationMode(strings.ToLower(strings.TrimSpace(getenv(ImpersonationModeEnv))))
	switch mode {
	case "", ImpersonationLegacy:
		return ImpersonationConfig{Mode: ImpersonationLegacy}, nil
	case ImpersonationConstrained:
	default:
		return ImpersonationConfig{}, fmt.Errorf("invalid %s %q (want %q or %q)", ImpersonationModeEnv, getenv(ImpersonationModeEnv), ImpersonationLegacy, ImpersonationConstrained)
	}
	cfg := ImpersonationConfig{Mode: mode, Profile: strings.TrimSpace(getenv(ImpersonationProfileEnv)), Tiers: []string{}}
	for _, tier := range strings.Split(getenv(ImpersonationTiersEnv), ",") {
		if tier = strings.TrimSpace(tier); tier != "" {
			cfg.Tiers = append(cfg.Tiers, tier)
		}
	}
	return cfg, nil
}

// TunnelProfile is the X-Radar-Impersonation-Profile value: the profile, then
// "+" and the tiers when any are enabled. Empty outside constrained mode.
func (c ImpersonationConfig) TunnelProfile() string {
	if c.Mode != ImpersonationConstrained || c.Profile == "" {
		return ""
	}
	if len(c.Tiers) == 0 {
		return c.Profile
	}
	return c.Profile + "+" + strings.Join(c.Tiers, ",")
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
