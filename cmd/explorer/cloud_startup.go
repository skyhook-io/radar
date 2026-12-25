package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"k8s.io/apimachinery/pkg/labels"
)

type cloudStartupMode uint8

const (
	cloudOff cloudStartupMode = iota
	// cloudTokenMode: a token configured by hand, with --cluster-name used
	// as the cluster ID.
	cloudTokenMode
	// cloudEnrollMode: join the Hub with a shared enrollment key on every
	// start, holding the token it returns in memory.
	cloudEnrollMode
)

type cloudStartupFlags struct {
	CloudURL           string
	Token              string
	ClusterName        string
	InsecureSkipVerify bool
	HubURL             string
	EnrollmentKeyFile  string
	CAFile             string
	NamePrefix         string
	NameSuffix         string
	// RADAR_CLOUD_MODE, which the chart sets with Radar Cloud on.
	CloudMode     bool
	RemoteCluster bool
	// From the chart's downward-API env.
	PodNamespace string
	HelmRelease  string
}

type cloudStartup struct {
	mode      cloudStartupMode
	hubOrigin string
	ca        *x509.CertPool
	names     cloud.NameOptions
	warnings  []string
}

// joinedHubOrigin is the Hub this process joins: the enrollment address, or
// the origin of the token-mode WebSocket URL. An explicit RADAR_HUB_APP_URL
// names the Hub's frontend outright, so it returns "" to let that win.
func joinedHubOrigin(start cloudStartup, cloudURL, explicitAppURL string) string {
	if explicitAppURL != "" {
		return ""
	}
	switch start.mode {
	case cloudEnrollMode:
		return start.hubOrigin
	case cloudTokenMode:
		origin, err := cloud.HubOriginFromWebSocketURL(cloudURL)
		if err != nil {
			return ""
		}
		return origin
	}
	return ""
}

// resolveCloudStartup decides how this process connects to a Hub, before
// anything starts, so a configuration that can never work fails at once.
func resolveCloudStartup(f cloudStartupFlags) (cloudStartup, error) {
	var out cloudStartup
	if f.RemoteCluster && !f.CloudMode {
		return out, errors.New("--remote-cluster requires Radar Cloud mode")
	}
	switch {
	case f.Token != "":
		if f.EnrollmentKeyFile != "" {
			out.warnings = append(out.warnings, "--cloud-token is set, so --cloud-enrollment-key-file is ignored")
		}
		if f.CloudURL == "" {
			if f.EnrollmentKeyFile == "" {
				// An address kept in a Secret can expand to nothing, which
				// would leave a ready pod with no tunnel.
				if f.CloudMode {
					return out, errors.New("--cloud-token is set in Radar Cloud mode, but --cloud-url is empty: give the tunnel address (cloud.url)")
				}
				return out, nil
			}
			return out, errors.New("--cloud-token needs --cloud-url. To join with the enrollment key instead, unset --cloud-token (RADAR_CLOUD_TOKEN)")
		}
		if f.ClusterName == "" {
			return out, errors.New("--cloud-url requires --cloud-token and --cluster-name")
		}
		// The tunnel would refuse it later in the background, leaving a pod
		// that looks healthy but never connects.
		if err := cloud.ValidateWebSocketURL(f.CloudURL); err != nil {
			return out, fmt.Errorf("--cloud-url: %w", err)
		}
		out.mode = cloudTokenMode
	case f.EnrollmentKeyFile != "":
		origin, err := cloud.NormalizeHubOrigin(strings.TrimSpace(f.HubURL))
		if err != nil {
			if f.HubURL == "" {
				return out, errors.New("--cloud-enrollment-key-file needs --cloud-hub-url, the Hub's https:// address")
			}
			return out, fmt.Errorf("--cloud-hub-url: %w", err)
		}
		if f.InsecureSkipVerify {
			return out, errors.New("--cloud-insecure-skip-verify cannot be used with an enrollment key: the key would be sent to an unverified server. Pass the Hub's CA with --cloud-ca-file instead")
		}
		if f.PodNamespace == "" || f.HelmRelease == "" {
			return out, errors.New("joining with an enrollment key needs MY_POD_NAMESPACE and RADAR_HELM_RELEASE, which the Radar Helm chart sets")
		}
		out.names = cloud.NameOptions{Exact: f.ClusterName, Prefix: f.NamePrefix, Suffix: f.NameSuffix}
		if err := out.names.Validate(); err != nil {
			return out, err
		}
		if f.CloudURL != "" {
			out.warnings = append(out.warnings, "--cloud-url is ignored with an enrollment key: the Hub sends the agent address when the cluster joins")
		}
		out.hubOrigin = origin
		out.mode = cloudEnrollMode
	case f.CloudURL != "":
		return out, errors.New("--cloud-url requires --cloud-token and --cluster-name")
	case f.CloudMode:
		// A token or key kept in a Secret can be empty, which would leave a
		// ready pod with no tunnel.
		return out, errors.New("Radar Cloud mode is on, but there is no --cloud-token or --cloud-enrollment-key-file to connect with: check cloud.token, cloud.existingSecret or cloud.enrollment")
	default:
		return out, nil
	}

	if out.mode == cloudEnrollMode && f.CAFile != "" {
		ca, err := cloud.LoadCAFile(f.CAFile)
		if err != nil {
			return out, fmt.Errorf("--cloud-ca-file: %w", err)
		}
		out.ca = ca
	}
	return out, nil
}

// enrollmentFacts describes the cluster for the Hub's cluster list. Every
// field is best effort.
func enrollmentFacts(ctx context.Context) cloud.ClusterFacts {
	var facts cloud.ClusterFacts
	facts.K8sVersion = k8s.GetServerVersion()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if platform, err := k8s.GetClusterPlatform(ctx); err == nil {
		facts.Distro = platform
	}
	if c := k8s.GetResourceCache(); c != nil {
		if lister := c.Nodes(); lister != nil {
			if nodes, err := lister.List(labels.Everything()); err == nil {
				n := len(nodes)
				facts.NodeCount = &n
			}
		}
	}
	return facts
}
