package server

import (
	"net/http"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	corev1 "k8s.io/api/core/v1"
)

// registryAccess determines which registry credentials the caller may use when
// inspecting a Pod's images, matching image inspection's per-mode rules:
//   - Auth enabled, no user in context: fail closed (no credentials).
//   - Auth disabled, local loopback UI: Radar's own ambient credentials plus any
//     cached Docker-config pull Secrets named by the Pod.
//   - Auth disabled, in-cluster or shared listener: no ambient Radar
//     credentials; only cached Docker-config pull Secrets named by the Pod.
//   - Auth enabled, signed-in user: requires `get pods` in the Pod's namespace;
//     grants Radar's ambient credentials and all of the Pod's cached pull
//     Secrets when the user also has `create pods/exec` in the namespace,
//     otherwise only pull Secrets the user can individually `get`.
func (s *Server) registryAccess(r *http.Request, cache *k8s.ResourceCache, pod *corev1.Pod) images.RegistryAccess {
	access := images.RegistryAccess{}
	user := auth.UserFromContext(r.Context())
	switch {
	case user == nil:
		if s.authConfig.Enabled() {
			return access
		}
		access.RadarCredentials = !k8s.IsInCluster() && !s.sharedListener()
	default:
		if allowed, checked := s.imagePodReadDecision(r, pod.Namespace); !allowed || !checked {
			return access
		}
		allowed, checked := s.imageExecDecision(r, pod.Namespace)
		access.RadarCredentials = allowed && checked
	}
	for _, secret := range podPullSecrets(cache, pod) {
		if user != nil && !access.RadarCredentials {
			if allowed, checked := s.imagePullSecretDecision(r, pod.Namespace, secret.Name); !allowed || !checked {
				continue
			}
		}
		access.PullSecrets = append(access.PullSecrets, secret)
	}
	return access
}

// workloadSourceRegistryAccess is the credential rule for the workload source
// read. That read downloads only manifests, the image config and provenance,
// and returns repository and commit values, never file contents, so a
// signed-in user who can `get` the Pod may use Radar's own credentials and all
// of the Pod's cached pull Secrets for it. Image inspection keeps
// registryAccess's stricter rule because it reads the image's files. Without a
// signed-in user the rules are registryAccess's: a shared listener never uses
// Radar's own credentials.
func (s *Server) workloadSourceRegistryAccess(r *http.Request, cache *k8s.ResourceCache, pod *corev1.Pod) images.RegistryAccess {
	if auth.UserFromContext(r.Context()) == nil {
		return s.registryAccess(r, cache, pod)
	}
	if allowed, checked := s.imagePodReadDecision(r, pod.Namespace); !allowed || !checked {
		return images.RegistryAccess{}
	}
	return images.RegistryAccess{RadarCredentials: true, PullSecrets: podPullSecrets(cache, pod)}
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
