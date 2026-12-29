package server

import (
	"bytes"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestFormatStartupLogSummaryLoopback(t *testing.T) {
	lines := formatStartupLogSummary(startupLogSummary{
		listenAddress:        DefaultListenAddress,
		port:                 9280,
		mcpEnabled:           true,
		aiAgent:              "claude",
		showRemoteAccessHint: true,
		contextName:          "kind-radar",
		kubeconfigPath:       "/tmp/kubeconfig",
		kubeconfig: k8s.KubeconfigSummary{
			Mode:               "single",
			FileCount:          1,
			ContextCount:       24,
			ExecPluginsPresent: []string{"aws", "gke-gcloud-auth-plugin", "kubelogin"},
		},
	}, false)
	got := strings.Join(lines, "\n")

	for _, want := range []string{
		"Mode:        local",
		"URL:         http://localhost:9280",
		"Access:      LOCAL ONLY (127.0.0.1)",
		"Auth:        disabled",
		"Cluster:     kind-radar",
		"Kubeconfig:  /tmp/kubeconfig · 24 contexts · 3 exec plugins",
		"MCP:         enabled at /mcp",
		"AI investigations: enabled via claude",
		"Remote:      use --listen-address=0.0.0.0 with authentication and network controls",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("startup summary missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("non-color summary contains ANSI escapes:\n%q", got)
	}
}

func TestFormatStartupLogSummaryUnauthenticatedWildcard(t *testing.T) {
	got := strings.Join(formatStartupLogSummary(startupLogSummary{
		listenAddress: AllInterfacesAddress,
		port:          9280,
	}, true), "\n")

	for _, want := range []string{
		"Listener:    0.0.0.0:9280",
		"NETWORK-EXPOSED",
		"DISABLED",
		"WARNING: Remote clients can access Radar without authentication.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("startup summary missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, startupANSIAmberBold) {
		t.Fatalf("color summary does not highlight the exposed unauthenticated state:\n%q", got)
	}
}

func TestFormatStartupLogSummaryExplicitIPs(t *testing.T) {
	for _, tt := range []struct {
		address string
		want    string
	}{
		{"127.0.0.2", "URL:         http://127.0.0.2:9280/radar/"},
		{"::1", "URL:         http://[::1]:9280/radar/"},
		{"192.0.2.10", "Listener:    192.0.2.10:9280"},
		{"2001:db8::10", "Listener:    [2001:db8::10]:9280"},
		{"::", "Listener:    [::]:9280"},
	} {
		t.Run(tt.address, func(t *testing.T) {
			got := strings.Join(formatStartupLogSummary(startupLogSummary{
				listenAddress: tt.address, port: 9280, basePath: "/radar",
			}, false), "\n")
			if !strings.Contains(got, tt.want) {
				t.Fatalf("summary missing %q:\n%s", tt.want, got)
			}
		})
	}
}

func TestFormatStartupLogSummaryCloudListener(t *testing.T) {
	got := strings.Join(formatStartupLogSummary(startupLogSummary{
		listenAddress: AllInterfacesAddress,
		port:          9280,
		authMode:      "proxy",
		cloudMode:     true,
		kubeconfig:    k8s.KubeconfigSummary{Mode: "in-cluster"},
	}, false), "\n")

	for _, want := range []string{
		"Mode:        Radar Cloud",
		"Access:      HEALTH CHECK ONLY (application traffic uses the Cloud tunnel)",
		"Auth:        proxy (Cloud tunnel identity)",
		"Kubeconfig:  in-cluster service account",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("startup summary missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Remote clients can access Radar") || strings.Contains(got, "ensure the ingress strips") {
		t.Fatalf("Cloud health listener emitted an inapplicable warning:\n%s", got)
	}
}

func TestFormatStartupKubeconfigMultiSource(t *testing.T) {
	got := formatStartupKubeconfig("", k8s.KubeconfigSummary{
		Mode:               "multi-source",
		FileCount:          3,
		DirectoryFileCount: 2,
		ContextCount:       7,
	})
	if got != "configured file + directories · 1 primary file + 2 directory files · 7 contexts" {
		t.Fatalf("formatStartupKubeconfig() = %q", got)
	}
}

func TestFormatStartupKubeconfigMultiSourceWithEmptyDirectories(t *testing.T) {
	got := formatStartupKubeconfig("", k8s.KubeconfigSummary{
		Mode:         "multi-source",
		FileCount:    1,
		ContextCount: 7,
	})
	if got != "configured file + directories · 1 primary file + 0 directory files · 7 contexts" {
		t.Fatalf("formatStartupKubeconfig() = %q", got)
	}
}

func TestFormatStartupKubeconfigRuntimeSourcePromotion(t *testing.T) {
	got := formatStartupKubeconfig("", k8s.KubeconfigSummary{
		Mode:         "multi-source",
		FileCount:    2,
		ContextCount: 2,
	})
	if got != "configured sources · 2 files · 2 contexts" {
		t.Fatalf("formatStartupKubeconfig() = %q", got)
	}
}

func TestFormatStartupLogSummaryProxyWarning(t *testing.T) {
	got := strings.Join(formatStartupLogSummary(startupLogSummary{
		listenAddress:     AllInterfacesAddress,
		port:              9280,
		authMode:          "proxy",
		proxyUserHeader:   "X-Forwarded-User",
		proxyGroupsHeader: "X-Forwarded-Groups",
	}, false), "\n")

	if strings.Contains(got, "without authentication") {
		t.Fatalf("authenticated proxy listener emitted unauthenticated warning:\n%s", got)
	}
	if !strings.Contains(got, "ensure the ingress strips client-supplied identity headers") {
		t.Fatalf("proxy trust warning missing:\n%s", got)
	}
}

func TestFormatStartupLogSummarySanitizesLogFields(t *testing.T) {
	got := strings.Join(formatStartupLogSummary(startupLogSummary{
		listenAddress:     AllInterfacesAddress,
		port:              9280,
		authMode:          "proxy",
		proxyUserHeader:   "X-User\nFORGED user log",
		proxyGroupsHeader: "X-Groups\rFORGED groups log",
		aiAgent:           "agent\nFORGED agent log",
		contextName:       "cluster\nFORGED context log",
		kubeconfigPath:    "/tmp/config\rFORGED path log",
		kubeconfig:        k8s.KubeconfigSummary{Mode: "single"},
	}, false), "\n")

	for _, forged := range []string{
		"\nFORGED user log",
		"\rFORGED groups log",
		"\nFORGED agent log",
		"\nFORGED context log",
		"\rFORGED path log",
	} {
		if strings.Contains(got, forged) {
			t.Fatalf("startup summary contains unsanitized log field %q:\n%s", forged, got)
		}
	}
}

func TestStartupLogColorDisabledForNonTerminal(t *testing.T) {
	if startupLogColorEnabled(&bytes.Buffer{}) {
		t.Fatal("startupLogColorEnabled(buffer) = true, want false")
	}
}

func TestStartupAIStatusExplainsWhyItIsOff(t *testing.T) {
	cases := []struct {
		name    string
		summary startupLogSummary
		want    string
	}{
		{
			name:    "enabled names the agent",
			summary: startupLogSummary{mcpEnabled: true, aiAgent: "claude"},
			want:    "enabled via claude",
		},
		{
			name:    "no CLI found asks for an install, not the override",
			summary: startupLogSummary{mcpEnabled: true, listenAddress: DefaultListenAddress},
			want:    "disabled (no agent CLI found). Install Claude Code, Codex, Cursor, or OpenCode",
		},
		{
			name:    "--no-mcp names the flag",
			summary: startupLogSummary{},
			want:    "--no-mcp",
		},
		{
			name:    "auth enabled says so instead of blaming a missing CLI",
			summary: startupLogSummary{mcpEnabled: true, authMode: "OIDC"},
			want:    "authentication is enabled",
		},
		{
			name: "a broken override is named instead of blamed on a missing CLI",
			summary: startupLogSummary{
				mcpEnabled:    true,
				listenAddress: DefaultListenAddress,
				aiCLIOverride: "/opt/typo/claude",
			},
			want: "can't run RADAR_AI_CLI_BIN=/opt/typo/claude",
		},
		{
			name: "in-cluster does not tell a container to install a CLI",
			summary: startupLogSummary{
				mcpEnabled: true,
				kubeconfig: k8s.KubeconfigSummary{Mode: "in-cluster"},
			},
			want: "not available when Radar runs inside the cluster",
		},
		{
			name:    "a shared installation does not tell anyone to install a CLI",
			summary: startupLogSummary{mcpEnabled: true, configManagement: "operator"},
			want:    "not available in a shared installation",
		},
		{
			name:    "a shared listener names the flag instead of asking for an install",
			summary: startupLogSummary{mcpEnabled: true, listenAddress: AllInterfacesAddress},
			want:    "--listen-address",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := startupAIStatus(c.summary)
			if !strings.Contains(got, c.want) {
				t.Errorf("startupAIStatus = %q, want it to contain %q", got, c.want)
			}
		})
	}
}
