package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

type confirmationContextKey struct{}

type confirmationMismatch struct {
	contextChanged bool
}

func (*confirmationMismatch) Error() string {
	return "confirm caller or context mismatch; run dry_run=true as the current caller in the intended cluster and review the new preview"
}

const maxConfirmationBytes = 8192

var confirmationKey = sync.OnceValues(func() ([]byte, error) {
	key := make([]byte, 32)
	_, err := rand.Read(key)
	return key, err
})

type mutationConfirmation struct {
	Action       string `json:"action"`
	Context      string `json:"context"`
	CallerDigest string `json:"callerDigest"`
	Target       string `json:"target"`
	Expires      int64  `json:"expires"`
	// Nonce keeps two previews of the same state apart for single-use tokens.
	Nonce string `json:"nonce,omitempty"`

	payloadHash [sha256.Size]byte
}

func confirmationBinding(ctx context.Context, action, target string) mutationConfirmation {
	cluster, captured := ctx.Value(confirmationContextKey{}).(string)
	if !captured {
		cluster = k8s.TimelineClusterContext(k8s.BoundOrCurrent(ctx).ContextName())
	}
	caller := struct {
		Username string
		Groups   []string
	}{}
	if user := auth.UserFromContext(ctx); user != nil {
		caller.Username = user.Username
		if len(user.Groups) > 0 {
			caller.Groups = slices.Clone(user.Groups)
			slices.Sort(caller.Groups)
		}
	}
	raw, _ := json.Marshal(caller)
	digest := sha256.Sum256(raw)
	return mutationConfirmation{Action: action, Context: cluster, CallerDigest: base64.RawURLEncoding.EncodeToString(digest[:]), Target: target}
}

func issueMutationConfirmation(ctx context.Context, action, target string) (string, error) {
	binding := confirmationBinding(ctx, action, target)
	binding.Expires = time.Now().Add(5 * time.Minute).Unix()
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	binding.Nonce = base64.RawURLEncoding.EncodeToString(nonce)
	raw, err := json.Marshal(binding)
	if err != nil {
		return "", err
	}
	key, err := confirmationKey()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	token := base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(token) > maxConfirmationBytes {
		return "", fmt.Errorf("deletion preview is too large to issue a verifiable confirmation; no deletion attempted")
	}
	return token, nil
}

func verifyMutationConfirmation(ctx context.Context, action, token string) (*mutationConfirmation, error) {
	malformed := fmt.Errorf("confirm is malformed or invalid; run dry_run=true again and review the new preview")
	if len(token) > maxConfirmationBytes {
		return nil, malformed
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, malformed
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, malformed
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, malformed
	}
	key, err := confirmationKey()
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		// The signing key lives for one process, so a restart lands here too.
		return nil, fmt.Errorf("confirm is invalid, or Radar restarted since the preview; run dry_run=true again and review the new preview")
	}
	var binding mutationConfirmation
	if json.Unmarshal(raw, &binding) != nil || binding.Action == "" || binding.CallerDigest == "" || binding.Target == "" || binding.Expires == 0 {
		return nil, malformed
	}
	if binding.Expires <= time.Now().Unix() {
		return nil, fmt.Errorf("confirm expired; run dry_run=true again and review the new preview")
	}
	expected := confirmationBinding(ctx, action, "")
	if binding.Context != expected.Context || binding.CallerDigest != expected.CallerDigest {
		return nil, &confirmationMismatch{contextChanged: binding.Context != expected.Context && binding.CallerDigest == expected.CallerDigest && binding.Action == action}
	}
	if binding.Action != action {
		return nil, malformed
	}
	binding.payloadHash = sha256.Sum256(raw)
	return &binding, nil
}

var usedConfirmations = struct {
	sync.Mutex
	expires map[[sha256.Size]byte]time.Time
}{expires: map[[sha256.Size]byte]time.Time{}}

// Helm can still report the release as deployed while its first uninstall
// hook runs. Consume the signed payload once, even if a retry re-encodes it.
func (binding *mutationConfirmation) consumeForUninstall(ctx context.Context) error {
	usedConfirmations.Lock()
	defer usedConfirmations.Unlock()
	now := time.Now()
	for k, expires := range usedConfirmations.expires {
		if now.After(expires) {
			delete(usedConfirmations.expires, k)
		}
	}
	if binding.Expires <= time.Now().Unix() {
		return fmt.Errorf("uninstall confirmation rejected; omit confirm and review a fresh preview")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, used := usedConfirmations.expires[binding.payloadHash]; used {
		return fmt.Errorf("this confirmation was already used; an uninstall may still be running, so inspect get_helm_release, then omit confirm for a fresh preview if needed")
	}
	usedConfirmations.expires[binding.payloadHash] = now.Add(6 * time.Minute)
	return nil
}
