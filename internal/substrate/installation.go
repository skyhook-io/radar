package substrate

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// InstallationConfig is how an in-cluster Radar or Radar Hub reads
// Substrate's API, set by the operator through environment variables (Helm
// substrate.api). Err holds an invalid explicit value: the API then stays
// visibly failed rather than falling back to defaults.
type InstallationConfig struct {
	Enabled  bool
	Settings Settings
	Err      error
}

func InstallationFromEnv() InstallationConfig { return ParseInstallation(os.LookupEnv) }

// ParseInstallation reads RADAR_SUBSTRATE_API_ENABLED, _ENDPOINT, _SERVER_NAME,
// _CA_FILE and _ATESPACES. Error text names the variable, never the CA path.
func ParseInstallation(lookup func(string) (string, bool)) InstallationConfig {
	c := InstallationConfig{Enabled: true, Settings: DefaultInstallationSettings()}
	if v, ok := lookup("RADAR_SUBSTRATE_API_ENABLED"); ok && v != "" {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			c.Err = fmt.Errorf("RADAR_SUBSTRATE_API_ENABLED must be a boolean")
		}
		c.Enabled = enabled || err != nil
	}
	// RADAR_SUBSTRATE_SERVER_NAME controls the name verified on the TLS
	// certificate. RADAR_SUBSTRATE_ENDPOINT supplies the dial address.
	for _, field := range []struct {
		name string
		dst  *string
	}{
		{"RADAR_SUBSTRATE_ENDPOINT", &c.Settings.Endpoint}, {"RADAR_SUBSTRATE_SERVER_NAME", &c.Settings.ServerName}, {"RADAR_SUBSTRATE_CA_FILE", &c.Settings.CAFile},
	} {
		if v, ok := lookup(field.name); ok {
			*field.dst = v
			if c.Enabled && v == "" {
				c.Err = fmt.Errorf("%s must not be empty", field.name)
			}
		}
	}
	if v, ok := lookup("RADAR_SUBSTRATE_ATESPACES"); ok && v != "" {
		for _, a := range strings.Split(v, ",") {
			c.Settings.Atespaces = append(c.Settings.Atespaces, strings.TrimSpace(a))
		}
	}
	if !c.Enabled || c.Err != nil {
		return c
	}
	if err := c.Settings.Validate(); err != nil {
		reason := err.Error()
		if c.Settings.CAFile != "" {
			reason = strings.ReplaceAll(reason, c.Settings.CAFile, "(RADAR_SUBSTRATE_CA_FILE)")
		}
		c.Err = fmt.Errorf("Substrate installation settings: %s", reason)
	}
	return c
}

func (c InstallationConfig) Trust() string {
	if c.Settings.CAFile != "" {
		return "caFile"
	}
	return "clusterTrustBundle"
}

// ForRemoteCluster adapts the settings for a Radar that reads another
// cluster from a pod: a cluster Service name would resolve on the pod's own
// cluster. The default Substrate API Service is reached by port-forward
// through the read cluster's API server instead. Any other Service endpoint is
// refused, since the port-forward reaches only the default Service.
func (c InstallationConfig) ForRemoteCluster() InstallationConfig {
	host, port, err := net.SplitHostPort(c.Settings.Endpoint)
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if err != nil || !(strings.HasSuffix(host, ".svc") || strings.Contains(host, ".svc.")) {
		return c
	}
	if (host == APIServerName || host == APIServerName+".cluster.local") && port == strconv.Itoa(APIPort) {
		c.Settings.Endpoint = ""
		return c
	}
	if c.Err == nil {
		c.Err = errors.New("Substrate installation settings: RADAR_SUBSTRATE_ENDPOINT names a cluster Service, which in remote cluster mode resolves on the cluster Radar runs in, not the one it reads. Unset it to reach Substrate's API Service through the API server")
	}
	return c
}

func DefaultInstallationSettings() Settings {
	return Settings{Identity: IdentityShared, Endpoint: net.JoinHostPort(APIServerName, strconv.Itoa(APIPort)), ServerName: APIServerName}
}
