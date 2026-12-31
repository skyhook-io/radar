package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/settings"
	"github.com/skyhook-io/radar/pkg/prom"
)

// Why Radar doesn't use a proxy that is saved for a context.
const (
	// ProxyIssueInvalid: the saved address is not one Radar accepts.
	ProxyIssueInvalid = "invalid"
	// ProxyIssueServerChanged: the kubeconfig entry points at another API
	// server than the one the proxy was saved for.
	ProxyIssueServerChanged = "server_changed"
	// ProxyIssueInsecureTLS: the kubeconfig entry stopped verifying the API
	// server's certificate after the proxy was saved, so the proxy could now
	// read what Radar sends and nobody accepted that.
	ProxyIssueInsecureTLS = "insecure_tls"
)

// ErrProxyInsecureTLS means the context doesn't verify the API server's
// certificate, so the proxy could read what Radar sends, and the caller
// hasn't accepted that.
var ErrProxyInsecureTLS = errors.New("this cluster doesn't verify the API server's certificate, so the proxy could read what Radar sends to it, including a sign-in token")

// savedClusterProxy is the proxy saved for a context binding, zero when none.
// Proxies are keyed by binding (kubeconfig file + the context's name in it),
// not the display name, which gains a source suffix when another kubeconfig
// adds a context of the same name.
var savedClusterProxy = func(binding string) (settings.ClusterProxy, error) {
	if binding == "" {
		return settings.ClusterProxy{}, nil
	}
	proxies, err := settings.ClusterProxies()
	return proxies[binding], err
}

// ContextBindingFor returns the binding of a context by its display name, ""
// when Radar doesn't know the context.
func ContextBindingFor(name string) string {
	clientMu.RLock()
	registry, singlePath := contextRegistry, kubeconfigPath
	clientMu.RUnlock()
	if registry != nil {
		entry, ok := registry[name]
		if !ok {
			return ""
		}
		return sourceContextBinding(entry.SourceFile, entry.InFileName)
	}
	return sourceContextBinding(singlePath, name)
}

// ParseClusterProxyURL accepts the URLs client-go accepts for a kubeconfig
// proxy-url: http, https and socks5, as scheme://[user:password@]host[:port].
// Anything after the host is refused: a proxy has no use for it, and the
// context list would show it.
func ParseClusterProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil && strings.Contains(raw, "://") {
		return nil, errors.New("The proxy address is not a valid URL")
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
		return nil, errors.New("The proxy address must start with http://, https:// or socks5://")
	}
	if u.Hostname() == "" {
		return nil, errors.New("The proxy address must include a host")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("The proxy address can't have anything after the host and port")
	}
	return u, nil
}

// ClusterProxyDisplay is a saved proxy as Radar shows it: scheme and host
// only. That leaves out the sign-in, and whatever an entry edited by hand
// carries after the host.
func ClusterProxyDisplay(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "(address not shown)"
	}
	return u.Scheme + "://" + u.Host
}

// proxyServerKey is the form of an API server URL a saved proxy is bound to.
func proxyServerKey(server string) string {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		// client-go accepts a scheme-less server such as 10.0.0.1:6443.
		u, err = url.Parse("https://" + server)
	}
	if err != nil || u.Host == "" {
		return strings.TrimSpace(server)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

// clusterProxyFor returns the proxy saved for a binding whose kubeconfig entry
// points at server now, verifying its certificate or not: what is saved, the URL Radar uses ("" when nothing is
// saved or it can't be used) and, for a saved proxy Radar doesn't use, why.
func clusterProxyFor(binding, server string, insecureTLS bool) (saved settings.ClusterProxy, use, issue string, err error) {
	saved, err = savedClusterProxy(binding)
	if err != nil || saved.URL == "" {
		return settings.ClusterProxy{}, "", "", err
	}
	if _, err := ParseClusterProxyURL(saved.URL); err != nil {
		return saved, "", ProxyIssueInvalid, nil
	}
	if saved.Server != proxyServerKey(server) {
		return saved, "", ProxyIssueServerChanged, nil
	}
	if insecureTLS && !saved.InsecureTLS {
		return saved, "", ProxyIssueInsecureTLS, nil
	}
	return saved, saved.URL, "", nil
}

// applyClusterProxy routes config through the proxy saved for binding and
// returns it ("" when none). It takes precedence over the kubeconfig's
// proxy-url and HTTPS_PROXY, as rest.Config.Proxy does; client-go's exec,
// port-forward and websocket transports read the same field.
//
// A saved proxy Radar can't use never stops the connection: Radar connects
// without it, so a damaged file or one bad entry never locks the user out of
// the Settings screen that fixes it. The context list reports the problem
// (ContextInfo.ProxyError, ContextInfo.ProxyIssue).
func applyClusterProxy(config *rest.Config, binding, contextName string) string {
	_, use, issue, err := clusterProxyFor(binding, config.Host, config.Insecure)
	switch {
	case err != nil:
		log.Printf("[k8s] Can't read the proxies saved in Radar, connecting to context %q without one: %v", contextName, err)
		return ""
	case issue == ProxyIssueInvalid:
		log.Printf("[k8s] The proxy saved in Radar for context %q is not a valid address, connecting without it", contextName)
		return ""
	case issue == ProxyIssueServerChanged:
		log.Printf("[k8s] The proxy saved in Radar for context %q was saved for another API server, connecting without it", contextName)
		return ""
	case issue == ProxyIssueInsecureTLS:
		log.Printf("[k8s] Context %q stopped verifying its certificate after its proxy was saved in Radar, connecting without it", contextName)
		return ""
	case use == "":
		return ""
	}
	u, _ := ParseClusterProxyURL(use)
	config.Proxy = http.ProxyURL(u)
	log.Printf("[k8s] Using the proxy saved in Radar for context %q: %s", contextName, prom.SafeAddress(use))
	return use
}

// AnnotateContextProxies fills in each context's saved proxy, without
// credentials, and what stands between it and the connection: a saved proxy
// Radar doesn't use (ProxyIssue), or one the active connection doesn't use yet
// (ProxyPending). An error means the saved proxies can't be read.
func AnnotateContextProxies(contexts []ContextInfo) error {
	clientMu.RLock()
	active := activeClusterProxy
	clientMu.RUnlock()
	for i := range contexts {
		c := &contexts[i]
		saved, use, issue, err := clusterProxyFor(ContextBindingFor(c.Name), c.Server, c.InsecureTLS)
		if err != nil {
			for j := range contexts {
				contexts[j].ProxyURL, contexts[j].ProxyIssue, contexts[j].ProxyPending = "", "", false
				contexts[j].ProxyError = err.Error()
			}
			return err
		}
		if saved.URL != "" {
			c.ProxyURL = ClusterProxyDisplay(saved.URL)
		}
		c.ProxyIssue = issue
		c.ProxyPending = c.IsCurrent && use != active
	}
	return nil
}

// ProxyTarget is the kubeconfig entry and API server a proxy was tested for.
type ProxyTarget struct {
	Binding string
	Server  string
	// InsecureTLS: the context doesn't verify the API server's certificate.
	InsecureTLS bool
}

// TestContextProxy checks that a context's API server answers through
// proxyURL, without touching the active connection. It returns what it
// probed, also alongside an error from the API server.
//
// The probe signs in like any request, so for a context that doesn't verify
// the API server's certificate it runs only with allowInsecureTLS: there the
// proxy could read the credentials it carries.
func TestContextProxy(ctx context.Context, name, proxyURL string, allowInsecureTLS bool) (ProxyTarget, error) {
	if IsInCluster() {
		return ProxyTarget{}, errors.New("a cluster proxy can't be set in-cluster")
	}
	u, err := ParseClusterProxyURL(proxyURL)
	if err != nil {
		return ProxyTarget{}, err
	}
	loadingRules, inFileName, kubeConfig, rawConfig, kubeContext, err := loadContextSource(name)
	if err != nil {
		return ProxyTarget{}, err
	}
	config, err := kubeConfig.ClientConfig()
	if err != nil {
		return ProxyTarget{}, fmt.Errorf("%w for %q: %s", errKubeconfigClientSetupFailed, name, kubeconfigDiagnosticError(err))
	}
	target := ProxyTarget{Binding: sourceContextBinding(loadingRules.ExplicitPath, inFileName), Server: proxyServerKey(config.Host), InsecureTLS: config.Insecure}
	if config.Insecure && !allowInsecureTLS {
		return target, ErrProxyInsecureTLS
	}
	config.Proxy = http.ProxyURL(u)
	usesExec := false
	if ai, ok := rawConfig.AuthInfos[kubeContext.AuthInfo]; ok && ai.Exec != nil {
		usesExec = true
	}
	probeCtx, cancel := context.WithTimeout(ctx, connectionTestTimeoutFor(usesExec))
	defer cancel()
	_, err = testConnection(probeCtx, config, usesExec)
	return target, err
}

// ContextExists reports whether a kubeconfig context of this display name exists.
func ContextExists(name string) bool {
	_, _, _, _, _, err := loadContextSource(name)
	return err == nil
}

// IsContextNotFound reports whether err says the named kubeconfig context doesn't exist.
func IsContextNotFound(err error) bool {
	return errors.Is(err, errKubeconfigContextNotFound)
}

// IsClientSetupFailed reports whether err says the kubeconfig couldn't be turned into a client.
func IsClientSetupFailed(err error) bool {
	return errors.Is(err, errKubeconfigClientSetupFailed)
}
