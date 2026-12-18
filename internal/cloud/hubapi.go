package cloud

import (
	"net/http"
	"sync/atomic"
	"time"
)

// HubAPI is Radar Cloud's HTTPS API as the running tunnel reaches it: the
// API origin, the token the tunnel authenticated with, and a client with the
// tunnel's TLS policy. Other parts of Radar that call Radar Cloud (the KEV
// and EPSS copy, see internal/vulnintel) read it with CurrentHubAPI.
type HubAPI struct {
	Origin string
	Token  string
	Client *http.Client
}

var currentHubAPI atomic.Pointer[HubAPI]

// CurrentHubAPI returns the API of the Radar Cloud this Radar last
// connected to, or false before the tunnel's first connection. Enrollment
// replaces the token on each re-enrollment; read it per request.
func CurrentHubAPI() (HubAPI, bool) {
	if h := currentHubAPI.Load(); h != nil {
		return *h, true
	}
	return HubAPI{}, false
}

// hubAPIRequestTimeout bounds one call; the EPSS copy is a few MB.
const hubAPIRequestTimeout = 2 * time.Minute

// publishHubAPI records cfg's API once a session with it is open, so the
// token is one Radar Cloud just accepted.
func publishHubAPI(cfg Config) {
	origin := cfg.APIOrigin
	if origin == "" {
		derived, err := HubOriginFromWebSocketURL(cfg.URL)
		if err != nil {
			return
		}
		origin = derived
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = hubTLSConfig(cfg.CA, cfg.InsecureSkipVerify)
	client := &http.Client{
		Timeout:   hubAPIRequestTimeout,
		Transport: transport,
		// The token goes to the origin the tunnel trusts, never to wherever
		// a redirect points; the caller sees the 3xx as a failure.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	currentHubAPI.Store(&HubAPI{Origin: origin, Token: cfg.Token, Client: client})
}
