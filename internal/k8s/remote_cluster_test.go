package k8s

import (
	"errors"
	"os"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
)

func TestRuntimeModeQuestions(t *testing.T) {
	cases := []struct {
		name                                          string
		setup                                         func() func()
		inCluster, mayDial, runsAsServer, fixedTarget bool
	}{
		{name: "local", setup: SetTestLocalMode, mayDial: true},
		{name: "in-cluster", setup: func() func() {
			previous := ForceInCluster
			ForceInCluster = true
			return func() { ForceInCluster = previous }
		}, inCluster: true, mayDial: true, runsAsServer: true, fixedTarget: true},
		{name: "remote", setup: SetTestRemoteMode, runsAsServer: true, fixedTarget: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(tc.setup())
			if got := IsInCluster(); got != tc.inCluster {
				t.Errorf("IsInCluster = %t, want %t", got, tc.inCluster)
			}
			if got := MayDialServiceAddresses(); got != tc.mayDial {
				t.Errorf("MayDialServiceAddresses = %t, want %t", got, tc.mayDial)
			}
			if got := RunsAsServer(); got != tc.runsAsServer {
				t.Errorf("RunsAsServer = %t, want %t", got, tc.runsAsServer)
			}
			if got := FixedTarget(); got != tc.fixedTarget {
				t.Errorf("FixedTarget = %t, want %t", got, tc.fixedTarget)
			}
		})
	}
}

func TestRemoteClusterNeedsOneKubeconfigFile(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	dir := t.TempDir()
	path := writeKubeconfig(t, dir, "config", "alpha", []kubeEntry{{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"}})

	for name, opts := range map[string]InitOptions{
		"no kubeconfig":   {RemoteCluster: true},
		"kubeconfig dirs": {RemoteCluster: true, KubeconfigPath: path, KubeconfigDirs: []string{dir}},
	} {
		t.Run(name, func(t *testing.T) {
			err := doInit(opts)
			if err == nil || !strings.Contains(err.Error(), "--remote-cluster") {
				t.Fatalf("doInit error = %v, want the --remote-cluster requirement", err)
			}
			if isRemoteCluster() {
				t.Fatal("a refused start left remote cluster mode on")
			}
		})
	}
}

func TestRemoteClusterServesOnlyTheKubeconfigCurrentContext(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{
		{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"},
		{ctxName: "beta", userName: "ub", clusterName: "cluster-beta"},
	})
	if err := doInit(InitOptions{KubeconfigPath: path, RemoteCluster: true}); err != nil {
		t.Fatalf("doInit: %v", err)
	}
	if IsInCluster() || MayDialServiceAddresses() || !RunsAsServer() || !FixedTarget() {
		t.Fatalf("remote start answered inCluster=%t mayDial=%t server=%t fixed=%t",
			IsInCluster(), MayDialServiceAddresses(), RunsAsServer(), FixedTarget())
	}

	contexts, err := GetAvailableContexts()
	if err != nil {
		t.Fatalf("GetAvailableContexts: %v", err)
	}
	if len(contexts) != 1 || contexts[0].Name != "alpha" || !contexts[0].IsCurrent {
		t.Fatalf("contexts = %+v, want only the current context alpha", contexts)
	}

	err = performContextSwitch("beta", 0, false, nil)
	if !errors.Is(err, ErrContextSwitchPreflight) || !strings.Contains(err.Error(), "remote cluster mode") {
		t.Fatalf("switch to another context = %v, want a remote cluster mode refusal", err)
	}
}

func TestLocalModeStillListsEveryContext(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{
		{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"},
		{ctxName: "beta", userName: "ub", clusterName: "cluster-beta"},
	})
	if err := doInit(InitOptions{KubeconfigPath: path}); err != nil {
		t.Fatalf("doInit: %v", err)
	}
	contexts, err := GetAvailableContexts()
	if err != nil {
		t.Fatalf("GetAvailableContexts: %v", err)
	}
	if len(contexts) != 2 {
		t.Fatalf("contexts = %+v, want both", contexts)
	}
	if !MayDialServiceAddresses() || RunsAsServer() || FixedTarget() {
		t.Fatal("a local start reported remote or in-cluster answers")
	}
}

// Credential recovery reconnects the same context through prepareContext,
// which must read the mounted file again so a rewritten Secret takes effect.
func TestRemoteClusterReconnectReadsTheRewrittenKubeconfig(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"}})
	if err := doInit(InitOptions{KubeconfigPath: path, RemoteCluster: true}); err != nil {
		t.Fatalf("doInit: %v", err)
	}

	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatalf("load kubeconfig: %v", err)
	}
	cfg.AuthInfos["ua"].Token = "token-for-the-recreated-service-account"
	data, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("rewrite kubeconfig: %v", err)
	}

	prepared, err := prepareContext("alpha")
	if err != nil {
		t.Fatalf("prepareContext: %v", err)
	}
	if got := prepared.config.BearerToken; got != "token-for-the-recreated-service-account" {
		t.Fatalf("reconnect token = %q, want the rewritten one", got)
	}
}

// A rewritten Secret may rotate credentials, but a browser still showing the
// first cluster must never have its next write land on another one.
func TestRemoteClusterRefusesAKubeconfigForAnotherServer(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"}})
	if err := doInit(InitOptions{KubeconfigPath: path, RemoteCluster: true}); err != nil {
		t.Fatalf("doInit: %v", err)
	}

	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatalf("load kubeconfig: %v", err)
	}
	cfg.Clusters["cluster-alpha"].Server = "https://another-cluster"
	data, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("rewrite kubeconfig: %v", err)
	}

	err = performContextSwitch("alpha", 0, false, nil)
	if !errors.Is(err, ErrContextSwitchPreflight) || !strings.Contains(err.Error(), "another API server") {
		t.Fatalf("reconnect to a rewritten server = %v, want a refusal", err)
	}
	if got := GetConfig().Host; got != "https://cluster-alpha" {
		t.Fatalf("serving config host = %q, want the startup server kept", got)
	}
}
