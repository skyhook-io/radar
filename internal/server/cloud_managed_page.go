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
// page uses it only when the Hub's own frontend_url can't be read.
func (c CloudConnectConfig) cloudManagedLink() string {
	if c.JoinedHubOrigin == "" || sameHubOrigin(c.JoinedHubOrigin, c.HubAPIURL) {
		return cloud.ClustersURL(c.HubAppURL)
	}
	return cloud.ClustersURL(c.JoinedHubOrigin)
}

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
	Title, Lead, Next  string
	LinkURL, LinkLabel string
	// Latest adds the note that a reload shows the newest result.
	Latest bool
}

// cloudManagedViewFor words the page for st. It links to Radar Cloud only
// where going there helps; clusters is that link.
func cloudManagedViewFor(st cloud.JoinStatus, clusters func() string) cloudManagedView {
	open := func(v cloudManagedView, label string) cloudManagedView {
		v.LinkURL, v.LinkLabel = clusters(), label
		return v
	}
	const retries = "Radar checks again every 10 minutes."
	switch st.Phase {
	case cloud.JoinJoined:
		return open(cloudManagedView{
			Title: "Radar for this cluster is in Radar Cloud",
			Lead:  "This cluster is connected to Radar Cloud, so Radar opens there instead of at this address.",
		}, "Open Radar Cloud")
	case cloud.JoinPendingApproval:
		return open(cloudManagedView{
			Title:  "Waiting for approval in Radar Cloud",
			Lead:   "This cluster asked to join Radar Cloud. An owner of your Radar Cloud organization needs to approve it on the Clusters page.",
			Next:   "Once they do, Radar for this cluster opens in Radar Cloud.",
			Latest: true,
		}, "Open the Clusters page")
	case cloud.JoinKeyRejected:
		return open(cloudManagedView{
			Title:  "Radar Cloud doesn't accept this cluster's key",
			Lead:   "This cluster can't join with the enrollment key in the Radar settings.",
			Next:   "Put a current key in the Radar settings, wherever Radar was installed from. Owners find keys on the Enrollment keys page in Radar Cloud.",
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinTokenRejected:
		return open(cloudManagedView{
			Title:  "Radar Cloud doesn't accept this cluster's token",
			Lead:   "The cluster token in the Radar settings may have been rotated or revoked.",
			Next:   "Put a current token in the Radar settings, then restart Radar. It reads the token only when it starts.",
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinUnreachable:
		host := st.Host
		if host == "" {
			host = "the Radar Cloud address"
		}
		if st.UntrustedCert {
			next := "If a proxy or a private certificate authority sits in front of Radar Cloud, add its CA certificate to the Radar settings (cloud.caBundle)."
			if st.TokenMode {
				next = "If a proxy or a private certificate authority sits in front of Radar Cloud, connect this cluster with an enrollment key instead of a token, and add the CA certificate to the Radar settings (cloud.caBundle)."
			}
			return cloudManagedView{
				Title:  "This cluster can't reach Radar Cloud",
				Lead:   "Radar reached " + host + " from this cluster but doesn't trust its certificate.",
				Next:   next,
				Latest: true,
			}
		}
		return cloudManagedView{
			Title:  "This cluster can't reach Radar Cloud",
			Lead:   "Radar can't connect to " + host + " from this cluster.",
			Next:   "Check that this cluster allows outbound connections to " + host + ". Radar keeps trying.",
			Latest: true,
		}
	case cloud.JoinRemoved:
		return open(cloudManagedView{
			Title:  "This cluster was removed from Radar Cloud",
			Lead:   "Radar doesn't open for it in Radar Cloud, or at this address while its Radar Cloud settings are in place.",
			Next:   "An owner can let it back in under Settings > Enrollment keys in Radar Cloud, and Radar joins again within 10 minutes. To use Radar at this address instead, remove its Radar Cloud settings wherever Radar was installed from.",
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinPlanLimit:
		return open(cloudManagedView{
			Title:  "Radar Cloud has no room for this cluster",
			Lead:   "Your organization reached the cluster limit of its Radar Cloud plan or license, so this cluster can't join.",
			Next:   "An owner can upgrade the plan or remove a cluster in Radar Cloud. " + retries,
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinKeyFull:
		return open(cloudManagedView{
			Title:  "This cluster's key is at its cluster limit",
			Lead:   "The enrollment key in the Radar settings already added as many clusters as it may, so this cluster can't join.",
			Next:   "An owner can raise the limit on the Enrollment keys page in Radar Cloud. " + retries,
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinRefused:
		lead, next := refusalWording(st.Refusal)
		return open(cloudManagedView{
			Title:  "This cluster hasn't joined Radar Cloud yet",
			Lead:   lead,
			Next:   next,
			Latest: true,
		}, "Open Radar Cloud")
	case cloud.JoinStopped:
		return cloudManagedView{
			Title: "Radar stopped trying to join Radar Cloud",
			Lead:  "Radar can't join Radar Cloud with the settings it was started with.",
			Next:  "The Radar log says what to fix.",
		}
	default:
		return open(cloudManagedView{
			Title:  "Connecting this cluster to Radar Cloud",
			Lead:   "Radar for this cluster runs through Radar Cloud, so it doesn't open at this address. It hasn't finished connecting yet.",
			Latest: true,
		}, "Open Radar Cloud")
	}
}

func refusalWording(r cloud.JoinRefusal) (lead, next string) {
	const keepsTrying = "Radar keeps trying."
	switch r {
	case cloud.RefusalHubNotReady:
		return "Radar Cloud isn't ready to add clusters yet: no one has signed in to create its organization.", keepsTrying
	case cloud.RefusalAlreadyConnected:
		return "Another Radar with this cluster's identity is connected to Radar Cloud right now.", "If Radar just restarted, this clears within about two minutes. " + keepsTrying
	case cloud.RefusalRateLimited:
		return "Radar Cloud is limiting join requests from this cluster for now.", keepsTrying
	case cloud.RefusalNoAgentAddress:
		return "Radar Cloud has no address clusters can connect to right now.", keepsTrying
	case cloud.RefusalClusterIdentity:
		return "Radar can't read this cluster's identity from Kubernetes yet.", "The Radar log has the details. " + keepsTrying
	case cloud.RefusalHubError:
		return "Radar Cloud had an error accepting this cluster.", keepsTrying
	default:
		return "Radar Cloud gave an answer Radar can't use.", "The Radar log has the details. " + keepsTrying
	}
}

// cloudManagedPage answers browsers that reach a Cloud-mode Radar directly,
// through an Ingress left on or a port-forward. The application itself is only
// served over the Radar Cloud tunnel, so this page says where things stand
// with Radar Cloud and where to open Radar instead. It is rendered per request
// from status. It shows nothing about the cluster beyond that, so it is safe
// without sign-in.
//
// frontendURL is the Hub's browser address; fallbackLink is used when it
// can't be read.
func cloudManagedPage(status func() cloud.JoinStatus, frontendURL func(context.Context) (string, bool), fallbackLink string, assets fs.FS) http.Handler {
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
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "This Radar runs through Radar Cloud."})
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
		if err := cloudManagedPageTemplate.Execute(&page, cloudManagedViewFor(status(), clusters)); err != nil {
			log.Printf("[cloud] Failed to render the Radar Cloud page: %v", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		_, _ = w.Write(page.Bytes())
	})
}
