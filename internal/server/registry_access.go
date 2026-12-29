package server

import (
	"context"
	"net/http"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	corev1 "k8s.io/api/core/v1"
)

// WorkloadSourcePolicy carries the server's authentication and listener scope
// into mounted handlers (such as MCP) that enforce the same registry credential
// and network-guard policy as REST.
type WorkloadSourcePolicy struct {
	RequiresIdentity bool
	CollectFacts     resourceactions.FactsCollector
	AuthEnabled      bool
	SharedListener   bool
}

type workloadSourcePolicyKey struct{}

// WithWorkloadSourcePolicy attaches policy to ctx.
func WithWorkloadSourcePolicy(ctx context.Context, policy WorkloadSourcePolicy) context.Context {
	return context.WithValue(ctx, workloadSourcePolicyKey{}, policy)
}

// WorkloadSourcePolicyFromContext retrieves the server policy attached by
// Server when mounting handlers, if present.
func WorkloadSourcePolicyFromContext(ctx context.Context) (WorkloadSourcePolicy, bool) {
	p, ok := ctx.Value(workloadSourcePolicyKey{}).(WorkloadSourcePolicy)
	return p, ok
}

func (s *Server) wrapMCPHandler(h http.Handler) http.Handler {
	wrapped := s.refreshIntegrationProfiles(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithWorkloadSourcePolicy(r.Context(), WorkloadSourcePolicy{
			AuthEnabled:      s.authConfig.Enabled(),
			RequiresIdentity: s.requiresAuthenticatedIdentity(r),
			CollectFacts:     s.previewFactsCollector(r),
			SharedListener:   s.sharedListener() || cloud.IsAuthenticatedTunnelRequest(r.Context()),
		})
		wrapped.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RegistryAccessChecks supplies caller-scoped permission checks for
// ResolveRegistryAccess.
type RegistryAccessChecks struct {
	UserPresent    bool
	AuthEnabled    bool
	SharedListener bool
	// MetadataOnly marks a read that fetches only manifests, the image config
	// and provenance and returns repository and commit values, never file
	// contents (the workload source read). A signed-in user who can `get` the
	// Pod may then use Radar's own credentials and all of the Pod's cached pull
	// Secrets.
	MetadataOnly     bool
	CanGetPods       func(namespace string) (bool, bool)
	CanExecPods      func(namespace string) (bool, bool)
	CanGetPullSecret func(namespace, secretName string) (bool, bool)
}

// ResolveRegistryAccess determines which registry credentials the caller may use
// when reading a Pod's images:
//   - Auth enabled, no user in context: fail closed (no credentials).
//   - Auth disabled, local loopback UI: Radar's own ambient credentials plus any
//     cached Docker-config pull Secrets named by the Pod.
//   - Auth disabled, in-cluster or shared listener: no ambient Radar
//     credentials; only cached Docker-config pull Secrets named by the Pod.
//   - Auth enabled, signed-in user: requires `get pods` in the Pod's namespace.
//     A MetadataOnly read then gets Radar's ambient credentials and all of the
//     Pod's cached pull Secrets. Image inspection, which reads file contents,
//     gets them only when the user also has `create pods/exec` in the
//     namespace, otherwise only pull Secrets the user can individually `get`.
func ResolveRegistryAccess(cache *k8s.ResourceCache, pod *corev1.Pod, checks RegistryAccessChecks) images.RegistryAccess {
	access := images.RegistryAccess{}
	if cache == nil || pod == nil {
		return access
	}
	switch {
	case !checks.UserPresent:
		if checks.AuthEnabled {
			return access
		}
		access.RadarCredentials = !k8s.RunsAsServer() && !checks.SharedListener
	default:
		if checks.CanGetPods == nil {
			return access
		}
		if allowed, checked := checks.CanGetPods(pod.Namespace); !allowed || !checked {
			return access
		}
		if checks.MetadataOnly {
			access.RadarCredentials = true
		} else if checks.CanExecPods != nil {
			allowed, checked := checks.CanExecPods(pod.Namespace)
			access.RadarCredentials = allowed && checked
		}
	}
	for _, secret := range podPullSecrets(cache, pod) {
		if checks.UserPresent && !access.RadarCredentials {
			if checks.CanGetPullSecret == nil {
				continue
			}
			if allowed, checked := checks.CanGetPullSecret(pod.Namespace, secret.Name); !allowed || !checked {
				continue
			}
		}
		access.PullSecrets = append(access.PullSecrets, secret)
	}
	return access
}

// podPullSecrets returns the Docker-config pull Secrets the Pod names that are
// held in Radar's cache.
func podPullSecrets(cache *k8s.ResourceCache, pod *corev1.Pod) []*corev1.Secret {
	var secrets []*corev1.Secret
	for _, ref := range pod.Spec.ImagePullSecrets {
		if ref.Name == "" {
			continue
		}
		obj, found, _ := cache.ReadableObject("secrets", pod.Namespace, ref.Name)
		if !found {
			continue
		}
		secret := obj.(*corev1.Secret)
		if secret.Type != corev1.SecretTypeDockerConfigJson {
			continue
		}
		secrets = append(secrets, secret)
	}
	return secrets
}

func (s *Server) registryAccessChecks(r *http.Request, metadataOnly bool) RegistryAccessChecks {
	return RegistryAccessChecks{
		UserPresent:    auth.UserFromContext(r.Context()) != nil,
		AuthEnabled:    s.authConfig.Enabled(),
		SharedListener: s.sharedListener() || cloud.IsAuthenticatedTunnelRequest(r.Context()),
		MetadataOnly:   metadataOnly,
		CanGetPods: func(namespace string) (bool, bool) {
			return s.imagePodReadDecision(r, namespace)
		},
		CanExecPods: func(namespace string) (bool, bool) {
			return s.imageExecDecision(r, namespace)
		},
		CanGetPullSecret: func(namespace, secretName string) (bool, bool) {
			return s.imagePullSecretDecision(r, namespace, secretName)
		},
	}
}

func (s *Server) registryAccess(r *http.Request, cache *k8s.ResourceCache, pod *corev1.Pod) images.RegistryAccess {
	return ResolveRegistryAccess(cache, pod, s.registryAccessChecks(r, false))
}

// workloadSourceRegistryAccess is the credential rule for the workload source
// read (see RegistryAccessChecks.MetadataOnly).
func (s *Server) workloadSourceRegistryAccess(r *http.Request, cache *k8s.ResourceCache, pod *corev1.Pod) images.RegistryAccess {
	return ResolveRegistryAccess(cache, pod, s.registryAccessChecks(r, true))
}
