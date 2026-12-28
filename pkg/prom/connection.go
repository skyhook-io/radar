package prom

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/skyhook-io/radar/pkg/urlutil"
)

type Connection struct {
	URL            string            `json:"url"`
	Headers        map[string]string `json:"headers,omitempty"`
	HeadersFromEnv map[string]string `json:"headersFromEnv,omitempty"`
}

// ValidateBaseURL prefixes endpoint validation errors with the Prometheus field name.
func ValidateBaseURL(raw string) error {
	if err := ValidateHTTPBaseURL(raw); err != nil {
		return fmt.Errorf("Prometheus URL %w", err)
	}
	return nil
}

// ValidateHTTPBaseURL delegates to urlutil.ValidateHTTPBaseURL, including
// accepting an empty URL for discovery.
func ValidateHTTPBaseURL(raw string) error {
	return urlutil.ValidateHTTPBaseURL(raw)
}

func (c Connection) Validate() error {
	if err := ValidateBaseURL(c.URL); err != nil {
		return err
	}
	return c.ValidateHeaderSources()
}

// ValidateHeaderSources checks headers and environment references. Either
// requires a URL (ErrHeadersRequireURL). Callers validate URL syntax separately.
func (c Connection) ValidateHeaderSources() error {
	if urlutil.CredentialsRequireURL(c.URL, len(c.Headers) > 0 || len(c.HeadersFromEnv) > 0) {
		return ErrHeadersRequireURL
	}
	all := make(map[string]string)
	for k, v := range c.Headers {
		all[k] = v
	}
	for k, v := range c.HeadersFromEnv {
		if !ValidEnvVarName(v) {
			return errors.New("Prometheus header references an invalid environment variable name")
		}
		for existing := range all {
			if strings.EqualFold(existing, k) {
				return errors.New("Prometheus header is configured from multiple sources")
			}
		}
		all[k] = ""
	}
	return ValidateHeaders(all)
}

func ValidEnvVarName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func ResolveHeaders(headers, refs map[string]string) (map[string]string, error) {
	if err := ValidateHeaders(headers); err != nil {
		return nil, err
	}
	out := maps.Clone(headers)
	if out == nil {
		out = map[string]string{}
	}
	for key, name := range refs {
		key = strings.TrimSpace(key)
		name = strings.TrimSpace(name)
		if !ValidEnvVarName(name) {
			return nil, fmt.Errorf("invalid env var name for prometheus header %q", key)
		}
		for existing := range out {
			if strings.EqualFold(existing, key) {
				return nil, fmt.Errorf("prometheus header %q is configured from multiple sources", key)
			}
		}
		value, ok := os.LookupEnv(name)
		if !ok {
			return nil, fmt.Errorf("prometheus header %q references unset env var %q", key, name)
		}
		out[key] = value
	}
	if err := ValidateHeaders(out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
