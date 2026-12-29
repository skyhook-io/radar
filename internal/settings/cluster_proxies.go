package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/skyhook-io/radar/internal/config"
)

// ClusterProxy is the proxy saved for one context binding.
type ClusterProxy struct {
	// URL may carry the proxy's user and password.
	URL string `json:"url"`
	// Server is the API server the proxy was tested against when it was
	// saved. The binding names a kubeconfig entry, not a cluster, so Radar
	// uses the proxy only while that entry still points at this server.
	Server string `json:"server,omitempty"`
	// InsecureTLS records that the context skipped certificate checks when
	// the proxy was saved, which the user accepted. Without it Radar doesn't
	// use the proxy for a context that skips them.
	InsecureTLS bool `json:"insecureTls,omitempty"`
}

type clusterProxyFile struct {
	Version int                     `json:"version"`
	Proxies map[string]ClusterProxy `json:"proxies"`
}

var errClusterProxiesBusy = errors.New("another Radar is saving cluster proxies; try again")

// Cluster proxies live in their own file, not in Settings: /api/settings
// serializes Settings verbatim (including through a Cloud tunnel), and a proxy
// URL can carry credentials.
func clusterProxiesPath() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(homeDir, ".radar", "cluster-proxies.json")
}

func clusterProxiesFile() config.RevisionFile {
	path := clusterProxiesPath()
	return config.RevisionFile{
		Path:        path,
		MaxBytes:    1 << 20,
		Label:       "saved cluster proxies",
		TempPattern: ".cluster-proxies-*.json",
		Busy:        errClusterProxiesBusy,
		Validate:    func(data []byte) error { _, err := decodeClusterProxies(path, data); return err },
	}
}

func decodeClusterProxies(path string, data []byte) (map[string]ClusterProxy, error) {
	if data == nil {
		return map[string]ClusterProxy{}, nil
	}
	var header struct {
		Version int `json:"version"`
	}
	// Decoder errors are not passed on: they can quote a saved value, and a
	// proxy URL can carry a password.
	invalid := fmt.Errorf("%s is not a saved-proxies file this Radar can read; fix or remove it", path)
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, invalid
	}
	if header.Version > 1 {
		return nil, fmt.Errorf("%s uses a newer format (version %d); upgrade Radar to read it; the file was not changed", path, header.Version)
	}
	var file clusterProxyFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil || file.Version != 1 {
		return nil, invalid
	}
	if file.Proxies == nil {
		file.Proxies = map[string]ClusterProxy{}
	}
	return file.Proxies, nil
}

// ClusterProxies returns the saved proxy per context binding. A missing file
// reads as no proxies; a file that can't be read or parsed is an error, so
// callers can say so and SetClusterProxy never overwrites it.
func ClusterProxies() (map[string]ClusterProxy, error) {
	file := clusterProxiesFile()
	if file.Path == "" {
		return map[string]ClusterProxy{}, nil
	}
	data, _, _, err := file.ReadSince("")
	if err != nil {
		return nil, err
	}
	return decodeClusterProxies(file.Path, data)
}

// SetClusterProxy saves the proxy for a context binding; an empty URL removes it.
func SetClusterProxy(binding string, proxy ClusterProxy) error {
	file := clusterProxiesFile()
	if file.Path == "" {
		return os.ErrNotExist
	}
	// The write is bound to the revision it read, so another Radar (Desktop
	// and the CLI share this file) saving in between means reading again.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, revision, _, err := file.ReadSince("")
		if err != nil {
			return err
		}
		_, err = file.Update(context.Background(), revision, func(data []byte) ([]byte, error) {
			proxies, err := decodeClusterProxies(file.Path, data)
			if err != nil {
				return nil, err
			}
			if proxy.URL == "" {
				delete(proxies, binding)
			} else {
				proxies[binding] = proxy
			}
			return json.MarshalIndent(clusterProxyFile{Version: 1, Proxies: proxies}, "", "  ")
		})
		retry := errors.Is(err, config.ErrRevisionConflict) || errors.Is(err, errClusterProxiesBusy)
		if !retry || time.Now().After(deadline) {
			return err
		}
	}
}
