package mcp

import (
	"context"
	"encoding/json"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestImpersonationErrorCodesNameOnlyRadarsRefusals(t *testing.T) {
	echo := `Deployment.apps "web" is invalid: metadata.labels: Invalid value: "` + k8s.RadarCeilingMessage + `": a valid label must be 63 characters or less`
	// call runs a tool that makes one Kubernetes call as user (none when nil)
	// and fails with text built from its error.
	call := func(user *pkgauth.User, text func(error) string, isError bool) string {
		t.Helper()
		handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
			var err error
			if user != nil {
				client, cerr := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: "http://127.0.0.1:1"}, user))
				if cerr != nil {
					t.Fatal(cerr)
				}
				_, err = client.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
			}
			return &mcpsdk.CallToolResult{IsError: isError, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text(err)}}}, nil
		})
		result, err := handler(context.Background(), "tools/call", nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text
	}
	fixed := func(s string) func(error) string { return func(error) string { return s } }
	failed := func(err error) string { return "failed to get deployment: " + err.Error() }

	if got := call(nil, fixed(echo), true); got != echo {
		t.Fatalf("legacy echo changed: %q", got)
	}

	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })

	if got := call(nil, fixed(echo), true); got != echo {
		t.Fatalf("constrained echo named: %q", got)
	}
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	if got := call(masters, failed, true); got != "failed to get deployment: "+k8s.MastersRefusalMessage+" (error_code: impersonation_identity_unsupported)" {
		t.Fatalf("masters = %q", got)
	}
	if got := call(masters, failed, false); got != "failed to get deployment: "+k8s.MastersRefusalMessage {
		t.Fatalf("a successful result changed: %q", got)
	}
}

func TestImpersonationErrorCodesLeaveJSONErrorsParseable(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
		client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: "http://127.0.0.1:1"}, masters))
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.CoreV1().Secrets("shop").Get(ctx, "db", metav1.GetOptions{})
		result, ok := readErrorResult(readErrorf(readreason.ReadError, "Radar couldn't read Secret %q (%w).", "db", err))
		if !ok {
			t.Fatal("not a read error")
		}
		return result, nil
	})
	result, err := handler(context.Background(), "tools/call", nil)
	if err != nil {
		t.Fatal(err)
	}
	text := result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text
	if !json.Valid([]byte(text)) {
		t.Fatalf("text is no longer JSON: %s", text)
	}
}
