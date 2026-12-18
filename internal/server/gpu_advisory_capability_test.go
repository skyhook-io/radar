package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestCapabilitiesAlwaysAdvertiseGPUAdvisory(t *testing.T) {
	previousConnection := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previousConnection) })
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateDisconnected})
	k8s.Current().ResetPermissions()
	w := httptest.NewRecorder()
	(&Server{listenAddress: DefaultListenAddress}).handleCapabilities(w, httptest.NewRequest(http.MethodGet, "http://localhost:9280/api/capabilities", nil))
	var caps struct {
		GPUAdvisory bool `json:"gpuAdvisory"`
		Features    struct {
			GPUAdvisory      bool `json:"gpuAdvisory"`
			GPUAdvisoryFleet bool `json:"gpuAdvisoryFleet"`
		} `json:"features"`
	}
	if err := json.NewDecoder(w.Body).Decode(&caps); err != nil || w.Code != http.StatusOK {
		t.Fatalf("capabilities: %d %v", w.Code, err)
	}
	if !caps.GPUAdvisory || !caps.Features.GPUAdvisory || !caps.Features.GPUAdvisoryFleet {
		t.Errorf("caps = %+v, want gpuAdvisory, features.gpuAdvisory, and features.gpuAdvisoryFleet all true", caps)
	}
}
