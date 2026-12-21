package cloud

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const (
	serviceAccountTokenScheme   = "RadarClusterToken"
	maxServiceAccountTokenBytes = 16 << 10
)

// NewServiceAccountTokenEnrollClient builds a client that joins hubOrigin with the
// projected ServiceAccount token in tokenFile. The Hub picks the organization
// from the cluster that signed the token, so none is sent.
func NewServiceAccountTokenEnrollClient(hubOrigin, tokenFile string, ca *x509.CertPool) (*EnrollClient, error) {
	origin, err := NormalizeEnrollmentOrigin(hubOrigin)
	if err != nil {
		return nil, err
	}
	if tokenFile == "" {
		return nil, errors.New("ServiceAccount token file is required")
	}
	c, err := NewEnrollClient(origin, "", ca)
	if err != nil {
		return nil, err
	}
	c.ServiceAccountTokenFile = tokenFile
	return c, nil
}

// ReadServiceAccountToken reads the projected ServiceAccount token. It runs before
// every enroll call because the kubelet replaces the file before the token
// expires.
func ReadServiceAccountToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot read the ServiceAccount token file (%w); the Radar chart mounts it when cloud.enrollment.serviceAccountToken.enabled is true", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxServiceAccountTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the ServiceAccount token file %s (%w)", path, err)
	}
	if len(raw) > maxServiceAccountTokenBytes {
		return "", fmt.Errorf("ServiceAccount token file %s exceeds 16 KiB, so it does not hold a projected ServiceAccount token", path)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("ServiceAccount token file %s is empty; check the pod's projected serviceAccountToken volume", path)
	}
	if strings.Count(token, ".") != 2 || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", fmt.Errorf("ServiceAccount token file %s does not hold a ServiceAccount token; check the pod's projected serviceAccountToken volume", path)
	}
	return token, nil
}

func (c *EnrollClient) serviceAccountTokenAuthorization() (string, error) {
	if c.KeyFile != "" {
		return "", errors.New("ServiceAccount token enrollment cannot also use an enrollment key")
	}
	token, err := ReadServiceAccountToken(c.ServiceAccountTokenFile)
	if err != nil {
		return "", err
	}
	return serviceAccountTokenScheme + " " + token, nil
}

// explainServiceAccountTokenRefusal rewrites the two refusals whose fix depends on
// how this Radar is set up, so the log names the token file and the Hub
// address. Other refusals keep the Hub's own message.
func (c *EnrollClient) explainServiceAccountTokenRefusal(e *EnrollError) {
	switch e.StatusCode {
	case http.StatusUnauthorized:
		said := ""
		if e.Message != "" {
			said = " The Hub said: " + strings.TrimRight(e.Message, ". ") + "."
		}
		e.Message = fmt.Sprintf("The Hub at %s did not accept the ServiceAccount token in %s.%s Check that cloud.hubURL is the address the Hub is served on, that Cluster API join is on at the Hub and lists this cluster, and that Radar runs as a ServiceAccount the Hub allows.", c.HubOrigin, c.ServiceAccountTokenFile, said)
	case http.StatusNotFound:
		// A Hub with Cluster API join off, or one too old to have it.
		e.Message = fmt.Sprintf("The Hub at %s does not offer Cluster API join. Ask a Hub admin to turn it on or upgrade the Hub, and check that cloud.hubURL is the Hub's API address.", c.HubOrigin)
	}
}
