package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/search"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

// cleanFields are the fields of a tool's result that redactResults leaves as
// they are. A Helm diff is made of redacted manifests: in the diff, the lines of
// two versions are mixed, and a removed data: would hide the fields after it.
var cleanFields = map[string][]string{
	"search":           search.TermFields,
	"get_helm_release": {"diff.diff"},
	"manage_helm":      {"confirm"}, // random, and sent back by the agent
	"delete_resource":  {"confirm"},
}

// redactResults hides the secrets in everything a tool or a resource returns,
// so that a tool cannot forget to. A model and its provider see what comes out
// here, and an agent may repeat it anywhere.
//
// It runs before every other middleware sees the result: the evidence that an
// investigation cites is then the same text that the model read.
func redactResults(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil {
			var rpc *jsonrpc.Error
			if errors.As(err, &rpc) {
				clean := jsonrpc.Error{Code: rpc.Code, Message: aicontext.RedactKnownSecrets(rpc.Message), Data: rpc.Data}
				if len(rpc.Data) > 0 {
					clean.Data = aicontext.RedactJSON(rpc.Data)
				}
				if clean.Message != rpc.Message || !bytes.Equal(clean.Data, rpc.Data) {
					return result, &clean
				}
			}
			if text := aicontext.RedactKnownSecrets(err.Error()); text != err.Error() {
				err = errors.New(text)
			}
			return result, err
		}
		var keep []string
		if call, ok := req.(*mcpsdk.CallToolRequest); ok && call.Params != nil {
			keep = cleanFields[call.Params.Name]
		}
		switch r := result.(type) {
		case *mcpsdk.CallToolResult:
			if r == nil {
				break
			}
			for _, content := range r.Content {
				if text, ok := content.(*mcpsdk.TextContent); ok {
					text.Text = string(aicontext.RedactJSON([]byte(text.Text), keep...))
				}
			}
			if r.StructuredContent != nil {
				raw, err := json.Marshal(r.StructuredContent)
				if err != nil {
					return nil, err
				}
				r.StructuredContent = json.RawMessage(aicontext.RedactJSON(raw, keep...))
			}
		case *mcpsdk.ReadResourceResult:
			if r == nil {
				break
			}
			for _, content := range r.Contents {
				content.Text = string(aicontext.RedactJSON([]byte(content.Text)))
			}
		}
		return result, nil
	}
}

// refuseHiddenValues keeps an agent from writing back an object that it read
// here: the mark of a hidden value would replace the value itself.
func refuseHiddenValues(param, written string) error {
	mark := hiddenMark(written)
	if mark == "" {
		return nil
	}
	return fmt.Errorf("%s contains %s, which stands for a value that Radar hid from you or shortened; writing it would destroy that value. "+
		"Patch only the fields you change, with patch_resource; in a list, with patch_type=json. If the object itself is meant to have this text, ask the user to apply it", param, mark)
}

// hiddenMark returns the first mark in text that stands for a value Radar hid,
// or "".
func hiddenMark(text string) string {
	if mark := withheldMark.FindString(text); mark != "" {
		return mark
	}
	if setMark.MatchString(text) {
		return "(set)"
	}
	return ""
}

// withheldMark matches what Radar puts in the place of a value that it does not
// show an agent: secrets, the values of a k3s HelmChart and long ConfigMap values.
var withheldMark = regexp.MustCompile(`\[REDACTED[^\]\n]{0,40}\]|\[redacted: [^\]\n]{1,60}\]|\[([a-z0-9-]+ ){0,4}omitted\]|\[\.\.\. output omitted|\[output withheld|\[truncated by radar|\(value hidden\)|\bREDACTED-changed\b`)

// setMark matches (set) as a whole value. It stands for a value in the changes
// of get_changes, and is too ordinary to refuse inside a text.
var setMark = regexp.MustCompile(`(?m)[:\[,]\s*\\?["']?\(set\)\\?["']?\s*(?:[,}\]]|$)`)
