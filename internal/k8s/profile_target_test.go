package k8s

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestProfileTargetIdentity(t *testing.T) {
	t.Cleanup(SetTestProfileSource("/test/team", "dev", "developer"))
	cfg := &rest.Config{Host: "https://cluster", BearerToken: "old", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("trust")}}
	previous := SetTestConfig(cfg)
	t.Cleanup(func() { SetTestConfig(previous) })
	original, err := CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	cfg.BearerToken = "rotated"
	same, _ := CurrentProfileTarget()
	if same.Fingerprint != original.Fingerprint {
		t.Fatal("token rotation invalidated profile")
	}
	for _, field := range []string{"server", "ca", "tls-name", "insecure", "user"} {
		t.Run(field, func(t *testing.T) {
			changed := rest.CopyConfig(cfg)
			switch field {
			case "server":
				changed.Host = "https://other"
			case "ca":
				changed.CAData = []byte("new trust")
			case "tls-name":
				changed.ServerName = "new"
			case "insecure":
				changed.Insecure = true
			case "user":
				t.Cleanup(SetTestProfileSource("/test/team", "dev", "other-user"))
			}
			SetTestConfig(changed)
			t.Cleanup(func() { SetTestConfig(cfg) })
			got, err := CurrentProfileTarget()
			if err != nil || got.Fingerprint == original.Fingerprint {
				t.Fatalf("target change missed: %v", err)
			}
		})
	}
	// The fingerprint is saved and returned to the UI: a proxy password in
	// it could be guessed offline, so only the proxy's address counts.
	setProxy := func(proxy string) string {
		clientMu.Lock()
		activeClusterProxy = proxy
		clientMu.Unlock()
		target, err := CurrentProfileTarget()
		if err != nil {
			t.Fatal(err)
		}
		return target.Fingerprint
	}
	t.Cleanup(func() {
		clientMu.Lock()
		activeClusterProxy = ""
		clientMu.Unlock()
	})
	withPassword := setProxy("socks5://user:first@bastion:1080")
	if withPassword == original.Fingerprint {
		t.Fatal("a proxy change missed")
	}
	if setProxy("socks5://user:second@bastion:1080") != withPassword || setProxy("socks5://bastion:1080") != withPassword {
		t.Fatal("the proxy's sign-in is part of the fingerprint")
	}
	if setProxy("socks5://other:1080") == withPassword {
		t.Fatal("a proxy address change missed")
	}
	setProxy("")

	// A proxy-url written in the kubeconfig stays in the fingerprint as
	// written: stripping its sign-in would change the fingerprint saved with
	// the integration settings of everyone who has one.
	setKubeconfigProxy := func(proxy string) string {
		clientMu.Lock()
		activeSourceConfig.Contexts["dev"].Cluster = "c"
		activeSourceConfig.Clusters["c"] = &clientcmdapi.Cluster{ProxyURL: proxy}
		clientMu.Unlock()
		target, err := CurrentProfileTarget()
		if err != nil {
			t.Fatal(err)
		}
		return target.Fingerprint
	}
	if setKubeconfigProxy("socks5://user:first@bastion:1080") == setKubeconfigProxy("socks5://bastion:1080") {
		t.Fatal("the sign-in of a kubeconfig proxy-url was dropped from the fingerprint")
	}
	setKubeconfigProxy("")
	for _, host := range []string{"10.0.0.1:6443", "localhost:6443"} {
		schemeless := rest.CopyConfig(cfg)
		schemeless.Host = host
		SetTestConfig(schemeless)
		if _, err := CurrentProfileTarget(); err != nil {
			t.Fatalf("scheme-less server %q: %v", host, err)
		}
	}
	SetTestConfig(cfg)
	path := filepath.Join(t.TempDir(), "ca")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.CAData = nil
	cfg.CAFile = path
	first, err := CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := CurrentProfileTarget()
	if err != nil || second.Fingerprint == first.Fingerprint {
		t.Fatal("changed CA file contents ignored")
	}
	second.OperationGeneration++
	if first.Same(second) {
		t.Fatal("stale generation accepted")
	}
}

func TestClusterConfigurationRejectsBusyOperation(t *testing.T) {
	contextOpMu.Lock()
	err := TryClusterConfiguration(func() error { t.Fatal("entered held context lock"); return nil })
	contextOpMu.Unlock()
	if !errors.Is(err, ErrContextConfigurationBusy) {
		t.Fatalf("held lock: %v", err)
	}
	activeContextOperations.Add(1)
	err = TryClusterConfiguration(func() error { t.Fatal("leapfrogged queued switch"); return nil })
	activeContextOperations.Add(-1)
	if !errors.Is(err, ErrContextConfigurationBusy) {
		t.Fatalf("queued switch: %v", err)
	}
	if err := TryClusterConfiguration(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
