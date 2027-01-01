package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/skyhook-io/radar/internal/argocd"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/loki"
	"github.com/skyhook-io/radar/internal/opencost"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/prom"
)

type localConnectionResponse struct {
	Profiles    map[config.Integration]connections.ProfileView `json:"profiles"`
	Connections []connections.StoredSettingsView               `json:"connections"`
	Connected   bool                                           `json:"connected"`
	Checked     bool                                           `json:"checked"`
	Error       string                                         `json:"error,omitempty"`
}

func (s *Server) requireLocalConnections(w http.ResponseWriter) bool {
	if s.configManagement() != "local" || s.localConnections == nil || s.integrationRuntime == nil {
		s.writeError(w, http.StatusForbidden, "Saved connections are available only in local CLI and Desktop Radar. Change this installation's integrations through its operator configuration.")
		return false
	}
	return true
}

func (s *Server) localConnectionViews(target k8s.ProfileTarget) map[config.Integration]connections.ProfileView {
	views := map[config.Integration]connections.ProfileView{}
	for kind, selection := range s.localConnections.ResolveAll(target, true) {
		views[kind] = selection.View
	}
	return views
}

func (s *Server) readLocalConnectionViews() map[config.Integration]connections.ProfileView {
	target, err := k8s.CurrentProfileTarget()
	views := s.localConnectionViews(target)
	if err != nil {
		for kind, view := range views {
			view.State, view.Error, view.Legacy = "error", err.Error(), nil
			views[kind] = view
		}
	}
	return views
}

func (s *Server) fillConnectionCatalog(response *localConnectionResponse) error {
	var err error
	response.Connections, err = s.localConnections.Catalog()
	return err
}

func (s *Server) handleLocalConnections(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalConnections(w) {
		return
	}
	response := localConnectionResponse{Profiles: s.readLocalConnectionViews()}
	if err := s.fillConnectionCatalog(&response); err != nil {
		s.connectionError(w, err)
		return
	}
	s.writeJSON(w, response)
}

func (s *Server) handleUpdateLocalConnection(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalConnections(w) {
		return
	}
	var request connections.Update
	if err := decodeBoundedJSONBody(w, r, 256*1024, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "saved connection request is too large")
			return
		}
		s.writeError(w, http.StatusBadRequest, "invalid saved connection request")
		return
	}
	// Metadata actions touch no active connection, so they need neither the
	// cluster configuration lock nor a connected context.
	metadata := request.Action == "forget" || request.Action == "dismiss_previous_notice"
	response := localConnectionResponse{}
	var pending connections.Pending
	var build *k8s.Connection
	var edit connectionruntime.Edit
	var probe func(context.Context) error
	prepare := func() error {
		build = k8s.BoundOrCurrent(r.Context())
		target, err := k8s.ProfileTargetFor(build)
		if err != nil && !metadata {
			return err
		}
		pending, err = s.localConnections.Prepare(target, request)
		if err != nil {
			return err
		}
		if !metadata {
			var rebuild []config.Integration
			switch {
			case request.Action == "reconfirm":
				rebuild = request.Kinds
			case pending.Probe:
				rebuild = []config.Integration{request.Kind}
			}
			edit = s.integrationRuntime.PrepareProfiles(build, target, pending.Selected, rebuild...)
		}
		if !pending.Probe {
			return nil
		}
		offline := edit.Set().Cost == nil
		switch request.Kind {
		case config.IntegrationArgoCD:
			candidate := *pending.Candidate.Settings.ArgoCD
			if candidate.URL != "" || !offline {
				probe = argocd.PrepareCandidateFor(build, false, target.Binding, candidate)
			}
		case config.IntegrationCost:
			candidate := connectionruntime.CostConfig(connections.Selection{Bundle: pending.Candidate}, target)
			if candidate.URL != "" || !offline {
				probe, err = opencost.PrepareCandidateFor(build, false, candidate)
				if offline && errors.Is(err, opencost.ErrKubecostClusterID) {
					response.Error = "Saved, but Radar could not verify Kubecost without this cluster's ID. Connect to Kubernetes to check the cost source."
					err = nil
				}
			}
		}
		return err
	}
	err := prepare()
	if err != nil {
		edit.Discard()
		s.connectionError(w, err)
		return
	}
	if probe != nil {
		timeout := 12 * time.Second
		if request.Kind == config.IntegrationCost {
			timeout = costSourceApplyTimeout
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		err = probe(ctx)
		cancel()
		if err != nil {
			// Backends and proxies can echo the rejected credential in their error body.
			detail := prom.RedactURLs(err.Error())
			secret := ""
			if c := pending.Candidate.Settings.ArgoCD; c != nil {
				secret = c.Token
			} else if c := pending.Candidate.Settings.Kubecost; c != nil {
				secret = c.APIKey
			}
			if secret != "" {
				detail = strings.ReplaceAll(detail, secret, "<redacted>")
			}
			log.Printf("[connections] %s candidate check failed: %s", request.Kind, sanitizeForLog(detail))
			message := "Argo CD connection check failed; check its URL, network access and TLS settings. The previous connection is unchanged"
			if request.Kind == config.IntegrationArgoCD && pending.Candidate.Settings.ArgoCD.URL == "" {
				message = "Argo CD connection check failed; Radar could not find or reach argocd-server in this cluster. Check that it is installed and that your kubeconfig user can port-forward to it, or enter its URL. The previous connection is unchanged"
			}
			if request.Kind == config.IntegrationCost {
				message = kubecostConnectionGuidance(err, pending.Candidate.Settings.Kubecost.APIKey != "")
			}
			if errors.Is(err, argocd.ErrTokenRequiresURL) {
				message = "Argo CD token requires an explicit server URL; enter the trusted server URL or remove the token. The previous connection is unchanged"
			} else if errors.Is(err, argocd.ErrTokenInvalid) {
				message = "Argo CD rejected the token; the previous connection is unchanged"
			}
			edit.Discard()
			s.connectionError(w, errors.New(message))
			return
		}
		response.Connected, response.Checked = true, true
	}
	commit := func() error {
		target, targetErr := k8s.ProfileTargetFor(build)
		if !metadata && (targetErr != nil || !target.Same(pending.Target)) {
			return config.ErrProfileConflict
		}
		return s.localConnections.Commit(r.Context(), pending)
	}
	if metadata {
		err = commit()
	} else {
		err = edit.Commit(commit)
	}
	if err != nil {
		s.connectionError(w, err)
		return
	}
	selection := pending.Selected[request.Kind]
	var probeClient *prometheuspkg.Client
	var isolatedProbe bool
	if pending.Probe && request.Kind == config.IntegrationMetrics && selection.Err == nil {
		if edit.Set().Metrics != nil {
			probeClient = edit.Set().Metrics
		} else if settings := selection.Settings.Prometheus; settings != nil && settings.URL != "" {
			probeClient = prometheuspkg.NewClient(nil, nil, selection.View.Target.Context, nil, false, nil)
			probeClient.Configure(settings.URL, settings.Headers)
			isolatedProbe = true
			defer probeClient.Close()
		}
	}
	var lokiClient *loki.Client
	if pending.Probe && request.Kind == config.IntegrationLoki && selection.Err == nil {
		lokiClient = edit.Set().Loki
	}
	response.Profiles = s.readLocalConnectionViews()
	if err := s.fillConnectionCatalog(&response); err != nil {
		s.connectionError(w, err)
		return
	}
	if probeClient != nil {
		response.Checked = true
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		_, _, err := probeClient.EnsureConnected(ctx)
		response.Connected = err == nil
		if err != nil {
			log.Printf("[connections] Saved metrics connection check failed: %s", sanitizeForLog(prom.RedactURLs(err.Error())))
			response.Error = "Saved, but the metrics backend could not be reached. Check its URL, authentication, network access and TLS configuration."
		}
		current, err := k8s.CurrentProfileTarget()
		if err != nil || !current.Same(selection.View.Target) ||
			(!isolatedProbe && connectionruntime.SetFor(build).Metrics != probeClient) ||
			!reflect.DeepEqual(selection.Settings, s.localConnections.Resolve(current, request.Kind, false).Settings) {
			response.Connected = false
			response.Error = "Settings changed during the connection check; reload Settings for the current connection"
		}
	} else if lokiClient != nil {
		response.Checked = true
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		err := lokiClient.EnsureConnected(ctx)
		response.Connected = err == nil
		if errors.Is(err, context.DeadlineExceeded) {
			// Discovery is still running; Settings' status shows how it ends.
			response.Checked = false
		} else if err != nil {
			log.Printf("[connections] Saved Loki connection check failed: %s", sanitizeForLog(err.Error()))
			response.Error = "Saved, but Loki could not be reached. Check its URL, headers and network access."
			if l := selection.Settings.Loki; l == nil || l.URL == "" {
				response.Error = "Saved, but Radar couldn't find or reach Loki in this cluster. Settings shows why; enter Loki's URL to skip discovery."
			}
		}
		current, err := k8s.CurrentProfileTarget()
		if err != nil || !current.Same(selection.View.Target) || connectionruntime.SetFor(build).Loki != lokiClient ||
			!reflect.DeepEqual(selection.Settings, s.localConnections.Resolve(current, request.Kind, false).Settings) {
			response.Connected = false
			response.Error = "Settings changed during the connection check; reload Settings for the current connection"
		}
	} else if selection.Err != nil {
		response.Error = selection.View.Error
	}
	s.writeJSON(w, response)
}

func (s *Server) connectionError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, config.ErrProfileConflict) || errors.Is(err, config.ErrProfileBusy) || errors.Is(err, k8s.ErrContextConfigurationBusy) {
		status = http.StatusConflict
	}
	var pathError *os.PathError
	var linkError *os.LinkError
	var errno syscall.Errno
	if errors.As(err, &pathError) || errors.As(err, &linkError) || errors.As(err, &errno) {
		status = http.StatusInternalServerError
		log.Printf("[connections] Failed to access local settings: %v", prom.RedactURLs(err.Error()))
	}
	s.writeError(w, status, prom.RedactURLs(connections.LocalSettingsMessage(err)))
}

func (s *Server) integrationCommitError(w http.ResponseWriter, integration string, err error) {
	if errors.Is(err, config.ErrProfileConflict) || errors.Is(err, config.ErrProfileBusy) || errors.Is(err, k8s.ErrContextConfigurationBusy) {
		s.connectionError(w, err)
		return
	}
	message := prom.RedactURLs(err.Error())
	log.Printf("[config] Failed to persist %s configuration: %s", integration, message)
	s.writeError(w, http.StatusInternalServerError, message)
}

func (s *Server) refreshIntegrationProfiles(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.integrationRuntime != nil {
			s.integrationRuntime.RefreshProfiles()
		}
		next.ServeHTTP(w, r)
	})
}
