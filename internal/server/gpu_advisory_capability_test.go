package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestCapabilitiesReportGPUAdvisoryMode(t *testing.T) {
	previousConnection := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(previousConnection) })
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateDisconnected})
	k8s.Current().ResetPermissions()
	for env, want := range map[string][2]bool{"": {false, false}, "on": {true, false}, "validation": {true, true}} {
		t.Setenv("RADAR_GPU_ADVISORY", env)
		w := httptest.NewRecorder()
		(&Server{listenAddress: DefaultListenAddress}).handleCapabilities(w, httptest.NewRequest(http.MethodGet, "http://localhost:9280/api/capabilities", nil))
		var caps struct {
			GPUAdvisory           bool `json:"gpuAdvisory"`
			GPUAdvisoryValidation bool `json:"gpuAdvisoryValidation"`
			Features              struct {
				GPUAdvisory bool `json:"gpuAdvisory"`
			} `json:"features"`
		}
		if err := json.NewDecoder(w.Body).Decode(&caps); err != nil || w.Code != http.StatusOK {
			t.Fatalf("RADAR_GPU_ADVISORY=%q: %d %v", env, w.Code, err)
		}
		if caps.GPUAdvisory != want[0] || caps.GPUAdvisoryValidation != want[1] || !caps.Features.GPUAdvisory {
			t.Errorf("RADAR_GPU_ADVISORY=%q: caps = %+v, want gpuAdvisory=%v validation=%v", env, caps, want[0], want[1])
		}
	}
}
