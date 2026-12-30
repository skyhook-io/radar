package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestSetClusterProxy(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	if got, err := ClusterProxies(); err != nil || len(got) != 0 {
		t.Fatalf("no file should read as no proxies, got %v", got)
	}
	if err := SetClusterProxy("prod", ClusterProxy{URL: "socks5://user:secret@bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	if err := SetClusterProxy("staging", ClusterProxy{URL: "http://proxy:3128"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ClusterProxies(); got["prod"].URL != "socks5://user:secret@bastion:1080" {
		t.Fatalf("prod proxy = %+v", got)
	}
	info, err := os.Stat(clusterProxiesPath())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file mode = %o, want 600: a proxy URL can carry credentials", perm)
	}
	if err := SetClusterProxy("prod", ClusterProxy{URL: ""}); err != nil {
		t.Fatal(err)
	}
	got, _ := ClusterProxies()
	if _, ok := got["prod"]; ok || got["staging"].URL != "http://proxy:3128" {
		t.Fatalf("after clearing prod: %v", got)
	}
	if s := Load(); s.Theme != "" || len(s.ActiveNamespaces) != 0 {
		t.Fatalf("proxies must not leak into settings.json: %+v", s)
	}
}

// A damaged file must not read as "no proxies": the context would connect
// directly, and the next save would drop every other entry.
func TestClusterProxiesRefusesADamagedFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	if err := SetClusterProxy("prod", ClusterProxy{URL: "http://proxy:3128"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clusterProxiesPath(), []byte(`{"prod": "http://proxy:3128",`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ClusterProxies(); err == nil {
		t.Fatal("a damaged file must be an error")
	}
	if err := SetClusterProxy("staging", ClusterProxy{URL: "http://other:3128"}); err == nil {
		t.Fatal("saving over a damaged file must be refused")
	}
	if data, _ := os.ReadFile(clusterProxiesPath()); string(data) != `{"prod": "http://proxy:3128",` {
		t.Fatalf("damaged file was overwritten: %s", data)
	}
}

func TestClusterProxiesRefusesANullFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	if err := SetClusterProxy("prod", ClusterProxy{URL: "http://proxy:3128"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clusterProxiesPath(), []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ClusterProxies(); err == nil {
		t.Fatal("a null store must be an error, not an empty one")
	}
	if err := SetClusterProxy("staging", ClusterProxy{URL: "http://other:3128"}); err == nil {
		t.Fatal("saving over a null store must be refused")
	}
}

// The store carries credentials: a temp file someone left readable at a
// predictable path must not become the store.
func TestSetClusterProxyDoesNotReuseALooseTempFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	if err := os.MkdirAll(filepath.Dir(clusterProxiesPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	loose := clusterProxiesPath() + ".tmp"
	if err := os.WriteFile(loose, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetClusterProxy("prod", ClusterProxy{URL: "socks5://user:secret@bastion:1080"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(clusterProxiesPath())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("store mode = %o, want 600", perm)
	}
}

// Desktop and the CLI share the store: a save waits for another process's
// read-modify-write instead of overwriting it.
func TestSetClusterProxyWaitsForAnotherProcess(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	if err := os.MkdirAll(filepath.Dir(clusterProxiesPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	other := flock.New(clusterProxiesPath() + ".lock")
	if err := other.Lock(); err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	done := make(chan error, 1)
	go func() { done <- SetClusterProxy("prod", ClusterProxy{URL: "http://proxy:3128"}) }()
	select {
	case err := <-done:
		t.Fatalf("saved while another process held the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := other.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, _ := ClusterProxies(); got["prod"].URL != "http://proxy:3128" {
		t.Fatalf("after the lock was released: %v", got)
	}
}

func TestClusterProxiesFileCarriesAVersionAndTheApprovedServer(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	if err := SetClusterProxy("prod", ClusterProxy{URL: "http://proxy:3128", Server: "https://prod.example:6443"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(clusterProxiesPath())
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"version\": 1,\n  \"proxies\": {\n    \"prod\": {\n      \"url\": \"http://proxy:3128\",\n      \"server\": \"https://prod.example:6443\"\n    }\n  }\n}"
	if string(data) != want {
		t.Fatalf("file = %s", data)
	}
}

// A file from a newer Radar, or one in a layout this Radar doesn't know, must
// not read as "no proxies" and must not be overwritten.
func TestClusterProxiesRefusesAFileItDoesNotUnderstand(t *testing.T) {
	for name, content := range map[string]string{
		"newer version":    `{"version": 2, "proxies": {}}`,
		"no version":       `{"prod": "http://user:hunter2@proxy:3128"}`,
		"unknown field":    `{"version": 1, "proxies": {}, "extra": true}`,
		"wrong value type": `{"version": 1, "proxies": {"prod": "http://user:hunter2@proxy:3128"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			tmpDir := t.TempDir()
			t.Setenv("HOME", tmpDir)
			t.Setenv("USERPROFILE", tmpDir)
			if err := os.MkdirAll(filepath.Dir(clusterProxiesPath()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(clusterProxiesPath(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := ClusterProxies()
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the error quotes a saved password: %v", err)
			}
			if err := SetClusterProxy("staging", ClusterProxy{URL: "http://other:3128"}); err == nil {
				t.Fatal("saving over it must be refused")
			}
			if data, _ := os.ReadFile(clusterProxiesPath()); string(data) != content {
				t.Fatalf("file was overwritten: %s", data)
			}
		})
	}
}
