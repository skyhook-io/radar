package server

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"html/template"
	"io/fs"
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

// cloudManagedLink is the clusters page of the Hub this Radar joined. The
// hosted Hub serves its API and its app from different origins; a self-hosted
// one serves both from its own.
func (c CloudConnectConfig) cloudManagedLink() string {
	if c.JoinedHubOrigin == "" || sameHubOrigin(c.JoinedHubOrigin, c.HubAPIURL) {
		return cloud.ClustersURL(c.HubAppURL)
	}
	return cloud.ClustersURL(c.JoinedHubOrigin)
}

// cloudManagedPage answers browsers that reach a Cloud-mode Radar directly,
// through an Ingress left on or a port-forward. The application itself is only
// served over the Radar Cloud tunnel, so this page says where to open it
// instead. It shows nothing about the cluster, so it is safe without sign-in.
func cloudManagedPage(link string, assets fs.FS) http.Handler {
	var page bytes.Buffer
	if err := cloudManagedPageTemplate.Execute(&page, struct{ CloudURL string }{link}); err != nil {
		panic(err) // Static template and a string field: cannot fail at runtime.
	}
	body := page.Bytes()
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
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		_, _ = w.Write(body)
	})
}
