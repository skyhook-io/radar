package server_test

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/mcp"
	"github.com/skyhook-io/radar/internal/server"
)

// A driver may return a password in status.attachmentMetadata. In the cluster
// Radar reads it with its own identity, so no reader may get the value; on a
// person's machine they read it with their own access.
func TestVolumeAttachmentMetadataValuesStayOnTheServer(t *testing.T) {
	const name, secret = "csi-fixture", "fixture-connection-value"
	gvr := schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "volumeattachments"}

	for _, tc := range []struct {
		mode   string
		set    func() func()
		hidden bool
	}{
		{"in the cluster", func() func() {
			previous := k8s.ForceInCluster
			k8s.ForceInCluster = true
			return func() { k8s.ForceInCluster = previous }
		}, true},
		{"on a person's machine", k8s.SetTestLocalMode, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Cleanup(tc.set())
			attachment := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "storage.k8s.io/v1", "kind": "VolumeAttachment",
				"metadata": map[string]any{"name": name},
				"spec":     map[string]any{"attacher": "csi.example.com", "nodeName": "node-1", "source": map[string]any{"persistentVolumeName": "pv-1"}},
				"status":   map[string]any{"attached": true, "attachmentMetadata": map[string]any{"connection": secret}},
			}}
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "VolumeAttachmentList"}, attachment.DeepCopy())
			if err := k8s.InitTestStreamingDynamicResourceCache(dyn, []k8s.APIResource{{
				Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: "VolumeAttachment", Verbs: []string{"get", "list", "watch"},
			}}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)
			dc := k8s.GetDynamicResourceCache()
			if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
				t.Fatalf("cache did not sync: %v", err)
			}

			srv := server.New(server.Config{ListenAddress: "127.0.0.1", MCPHandler: mcp.NewHandler()})
			ready, stopped := make(chan struct{}), make(chan error, 1)
			go func() { stopped <- srv.StartWithReady(ready) }()
			select {
			case <-ready:
			case err := <-stopped:
				t.Fatalf("start server: %v", err)
			}
			t.Cleanup(func() { srv.Stop(); <-stopped })
			url := "http://" + srv.ActualAddr()
			session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "attachment-test", Version: "test"}, nil).Connect(t.Context(), &mcpsdk.StreamableClientTransport{Endpoint: url + "/mcp"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })

			check := func(surface, body string, showsKeys bool) {
				t.Helper()
				if tc.hidden && strings.Contains(body, secret) {
					t.Errorf("%s returned the value: %s", surface, body)
				}
				if !tc.hidden && showsKeys && !strings.Contains(body, secret) {
					t.Errorf("%s lost the value: %s", surface, body)
				}
				if showsKeys && !strings.Contains(body, "connection") {
					t.Errorf("%s lost the name of the value: %s", surface, body)
				}
			}

			for path, showsKeys := range map[string]bool{
				"/api/resources/volumeattachments?group=storage.k8s.io":                         true,
				"/api/resources/volumeattachments/_/" + name + "?group=storage.k8s.io":          true,
				"/api/ai/resources/volumeattachments?group=storage.k8s.io":                      false,
				"/api/ai/resources/volumeattachments/_/" + name + "?group=storage.k8s.io":       true,
				"/api/search?context=none&include=raw&q=kind:VolumeAttachment%20" + name:        false,
				"/api/search?context=none&include=raw&q=kind:VolumeAttachment%20" + secret[:12]: false,
			} {
				resp, err := http.Get(url + path)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: status %d: %s", path, resp.StatusCode, body)
				}
				check(path, string(body), showsKeys)
				if strings.HasSuffix(path, secret[:12]) && strings.Contains(string(body), name) == tc.hidden {
					t.Errorf("search by the value, hidden=%t, returned: %s", tc.hidden, body)
				}
			}

			for tool, args := range map[string]map[string]any{
				"list_resources": {"kind": "volumeattachments", "group": gvr.Group},
				"get_resource":   {"kind": "volumeattachments", "group": gvr.Group, "name": name},
				"search":         {"query": "kind:VolumeAttachment " + name, "include": "raw"},
				"wait_for":       {"kind": "volumeattachments", "group": gvr.Group, "name": name, "condition": "jsonpath={.status.attachmentMetadata.connection}", "timeout_seconds": 1},
			} {
				result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
				if err != nil || result.IsError || len(result.Content) == 0 {
					t.Fatalf("%s failed: %v %+v", tool, err, result)
				}
				check("MCP "+tool, result.Content[0].(*mcpsdk.TextContent).Text, tool == "wait_for" || tool == "get_resource")
			}

			direct := map[string]func() (any, error){
				"GetDirect": func() (any, error) { return dc.GetDirect(t.Context(), gvr, "", name) },
				"GetDirectPreserveLastApplied": func() (any, error) {
					return dc.GetDirectPreserveLastApplied(t.Context(), gvr, "", name)
				},
				"ListDirectBounded": func() (any, error) {
					items, err := dc.ListDirectBounded(t.Context(), gvr, "", 10)
					if err != nil || len(items) != 1 {
						return nil, fmt.Errorf("%d items: %w", len(items), err)
					}
					return items[0], nil
				},
				"ListDirectSelected": func() (any, error) {
					items, _, err := dc.ListDirectSelected(t.Context(), gvr, "", "", 10)
					if err != nil || len(items) != 1 {
						return nil, fmt.Errorf("%d items: %w", len(items), err)
					}
					return items[0], nil
				},
			}
			for read, get := range direct {
				object, err := get()
				if err != nil {
					t.Fatalf("%s: %v", read, err)
				}
				check(read, fmt.Sprint(object), true)
			}

			stream, err := http.Get(url + "/api/events/stream")
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Body.Close()
			frames := make(chan string, 64)
			go func() {
				lines := bufio.NewScanner(stream.Body)
				lines.Buffer(nil, 4<<20)
				for lines.Scan() {
					if strings.Contains(lines.Text(), name) {
						frames <- lines.Text()
						return
					}
				}
			}()
			// Change frames name the object and no values, so this guards against
			// one that sends it whole. The package's own server reads the same
			// channel, so one update may go to its stream instead of this one.
			deadline := time.After(10 * time.Second)
			for i := 0; ; i++ {
				attachment.Object["status"].(map[string]any)["attached"] = i%2 == 0
				attachment.SetResourceVersion(fmt.Sprint(i + 1))
				if _, err := dyn.Resource(gvr).Update(t.Context(), attachment.DeepCopy(), metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				select {
				case frame := <-frames:
					check("the event stream", frame, false)
					return
				case <-deadline:
					t.Fatal("no update reached the event stream")
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
	}
}
