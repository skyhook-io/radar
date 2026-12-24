package server

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/skyhook-io/radar/internal/cloud"
)

//go:embed cloud_managed_page.html
var cloudManagedPageHTML string

var cloudManagedPageTemplate = template.Must(template.New("cloud-managed").Parse(cloudManagedPageHTML))

// cloudManagedAssets are the frontend files the page links to. The page is
// served at whatever path the request used (an Ingress may still route
// /radar/... here after Radar joined Radar Cloud with basePath cleared), so it
// links them relatively and they are matched by suffix.
var prefixOnly = regexp.MustCompile(`^/[A-Za-z0-9._-]+$`)

var cloudManagedAssets = []string{"images/radar/radar-icon.svg", "favicon.svg"}

// cloudManagedLink is the clusters page of the Hub this Radar joined, as
// guessed from its settings. The hosted Hub serves its API and its app from
// different origins; a self-hosted one usually serves both from its own. The
// page uses it only when the Hub's own frontend_url can't be read. An explicit
// RADAR_HUB_APP_URL names the Hub's frontend outright, so it wins.
func (c CloudConnectConfig) cloudManagedLink() string {
	if c.HubAppURLExplicit || c.JoinedHubOrigin == "" || sameHubOrigin(c.JoinedHubOrigin, c.HubAPIURL) {
		return cloud.ClustersURL(c.HubAppURL)
	}
	return cloud.ClustersURL(c.JoinedHubOrigin)
}

// hubName is what the page calls the Hub this Radar joins.
func (c CloudConnectConfig) hubName() string { return cloud.HubName(c.JoinedHubOrigin) }

// frontendLookup asks the joined Hub for its browser address, unless
// RADAR_HUB_APP_URL names it: then that address is the one people can reach.
func (c CloudConnectConfig) frontendLookup() func(context.Context) (string, bool) {
	if c.HubAppURLExplicit {
		return func(context.Context) (string, bool) { return "", false }
	}
	return cloud.HubFrontendURL
}

// cloudManagedView is what the page says for one join status.
type cloudManagedView struct {
	Title, Lead string
	// Said is the Hub's own reason, quoted under Lead.
	Said               string
	Next               string
	LinkURL, LinkLabel string
	// Latest adds the note that a reload shows the newest result.
	Latest bool
}

// cloudManagedViewFor words the page for st, naming the Hub hub ("Radar
// Cloud" or "Radar Hub"). It links to the Hub only where going there helps;
// clusters is that link.
func cloudManagedViewFor(st cloud.JoinStatus, clusters func() string, hub string) cloudManagedView {
	open := func(v cloudManagedView, label string) cloudManagedView {
		v.LinkURL, v.LinkLabel = clusters(), label
		return v
	}
	const retries = "Radar checks again every 10 minutes."
	switch st.Phase {
	case cloud.JoinJoined:
		return open(cloudManagedView{
			Title: "Radar for this cluster is in " + hub,
			Lead:  "This cluster is connected to " + hub + ", so Radar opens there instead of at this address.",
		}, "Open "+hub)
	case cloud.JoinPendingApproval:
		return open(cloudManagedView{
			Title:  "Waiting for approval in " + hub,
			Lead:   "This cluster asked to join " + hub + ". An owner of your " + hub + " organization needs to approve it on the Clusters page.",
			Next:   "Once they do, Radar for this cluster opens in " + hub + ".",
			Latest: true,
		}, "Open the Clusters page")
	case cloud.JoinKeyRejected:
		return open(cloudManagedView{
			Title:  hub + " doesn't accept this cluster's key",
			Lead:   "This cluster can't join with the enrollment key in the Radar settings.",
			Next:   "Put a current key in the Radar settings, wherever Radar was installed from. Owners find keys on the Enrollment keys page in " + hub + ".",
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinServiceAccountTokenRejected:
		v := serviceAccountTokenRefusalView(st.Refusal, hub)
		if st.HubMessage != "" {
			v.Lead = "This cluster joins with its own ServiceAccount token, not a key. " + hub + " refused to let it join and said:"
			v.Said = st.HubMessage
			v.Next = "Radar keeps trying."
		}
		// Only an owner's removal and let back in fixes a taken identity.
		// Everything else is fixed in the cluster or in the Hub's own
		// settings, not its pages.
		if st.Refusal == cloud.RefusalIdentityTaken {
			return open(v, "Open "+hub)
		}
		return v
	case cloud.JoinTokenRejected:
		return open(cloudManagedView{
			Title:  hub + " doesn't accept this cluster's token",
			Lead:   "The cluster token in the Radar settings may have been rotated or revoked.",
			Next:   "Put a current token in the Radar settings, then restart Radar. It reads the token only when it starts.",
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinUnreachable:
		host := st.Host
		if host == "" {
			host = "the " + hub + " address"
		}
		if st.UntrustedCert {
			next := "If a proxy or a private certificate authority sits in front of " + hub + ", add its CA certificate to the Radar settings (cloud.caBundle)."
			if st.TokenMode {
				next = "If a proxy or a private certificate authority sits in front of " + hub + ", connect this cluster with an enrollment key instead of a token, and add the CA certificate to the Radar settings (cloud.caBundle)."
			}
			return cloudManagedView{
				Title:  "This cluster can't reach " + hub,
				Lead:   "Radar reached " + host + " from this cluster but doesn't trust its certificate.",
				Next:   next,
				Latest: true,
			}
		}
		return cloudManagedView{
			Title:  "This cluster can't reach " + hub,
			Lead:   "Radar can't connect to " + host + " from this cluster.",
			Next:   "Check that this cluster allows outbound connections to " + host + ". Radar keeps trying.",
			Latest: true,
		}
	case cloud.JoinRemoved:
		return open(cloudManagedView{
			Title:  "This cluster was removed from " + hub,
			Lead:   "Radar doesn't open for it in " + hub + ", or at this address while its " + hub + " settings are in place.",
			Next:   "An owner can let it back in under Settings > Enrollment keys in " + hub + ", and Radar joins again within 10 minutes. To use Radar at this address instead, remove its " + hub + " settings wherever Radar was installed from.",
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinPlanLimit:
		return open(cloudManagedView{
			Title:  hub + " has no room for this cluster",
			Lead:   "Your organization reached a limit of its " + hub + " plan or license, so this cluster can't join.",
			Next:   "An owner can upgrade the plan or remove a cluster in " + hub + ". " + retries,
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinKeyFull:
		return open(cloudManagedView{
			Title:  "This cluster's key is at its cluster limit",
			Lead:   "The enrollment key in the Radar settings already added as many clusters as it may, so this cluster can't join.",
			Next:   "An owner can raise the limit on the Enrollment keys page in " + hub + ". " + retries,
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinRefused:
		lead, next := refusalWording(st.Refusal, hub)
		return open(cloudManagedView{
			Title:  "This cluster hasn't joined " + hub + " yet",
			Lead:   lead,
			Next:   next,
			Latest: true,
		}, "Open "+hub)
	case cloud.JoinStopped:
		return cloudManagedView{
			Title: "Radar stopped trying to join " + hub,
			Lead:  "Radar can't join " + hub + " with the settings it was started with.",
			Next:  "The Radar log says what to fix.",
		}
	default:
		return open(cloudManagedView{
			Title:  "Connecting this cluster to " + hub,
			Lead:   "Radar for this cluster runs through " + hub + ", so it doesn't open at this address. It hasn't finished connecting yet.",
			Latest: true,
		}, "Open "+hub)
	}
}

// serviceAccountTokenRefusalView words a refused ServiceAccount token join for a
// Hub that sent no reason of its own.
func serviceAccountTokenRefusalView(r cloud.JoinRefusal, hub string) cloudManagedView {
	const (
		joins       = "This cluster joins with its own ServiceAccount token, not a key"
		keepsTrying = "Radar keeps trying."
	)
	title := hub + " doesn't let this cluster join"
	v := cloudManagedView{Title: title, Latest: true}
	switch r {
	case "":
		v.Title = hub + " doesn't accept this cluster's ServiceAccount token"
		v.Lead = joins + ", and " + hub + " refused the token."
		v.Next = "Check that cloud.hubURL in the Radar settings is the address " + hub + " is served on. Then ask whoever runs " + hub + " to check that Cluster API join is on and accepts this cluster. " + keepsTrying
	case cloud.RefusalIdentityTaken:
		v.Lead = joins + ". " + hub + " already has a cluster with this identity that this Radar may not take over."
		v.Next = "An owner can remove that cluster in " + hub + ", then let it back in under Settings > Enrollment keys. This Radar then joins as a new cluster."
	case cloud.RefusalTokenBeforeCutoff:
		v.Lead = joins + ". " + hub + " refuses its current token because the cluster was removed or let back in after the token was issued."
		v.Next = "Radar tries again once Kubernetes gives it a new token, which can take several minutes. To try now, restart Radar's pod."
	case cloud.RefusalJoinNotSetUp:
		v.Lead = joins + ". Cluster API join isn't fully set up in " + hub + "."
		v.Next = "Ask whoever runs " + hub + " to finish its Cluster API join settings. " + keepsTrying
	case cloud.RefusalTokenFile:
		v.Title = "Radar can't read this cluster's ServiceAccount token"
		v.Lead = joins + ". Radar couldn't read that token from the file Kubernetes mounts in its pod, so it hasn't asked " + hub + " yet."
		v.Next = "The Radar log names the file and what is wrong with it. Check the pod's projected serviceAccountToken volume, which comes from cloud.enrollment.serviceAccountToken in the Radar settings. " + keepsTrying
	case cloud.RefusalJoinOff:
		v.Lead = joins + ". " + hub + " doesn't take ServiceAccount tokens at this address: Cluster API join is off there, or that version of " + hub + " doesn't have it."
		v.Next = "Check that cloud.hubURL in the Radar settings is the address " + hub + " is served on. If it is, ask whoever runs " + hub + " to turn on Cluster API join. " + keepsTrying
	default:
		v.Lead = joins + ". " + hub + " refused to let it join without saying why."
		v.Next = "The Radar log has the details. " + keepsTrying
	}
	return v
}

func refusalWording(r cloud.JoinRefusal, hub string) (lead, next string) {
	const keepsTrying = "Radar keeps trying."
	switch r {
	case cloud.RefusalHubNotReady:
		return hub + " isn't ready to add clusters yet: no one has signed in to create its organization.", keepsTrying
	case cloud.RefusalAlreadyConnected:
		return "Another Radar with this cluster's identity is connected to " + hub + " right now.", "If Radar just restarted, this clears within about two minutes. " + keepsTrying
	case cloud.RefusalRateLimited:
		return hub + " is limiting join requests from this cluster for now.", keepsTrying
	case cloud.RefusalNoAgentAddress:
		return hub + " has no address clusters can connect to right now.", keepsTrying
	case cloud.RefusalClusterIdentity:
		return "Radar can't read this cluster's identity from Kubernetes yet.", "The Radar log has the details. " + keepsTrying
	case cloud.RefusalHubError:
		return hub + " had an error accepting this cluster.", keepsTrying
	default:
		return hub + " gave an answer Radar can't use.", "The Radar log has the details. " + keepsTrying
	}
}

// cloudManagedPage answers browsers that reach a Cloud-mode Radar directly,
// through an Ingress left on or a port-forward. The application itself is only
// served over the Radar Cloud tunnel, so this page says where things stand
// with Radar Cloud and where to open Radar instead. It is rendered per request
// from status. It shows nothing about the cluster beyond that, so it is safe
// without sign-in.
//
// hub is the Hub's name; frontendURL is its browser address; fallbackLink is
// used when that can't be read.
func cloudManagedPage(status func() cloud.JoinStatus, hub string, frontendURL func(context.Context) (string, bool), fallbackLink string, assets fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		// A Radar tab left open under /radar when the cluster joined: its UI
		// reloads on a 401 without an auth mode, which lands it on this page.
		if strings.Contains(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "This Radar runs through " + hub + "."})
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if assets != nil {
			for _, name := range cloudManagedAssets {
				if r.URL.Path == "/"+name || strings.HasSuffix(r.URL.Path, "/"+name) {
					data, err := fs.ReadFile(assets, name)
					if err != nil {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "image/svg+xml")
					w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
					_, _ = w.Write(data)
					return
				}
			}
		}
		// The page's links are relative, so /radar must become /radar/ or they
		// would resolve outside the prefix the Ingress routes here.
		// Only plain names: a backslash could make the target another host.
		if prefixOnly.MatchString(r.URL.Path) {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusFound)
			return
		}
		// Links send people to the Clusters page, not to this cluster's own
		// page: Radar Cloud does not switch to the cluster's organization, so
		// a person signed in to another one would land on "not available".
		clusters := func() string {
			if origin, ok := frontendURL(r.Context()); ok {
				return cloud.ClustersURL(origin)
			}
			return fallbackLink
		}
		var page bytes.Buffer
		if err := cloudManagedPageTemplate.Execute(&page, cloudManagedViewFor(status(), clusters, hub)); err != nil {
			log.Printf("[cloud] Failed to render the Radar Cloud page: %v", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		_, _ = w.Write(page.Bytes())
	})
}
