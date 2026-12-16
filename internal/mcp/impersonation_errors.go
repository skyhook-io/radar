package mcp

import (
	"context"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
)

// impersonationErrorCodes adds the error code to a failed tool call that
// constrained impersonation refused (radar_ceiling,
// impersonation_identity_unsupported, impersonation_unavailable), as REST
// does in error_code, so an agent can tell the operator's limit on Radar
// from the user's own permissions, and for the ceiling the capability and
// namespace the operator would grant ("needs: operate in shop"). Only
// refusals Radar's transport recorded during this call count.
func impersonationErrorCodes(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if method == "tools/call" {
			ctx = k8s.WithImpersonationRefusals(ctx)
		}
		result, err := next(ctx, method, req)
		call, ok := result.(*mcpsdk.CallToolResult)
		// A structured error's text is its JSON body, which carries its own
		// error_code; a suffix would make it unparseable.
		if method != "tools/call" || !ok || call == nil || !call.IsError || call.StructuredContent != nil {
			return result, err
		}
		for _, content := range call.Content {
			text, ok := content.(*mcpsdk.TextContent)
			if !ok {
				continue
			}
			if refusal, found := k8s.ImpersonationRefusalInContext(ctx, text.Text); found && refusal.Code != "" && !strings.Contains(text.Text, "error_code: ") {
				suffix := "error_code: " + refusal.Code
				if refusal.Need != nil {
					suffix += ", needs: " + refusal.Need.String()
				}
				text.Text += " (" + suffix + ")"
				break
			}
		}
		return result, err
	}
}
