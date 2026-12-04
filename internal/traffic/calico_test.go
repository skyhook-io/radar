package traffic

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/traffic/goldmanepb"
)

// fakeGoldmane serves List from a function of the request, so a test can
// change what a page holds between requests the way a live Goldmane does.
type fakeGoldmane struct {
	goldmanepb.UnimplementedFlowsServer
	mu    sync.Mutex
	calls int
	list  func(call int, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult
}

func (f *fakeGoldmane) List(_ context.Context, req *goldmanepb.FlowListRequest) (*goldmanepb.FlowListResult, error) {
	f.mu.Lock()
	call := f.calls
	f.calls++
	f.mu.Unlock()
	return f.list(call, req), nil
}

// pagesOf serves records in pages of the requested size.
func pagesOf(records []*goldmanepb.Flow) func(int, *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
	return func(_ int, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
		return page(records, req)
	}
}

func page(records []*goldmanepb.Flow, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
	size := req.GetPageSize()
	total := int64(len(records))
	from := min(req.GetPage()*size, total)
	to := min(from+size, total)
	out := &goldmanepb.FlowListResult{Meta: &goldmanepb.ListMetadata{TotalResults: total, TotalPages: (total + size - 1) / size}}
	for i, f := range records[from:to] {
		out.Flows = append(out.Flows, &goldmanepb.FlowResult{Id: from + int64(i), Flow: f})
	}
	return out
}

func connectedCalico(t *testing.T, server *fakeGoldmane) *CalicoSource {
	t.Helper()
	c := NewCalicoSource(fake.NewSimpleClientset())
	attachGoldmane(t, c, server)
	return c
}

// attachGoldmane connects c to server as if Connect had.
func attachGoldmane(t *testing.T, c *CalicoSource, server *fakeGoldmane) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	goldmanepb.RegisterFlowsServer(srv, server)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///goldmane",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c.conn, c.client = conn, goldmanepb.NewFlowsClient(conn)
}

// recordedGoldmane is a List answer captured from Goldmane on GKE: a client
// Deployment calling a web Deployment through its Service (reported from
// both ends), the internet, and node traffic from kube-system.
func recordedGoldmane(t *testing.T) []*goldmanepb.Flow {
	t.Helper()
	raw, err := os.ReadFile("testdata/goldmane_flows.json")
	if err != nil {
		t.Fatal(err)
	}
	var result goldmanepb.FlowListResult
	if err := protojson.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	var flows []*goldmanepb.Flow
	for _, r := range result.GetFlows() {
		flows = append(flows, r.GetFlow())
	}
	return flows
}

func TestCalicoGetFlows_RecordedGoldmane(t *testing.T) {
	c := connectedCalico(t, &fakeGoldmane{list: pagesOf(recordedGoldmane(t))})
	c.workloadFor = func(namespace, prefix string) (string, string, bool) {
		switch namespace + "/" + prefix {
		case "demo/client-65c5d568cf-":
			return "Deployment", "client", true
		case "demo/web-768666cfcc-":
			return "Deployment", "web", true
		}
		return "", "", false
	}

	resp, err := c.GetFlows(context.Background(), FlowOptions{})
	if err != nil || resp.Warning != "" {
		t.Fatalf("GetFlows = %v, warning %q", err, resp.Warning)
	}
	var web, internet []Flow
	for _, f := range resp.Flows {
		switch {
		case f.Destination.Name == "web":
			web = append(web, f)
		case f.Destination.Name == "Public network":
			internet = append(internet, f)
		}
	}
	// The same connection is reported by the client and by web: one edge,
	// counted once, from the client's side.
	if len(web) != 1 {
		t.Fatalf("client->web flows = %+v, want one", web)
	}
	f := web[0]
	if !reflect.DeepEqual(f.Source, Endpoint{Kind: EndpointKindWorkload, Namespace: "demo", Name: "client", Workload: "client", WorkloadKind: "Deployment"}) {
		t.Errorf("source = %+v", f.Source)
	}
	if f.BytesSent != 2220 || f.BytesRecv != 5605 || f.Connections != 5 {
		t.Errorf("counters = sent %d recv %d conns %d, want 2220/5605/5 from the client's report", f.BytesSent, f.BytesRecv, f.Connections)
	}
	if f.DestService != "web" || f.Port != 80 || f.Protocol != "tcp" || f.Verdict != "forwarded" {
		t.Errorf("flow = %+v", f)
	}
	if f.PolicyVerdict != nil {
		t.Errorf("profile hits decide nothing a reader can open, got %+v", f.PolicyVerdict)
	}
	// HTTPS and DNS to public addresses: two edges to one "Public network" node.
	if len(internet) != 2 {
		t.Errorf("internet flows = %+v, want 443/tcp and 53/udp", internet)
	}
	for _, f := range internet {
		if f.Destination.Kind != EndpointKindExternal || f.Destination.Namespace != "" {
			t.Errorf("internet endpoint = %+v", f.Destination)
		}
	}
	for _, f := range resp.Flows {
		if f.Source.Namespace == "kube-system" && f.Source.Kind != EndpointKindUnknown {
			t.Errorf("a pod with no live match must stay unresolved, got %+v", f.Source)
		}
	}
}

func key(reporter goldmanepb.Reporter, action goldmanepb.Action, mods ...func(*goldmanepb.FlowKey)) *goldmanepb.FlowKey {
	k := &goldmanepb.FlowKey{
		SourceName: "client-abc-*", SourceNamespace: "demo", SourceType: goldmanepb.EndpointType_WorkloadEndpoint,
		DestName: "web-def-*", DestNamespace: "demo", DestType: goldmanepb.EndpointType_WorkloadEndpoint,
		DestPort: 80, Proto: "tcp", DestServiceName: "web", DestServiceNamespace: "demo",
		Reporter: reporter, Action: action, Policies: &goldmanepb.PolicyTrace{},
	}
	for _, m := range mods {
		m(k)
	}
	return k
}

func record(k *goldmanepb.FlowKey, in, out, conns int64) *goldmanepb.Flow {
	return &goldmanepb.Flow{Key: k, StartTime: 100, EndTime: 115, BytesIn: in, BytesOut: out, NumConnectionsStarted: conns}
}

func enforced(hits ...*goldmanepb.PolicyHit) func(*goldmanepb.FlowKey) {
	return func(k *goldmanepb.FlowKey) {
		k.Policies.EnforcedPolicies = append(k.Policies.EnforcedPolicies, hits...)
	}
}

func TestCalicoConvert_MixedVerdictsAndServicesStayApart(t *testing.T) {
	c := NewCalicoSource(nil)
	other := func(k *goldmanepb.FlowKey) { k.DestServiceName = "web-canary" }
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 10, 100, 3),
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Deny), 0, 50, 2),
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, other), 1, 7, 1),
	})
	got := map[string]int64{}
	for _, f := range flows {
		got[f.DestService+"/"+f.Verdict] = f.Connections
	}
	want := map[string]int64{"web/forwarded": 3, "web/dropped": 2, "web-canary/forwarded": 1}
	if len(got) != len(want) {
		t.Fatalf("flows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s connections = %d, want %d", k, got[k], v)
		}
	}
}

func TestCalicoConvert_DeniedAtDestination(t *testing.T) {
	deny := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_CalicoNetworkPolicy, Namespace: "demo", Name: "lock-web", Tier: "default", Action: goldmanepb.Action_Deny}
	allowK8s := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_NetworkPolicy, Namespace: "demo", Name: "client-egress", Action: goldmanepb.Action_Allow}
	staged := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_StagedNetworkPolicy, Namespace: "demo", Name: "trial", Tier: "default", Action: goldmanepb.Action_Deny}
	c := NewCalicoSource(nil)
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, enforced(allowK8s)), 0, 300, 4),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny, enforced(deny), func(k *goldmanepb.FlowKey) {
			k.Policies.PendingPolicies = []*goldmanepb.PolicyHit{staged}
		}), 300, 0, 4),
	})
	if len(flows) != 1 || flows[0].Verdict != "dropped" {
		t.Fatalf("flows = %+v, want only the drop: every connection the source let out was denied at the destination", flows)
	}
	f := flows[0]
	if f.TrafficDirection != "ingress" || f.BytesSent != 300 || f.Connections != 4 {
		t.Errorf("dropped = %+v", f)
	}
	want := PolicyRef{Group: PolicyGroupCalico, Kind: "NetworkPolicy", Namespace: "demo", Name: "lock-web"}
	if f.PolicyVerdict == nil || len(f.PolicyVerdict.DeniedBy) != 1 || f.PolicyVerdict.DeniedBy[0] != want {
		t.Errorf("denied by = %+v, want only the enforced Calico policy, not the staged one", f.PolicyVerdict)
	}
}

func TestCalicoConvert_PartlyDeniedAtDestination(t *testing.T) {
	c := NewCalicoSource(nil)
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 500, 6),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Allow), 400, 0, 2),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 100, 0, 4),
	})
	got := map[string]int64{}
	for _, f := range flows {
		got[f.Verdict] = f.Connections
	}
	if len(got) != 2 || got["forwarded"] != 2 || got["dropped"] != 4 {
		t.Errorf("connections by verdict = %v, want forwarded 2, dropped 4", got)
	}
}

func TestCalicoConvert_DeniedAtDestinationWithoutService(t *testing.T) {
	noService := func(k *goldmanepb.FlowKey) { k.DestServiceName, k.DestServiceNamespace = "-", "-" }
	c := NewCalicoSource(nil)
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 500, 5),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 100, 0, 2),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny, noService), 100, 0, 3),
	})
	for _, f := range flows {
		if f.Verdict == "forwarded" {
			t.Errorf("forwarded = %+v, want none: the destination denied all 5 connections, some reported without the Service", f)
		}
	}
}

func TestCalicoConvert_DestinationRecordWithoutServiceIsNotCountedTwice(t *testing.T) {
	noService := func(k *goldmanepb.FlowKey) { k.DestServiceName, k.DestServiceNamespace = "-", "-" }
	c := NewCalicoSource(nil)
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 500, 5),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Allow, noService), 500, 0, 5),
	})
	if len(flows) != 1 || flows[0].Connections != 5 || flows[0].DestService != "web" {
		t.Errorf("flows = %+v, want one flow of 5 connections through web", flows)
	}
}

func TestCalicoConvert_DeniedAtSourceAndAtDestination(t *testing.T) {
	c := NewCalicoSource(nil)
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 400, 4),
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Deny), 0, 100, 2),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 400, 0, 4),
	})
	got, sent := map[string]int64{}, int64(0)
	for _, f := range flows {
		got[f.Verdict] += f.Connections
		if f.Verdict == "dropped" {
			sent += f.BytesSent
		}
	}
	if got["forwarded"] != 0 || got["dropped"] != 6 || sent != 500 {
		t.Errorf("connections by verdict = %v, dropped bytes sent = %d; want 6 dropped (2 at the source, 4 at the destination) carrying 500 bytes", got, sent)
	}
}

func TestCalicoConvert_OpenConnectionSurvivesDenials(t *testing.T) {
	c := NewCalicoSource(nil)
	open := record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 9000, 0)
	open.NumConnectionsLive = 1
	flows := c.convertGoldmaneFlows([]*goldmanepb.Flow{
		open,
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 100, 0, 2),
	})
	var forwarded bool
	for _, f := range flows {
		forwarded = forwarded || f.Verdict == "forwarded" && f.BytesSent == 9000
	}
	if !forwarded {
		t.Errorf("flows = %+v, want the open connection's traffic kept", flows)
	}
}

func TestCalicoConvert_DeniedAttemptStillCountedOpen(t *testing.T) {
	// Calico counts an attempt whose SYN the destination dropped as a live
	// connection on the source side; with nothing received it got nowhere.
	pending := record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 120, 2)
	pending.NumConnectionsLive = 2
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		pending,
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 120, 0, 2),
	})
	if len(flows) != 1 || flows[0].Verdict != "dropped" {
		t.Errorf("flows = %+v, want only the drop", flows)
	}
}

func TestCalicoConvert_DenyMatchesItsOwnService(t *testing.T) {
	serviceA := func(k *goldmanepb.FlowKey) { k.DestServiceName = "web-a" }
	serviceB := func(k *goldmanepb.FlowKey) { k.DestServiceName = "web-b" }
	records := []*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, serviceA), 0, 300, 3),
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, serviceB), 0, 300, 3),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny, serviceB), 300, 0, 3),
	}
	for _, order := range [][]*goldmanepb.Flow{records, {records[2], records[1], records[0]}} {
		forwarded := map[string]int64{}
		for _, f := range NewCalicoSource(nil).convertGoldmaneFlows(order) {
			if f.Verdict == "forwarded" {
				forwarded[f.DestService] += f.Connections
			}
		}
		if forwarded["web-a"] != 3 || forwarded["web-b"] != 0 {
			t.Errorf("forwarded = %v, want web-a 3 and web-b none", forwarded)
		}
	}
}

func TestCalicoConvert_ServicelessDenyGoesToTheAttemptThatGotNoReply(t *testing.T) {
	serviceA := func(k *goldmanepb.FlowKey) { k.DestServiceName = "web-a" }
	serviceB := func(k *goldmanepb.FlowKey) { k.DestServiceName = "web-b" }
	noService := func(k *goldmanepb.FlowKey) { k.DestServiceName, k.DestServiceNamespace = "-", "-" }
	answered := record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, serviceA), 100, 50, 1)
	unanswered := record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, serviceB), 0, 50, 1)
	deny := record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny, noService), 50, 0, 1)
	for _, order := range [][]*goldmanepb.Flow{{answered, unanswered, deny}, {unanswered, answered, deny}} {
		forwarded := map[string]int64{}
		for _, f := range NewCalicoSource(nil).convertGoldmaneFlows(order) {
			if f.Verdict == "forwarded" {
				forwarded[f.DestService] += f.Connections
			}
		}
		if forwarded["web-a"] != 1 || forwarded["web-b"] != 0 {
			t.Errorf("forwarded = %v, want web-a 1 and web-b none", forwarded)
		}
	}
}

func TestCalicoConvert_ServicelessDenySkipsAnAnsweredDirectConnection(t *testing.T) {
	noService := func(k *goldmanepb.FlowKey) { k.DestServiceName, k.DestServiceNamespace = "-", "-" }
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, noService), 100, 100, 1),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Allow, noService), 100, 100, 1),
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 0, 60, 1),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny, noService), 60, 0, 1),
	})
	forwarded := map[string]int64{}
	for _, f := range flows {
		if f.Verdict == "forwarded" {
			forwarded[f.DestService] += f.Connections
		}
	}
	if forwarded[""] != 1 || forwarded["web"] != 0 {
		t.Errorf("forwarded = %v, want the direct connection kept and the web attempt dropped", forwarded)
	}
}

func TestCalicoConvert_PartialDenyMovesItsBytes(t *testing.T) {
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 900, 600, 6),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 240, 0, 4),
	})
	sent := map[string]int64{}
	for _, f := range flows {
		sent[f.Verdict] += f.BytesSent
	}
	if sent["forwarded"] != 360 || sent["dropped"] != 240 {
		t.Errorf("bytes sent by verdict = %v, want forwarded 360, dropped 240", sent)
	}
}

func TestCalicoConvert_PartialDenyBytesTooFewToSplitAreNotCountedTwice(t *testing.T) {
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 5, 1, 2),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Deny), 1, 0, 3),
	})
	sent := map[string]int64{}
	for _, f := range flows {
		sent[f.Verdict] += f.BytesSent
	}
	if sent["forwarded"] != 0 || sent["dropped"] != 1 {
		t.Errorf("bytes sent by verdict = %v, want forwarded 0, dropped 1", sent)
	}
}

func TestCalicoConvert_DestinationPoliciesKeptWhenItsRecordIsADuplicate(t *testing.T) {
	noService := func(k *goldmanepb.FlowKey) { k.DestServiceName, k.DestServiceNamespace = "-", "-" }
	egress := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_NetworkPolicy, Namespace: "demo", Name: "allow-client", Action: goldmanepb.Action_Allow}
	ingress := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_NetworkPolicy, Namespace: "demo", Name: "allow-web", Action: goldmanepb.Action_Allow}
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow, enforced(egress)), 100, 100, 1),
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Allow, noService, enforced(ingress)), 100, 100, 1),
	})
	if len(flows) != 1 || flows[0].PolicyVerdict == nil || len(flows[0].PolicyVerdict.AllowedBy) != 2 {
		t.Fatalf("flows = %+v, want one flow allowed by both policies", flows)
	}
}

func TestCalicoConvert_EndOfTierNamesTheTriggerPolicy(t *testing.T) {
	endOfTier := &goldmanepb.PolicyHit{
		Kind: goldmanepb.PolicyKind_EndOfTier, Tier: "security", Action: goldmanepb.Action_Deny,
		Trigger: &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_GlobalNetworkPolicy, Name: "only-dns", Tier: "security"},
	}
	pass := &goldmanepb.PolicyHit{Kind: goldmanepb.PolicyKind_GlobalNetworkPolicy, Name: "to-next-tier", Action: goldmanepb.Action_Pass}
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Deny, enforced(pass, endOfTier)), 0, 60, 1),
	})
	want := PolicyRef{Group: PolicyGroupCalico, Kind: "GlobalNetworkPolicy", Name: "only-dns", TierDefault: true}
	if pv := flows[0].PolicyVerdict; pv == nil || len(pv.DeniedBy) != 1 || pv.DeniedBy[0] != want || len(pv.AllowedBy) != 0 {
		t.Fatalf("verdict = %+v, want %+v alone", pv, want)
	}
}

func TestCalicoConvert_ExternalSourceSeenOnlyByDestination(t *testing.T) {
	fromInternet := func(k *goldmanepb.FlowKey) {
		k.SourceName, k.SourceNamespace, k.SourceType = "pub", "-", goldmanepb.EndpointType_Network
	}
	flows := NewCalicoSource(nil).convertGoldmaneFlows([]*goldmanepb.Flow{
		record(key(goldmanepb.Reporter_Dst, goldmanepb.Action_Allow, fromInternet), 900, 40_000, 6),
	})
	f := flows[0]
	if !reflect.DeepEqual(f.Source, Endpoint{Kind: EndpointKindExternal, Name: "Public network", Network: EndpointNetworkPublic}) {
		t.Errorf("source = %+v", f.Source)
	}
	// The destination received 900 bytes, which is what the internet sent.
	if f.BytesSent != 900 || f.BytesRecv != 40_000 || f.Connections != 6 {
		t.Errorf("counters = %d/%d/%d, want 900/40000/6", f.BytesSent, f.BytesRecv, f.Connections)
	}
}

func TestCalicoGetFlows_Pagination(t *testing.T) {
	many := func(n int) []*goldmanepb.Flow {
		var out []*goldmanepb.Flow
		for i := range n {
			k := key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow)
			k.DestPort = int64(i)
			out = append(out, record(k, 1, 1, 1))
		}
		return out
	}

	t.Run("every page read once", func(t *testing.T) {
		records := many(2500)
		c := connectedCalico(t, &fakeGoldmane{list: pagesOf(records)})
		for range 2 {
			resp, _ := c.GetFlows(context.Background(), FlowOptions{})
			if len(resp.Flows) != 2500 || resp.Warning != "" {
				t.Fatalf("flows = %d warning %q, want 2500 each poll", len(resp.Flows), resp.Warning)
			}
		}
	})

	t.Run("a record repeated across a page boundary counts once and warns", func(t *testing.T) {
		records := many(1500)
		// Records with the same start time can come back in another order on
		// the next request, so page 1 repeats the last record of page 0. On a
		// live Goldmane the repeat takes the place of a record Radar then
		// never sees, even though the total did not change.
		c := connectedCalico(t, &fakeGoldmane{list: func(call int, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
			if call == 0 {
				return page(records, req)
			}
			r := page(records[999:], &goldmanepb.FlowListRequest{PageSize: 1000})
			r.Meta = &goldmanepb.ListMetadata{TotalResults: 1500, TotalPages: 2}
			return r
		}})
		resp, _ := c.GetFlows(context.Background(), FlowOptions{})
		var conns int64
		for _, f := range resp.Flows {
			conns += f.Connections
		}
		if conns != 1500 || resp.WarningKind != WarningIncomplete {
			t.Fatalf("connections = %d warning %q (%s), want 1500 and a warning that some may be missing", conns, resp.Warning, resp.WarningKind)
		}
	})

	t.Run("pages that moved while reading", func(t *testing.T) {
		records := many(1500)
		c := connectedCalico(t, &fakeGoldmane{list: func(call int, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
			if call > 0 {
				return page(append(many(1), records...), req)
			}
			return page(records, req)
		}})
		resp, _ := c.GetFlows(context.Background(), FlowOptions{})
		if resp.WarningKind != WarningIncomplete || !strings.Contains(resp.Warning, "missing some connections") {
			t.Fatalf("warning = %q (%s)", resp.Warning, resp.WarningKind)
		}
	})

	t.Run("record cap", func(t *testing.T) {
		c := connectedCalico(t, &fakeGoldmane{list: pagesOf(many(calicoMaxRecords + 500))})
		resp, _ := c.GetFlows(context.Background(), FlowOptions{})
		if len(resp.Flows) != calicoMaxRecords || resp.WarningKind != WarningIncomplete {
			t.Fatalf("flows = %d warning %q (%s)", len(resp.Flows), resp.Warning, resp.WarningKind)
		}
	})
}

func TestCalicoGetFlows_FixedWindow(t *testing.T) {
	var got *goldmanepb.FlowListRequest
	c := connectedCalico(t, &fakeGoldmane{list: func(_ int, req *goldmanepb.FlowListRequest) *goldmanepb.FlowListResult {
		got = req
		return &goldmanepb.FlowListResult{Meta: &goldmanepb.ListMetadata{}}
	}})
	if _, err := c.GetFlows(context.Background(), FlowOptions{Since: 10 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if span := got.GetStartTimeLt() - got.GetStartTimeGte(); span != 600 || got.GetStartTimeGte() <= 0 {
		t.Fatalf("window = [%d, %d), want ten minutes of absolute time", got.GetStartTimeGte(), got.GetStartTimeLt())
	}
	if got.GetFilter() != nil {
		t.Error("Goldmane's namespace filters match both ends; Radar must not send them")
	}
}

func TestCachedCalicoWorkload(t *testing.T) {
	yes := true
	owned := func(name, generateName, kind, owner string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "demo", Name: name, GenerateName: generateName,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: owner, Controller: &yes}}}}
	}
	meta := func(name string, owners ...metav1.OwnerReference) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "demo", Name: name, OwnerReferences: owners}
	}
	controller := func(apiVersion, kind, name string) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: name, Controller: &yes}
	}
	client := fake.NewSimpleClientset(
		&appsv1.ReplicaSet{ObjectMeta: meta("web-7d9f", controller("apps/v1", "Deployment", "web"))},
		owned("web-7d9f-x2k4q", "web-7d9f-", "ReplicaSet", "web-7d9f"),
		owned("db-0", "db-", "StatefulSet", "db"),
		owned("agent-q8x", "agent-", "DaemonSet", "agent"),
		// Workloads whose pods are all gone.
		&appsv1.ReplicaSet{ObjectMeta: meta("api-5f6d", controller("apps/v1", "Deployment", "api"))},
		&appsv1.ReplicaSet{ObjectMeta: meta("solo-1a2b")},
		&appsv1.StatefulSet{ObjectMeta: meta("cache")},
		&appsv1.DaemonSet{ObjectMeta: meta("logs")},
		&batchv1.Job{ObjectMeta: meta("report-29110", controller("batch/v1", "CronJob", "report"))},
		&batchv1.Job{ObjectMeta: meta("migrate")},
	)
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	cache := k8s.GetResourceCache()
	for prefix, want := range map[string]string{
		"web-7d9f-": "Deployment/web", "db-": "StatefulSet/db", "agent-": "DaemonSet/agent",
		"api-5f6d-": "Deployment/api", "solo-1a2b-": "ReplicaSet/solo-1a2b", "cache-": "StatefulSet/cache",
		"logs-": "DaemonSet/logs", "report-29110-": "CronJob/report", "migrate-": "Job/migrate",
	} {
		kind, name, ok := cachedCalicoWorkload(cache, "demo", prefix)
		if !ok || kind+"/"+name != want {
			t.Errorf("%s = %s/%s %v, want %s", prefix, kind, name, ok, want)
		}
	}
	for _, prefix := range []string{"gone-", "api-5f6d", "cache-"} {
		namespace := "demo"
		if prefix == "cache-" {
			namespace = "other"
		}
		if kind, name, ok := cachedCalicoWorkload(cache, namespace, prefix); ok {
			t.Errorf("%s/%s = %s/%s, want unresolved: nothing in the cache gives its pods that prefix", namespace, prefix, kind, name)
		}
	}
}

// whiskerCert is a self-signed certificate valid for Goldmane's Service name
// and for client use, so one certificate can play CA, server and client.
func whiskerCert(t *testing.T, notAfter time.Time) (certPEM, keyPEM []byte, cert tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "whisker-backend"},
		DNSNames:  []string{"goldmane.calico-system.svc"},
		NotBefore: notAfter.Add(-48 * time.Hour), NotAfter: notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IsCA:        true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM, cert
}

func goldmaneObjects(mtls bool) []runtime.Object {
	container := corev1.Container{Name: "goldmane", Image: "quay.io/calico/goldmane:v3.30.4"}
	if mtls {
		container.Env = []corev1.EnvVar{{Name: "SERVER_CERT_PATH", Value: "/goldmane-key-pair/tls.crt"}}
	}
	return []runtime.Object{
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "calico-system", Name: "goldmane"},
			Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.7", Selector: map[string]string{"k8s-app": "goldmane"},
				Ports: []corev1.ServicePort{{Port: 7443}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "calico-system", Name: "goldmane-1", Labels: map[string]string{"k8s-app": "goldmane"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{container}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			}},
		},
	}
}

func whiskerObjects(certPEM, keyPEM []byte) []runtime.Object {
	return []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "calico-system", Name: whiskerClientSecret},
			Data: map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "calico-system", Name: whiskerCABundle},
			Data: map[string]string{"tigera-ca-bundle.crt": string(certPEM)}},
	}
}

func TestCalicoDetect(t *testing.T) {
	certPEM, keyPEM, _ := whiskerCert(t, time.Now().Add(time.Hour))
	expiredPEM, expiredKey, _ := whiskerCert(t, time.Now().Add(-time.Hour))
	notReady := goldmaneObjects(false)
	notReady[1].(*corev1.Pod).Status.Conditions = nil
	forbidSecrets := func(c *fake.Clientset) {
		c.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, whiskerClientSecret, errors.New("denied"))
		})
	}

	tests := []struct {
		name      string
		objects   []runtime.Object
		react     func(*fake.Clientset)
		available bool
		present   bool
		message   string
	}{
		{name: "no Goldmane", message: "not found"},
		{name: "not running", objects: notReady, present: true, message: "not running"},
		{name: "plaintext", objects: goldmaneObjects(false), available: true, present: true, message: "(plaintext)"},
		{name: "mTLS with Whisker's certificate", objects: append(goldmaneObjects(true), whiskerObjects(certPEM, keyPEM)...), available: true, present: true, message: "(mTLS)"},
		{name: "mTLS without Whisker", objects: goldmaneObjects(true), present: true, message: "Turn on Whisker"},
		{name: "mTLS with the Secret forbidden", objects: append(goldmaneObjects(true), whiskerObjects(certPEM, keyPEM)...), react: forbidSecrets, present: true, message: "rbac.traffic"},
		{name: "mTLS with an expired certificate", objects: append(goldmaneObjects(true), whiskerObjects(expiredPEM, expiredKey)...), present: true, message: "expired"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(tt.objects...)
			if tt.react != nil {
				tt.react(client)
			}
			got, err := NewCalicoSource(client).Detect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got.Available != tt.available || got.Present != tt.present || !strings.Contains(got.Message, tt.message) {
				t.Fatalf("Detect = %+v, want available=%v present=%v message containing %q", got, tt.available, tt.present, tt.message)
			}
			if tt.available && got.Version != "v3.30.4" {
				t.Errorf("version = %q", got.Version)
			}
		})
	}
}

// Goldmane accepts any client certificate its CA signed; Radar's connection
// with Whisker's certificate and CA bundle must complete that handshake.
func TestCalicoDialsGoldmaneWithWhiskerCertificate(t *testing.T) {
	certPEM, keyPEM, cert := whiskerCert(t, time.Now().Add(time.Hour))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert,
	})))
	goldmanepb.RegisterFlowsServer(srv, &fakeGoldmane{list: pagesOf(nil)})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	c := NewCalicoSource(fake.NewSimpleClientset(append(goldmaneObjects(true), whiskerObjects(certPEM, keyPEM)...)...))
	cfg, err := c.loadClientTLS(context.Background(), "calico-system")
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.dialLocked(context.Background(), lis.Addr().String(), credentials.NewTLS(cfg)); err != nil {
		t.Fatalf("mTLS dial: %v", err)
	}
	c.closeConnectionLocked()
	if err := c.dialLocked(context.Background(), lis.Addr().String(), insecure.NewCredentials()); err == nil {
		t.Fatal("a plaintext client must not reach an mTLS Goldmane")
	}
}

// With Secret collection off, Radar never reads Whisker's client certificate
// and says why it can't connect.
func TestCalicoSkipsWhiskerSecretWhenSecretCollectionDisabled(t *testing.T) {
	prev := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prev })

	certPEM, keyPEM, _ := whiskerCert(t, time.Now().Add(time.Hour))
	client := fake.NewSimpleClientset(append(goldmaneObjects(true), whiskerObjects(certPEM, keyPEM)...)...)
	_, err := NewCalicoSource(client).loadClientTLS(context.Background(), "calico-system")
	if err == nil || !strings.Contains(err.Error(), "rbac.secretAccess: none") {
		t.Fatalf("err = %v, want the Secret collection policy", err)
	}
	for _, action := range client.Actions() {
		if action.GetResource().Resource == "secrets" {
			t.Fatalf("read a Secret with collection disabled: %v", action)
		}
	}
}

func TestCalicoRecommendation(t *testing.T) {
	tests := []struct {
		name         string
		calico       calicoInstall
		platform     string
		detected     []SourceStatus
		needsWhisker bool
		want         string
	}{
		{name: "operator Calico 3.30 without Goldmane", calico: calicoInstall{operator: true, goldmane: true}, want: "kind: Goldmane"},
		{name: "GKE Calico 3.30", calico: calicoInstall{goldmane: true}, platform: "gke", want: "deploy/calico-goldmane/gke.yaml"},
		{name: "older Calico", calico: calicoInstall{operator: true}, want: "caretta"},
		{name: "manifest Calico 3.30", calico: calicoInstall{goldmane: true}, want: "caretta"},
		{name: "Goldmane installed but unusable", calico: calicoInstall{operator: true, goldmane: true},
			detected: []SourceStatus{{Name: "calico", Status: "not_found", Message: "Radar can't read Secret"}}},
		{name: "Goldmane needs Whisker", calico: calicoInstall{operator: true, goldmane: true}, needsWhisker: true,
			detected: []SourceStatus{{Name: "calico", Status: "not_found", Message: "Turn on Whisker"}}, want: "kind: Whisker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manager{calico: tt.calico, sources: map[string]TrafficSource{"calico": &CalicoSource{needsWhisker: tt.needsWhisker}}}
			rec := m.generateRecommendation(&ClusterInfo{CNI: "calico", Platform: tt.platform}, tt.detected)
			switch {
			case tt.want == "":
				if rec != nil {
					t.Fatalf("recommendation = %+v, want none: the detected entry already says what to fix", rec)
				}
			case tt.want == "caretta":
				if rec == nil || rec.Name != "caretta" {
					t.Fatalf("recommendation = %+v, want caretta", rec)
				}
			default:
				if rec == nil || rec.Name != "calico" || !strings.Contains(rec.InstallCommand, tt.want) {
					t.Fatalf("recommendation = %+v, want calico with %q", rec, tt.want)
				}
			}
		})
	}
}

func TestDetectCalicoInstall(t *testing.T) {
	node := func(ns, image string) *appsv1.DaemonSet {
		return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "calico-node"},
			Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "calico-node", Image: image}}}}}}
	}
	operator := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "tigera-operator", Name: "tigera-operator"}}
	tests := []struct {
		name    string
		objects []runtime.Object
		want    calicoInstall
	}{
		{name: "operator 3.30", objects: []runtime.Object{node("calico-system", "quay.io/calico/node:v3.30.4"), operator}, want: calicoInstall{operator: true, goldmane: true}},
		{name: "GKE 3.30", objects: []runtime.Object{node("kube-system", "gke.gcr.io/calico/node:v3.30.4-gke.4@sha256:abc")}, want: calicoInstall{goldmane: true}},
		{name: "operator 3.29", objects: []runtime.Object{node("calico-system", "quay.io/calico/node:v3.29.3"), operator}, want: calicoInstall{operator: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manager{k8sClient: fake.NewSimpleClientset(tt.objects...)}
			if got := m.detectCalicoInstall(context.Background()); got != tt.want {
				t.Fatalf("detectCalicoInstall = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func felixConfig(server string) *unstructured.Unstructured {
	felix := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "crd.projectcalico.org/v1", "kind": "FelixConfiguration",
		"metadata": map[string]any{"name": "default"},
		"spec":     map[string]any{},
	}}
	if server != "" {
		felix.Object["spec"] = map[string]any{"flowLogsGoldmaneServer": server}
	}
	return felix
}

func TestCalicoGetFlows_EmptyWindow(t *testing.T) {
	const recipeMessage = "Calico isn't sending flows to Goldmane"
	forbidden := func(c *dynamicfake.FakeDynamicClient) {
		c.PrependReactor("get", "felixconfigurations", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(felixConfigurations.GroupResource(), "default", errors.New("denied"))
		})
	}
	tests := []struct {
		name    string
		records []*goldmanepb.Flow
		felix   *unstructured.Unstructured
		mtls    bool
		react   func(*dynamicfake.FakeDynamicClient)
		want    string
	}{
		{name: "recipe setting missing", felix: felixConfig(""), want: recipeMessage},
		{name: "setting points elsewhere", felix: felixConfig("10.0.0.99:7443"), want: recipeMessage},
		// Set up right, or Radar can't tell: an empty map is just a quiet one.
		{name: "setting points at this Goldmane", felix: felixConfig("10.0.0.7:7443")},
		{name: "FelixConfiguration forbidden", felix: felixConfig(""), react: forbidden},
		{name: "FelixConfiguration missing"},
		{name: "operator Goldmane", felix: felixConfig(""), mtls: true},
		{name: "flows in the window", records: []*goldmanepb.Flow{record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 1, 1, 1)}, felix: felixConfig("")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objects []runtime.Object
			if tt.felix != nil {
				objects = append(objects, tt.felix)
			}
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
				map[schema.GroupVersionResource]string{felixConfigurations: "FelixConfigurationList"}, objects...)
			if tt.react != nil {
				tt.react(dyn)
			}
			c := connectedCalico(t, &fakeGoldmane{list: pagesOf(tt.records)})
			c.dynamic, c.clusterIP, c.mtls = dyn, "10.0.0.7", tt.mtls
			resp, err := c.GetFlows(context.Background(), FlowOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == "" {
				if resp.Warning != "" {
					t.Fatalf("warning = %q, want none", resp.Warning)
				}
				return
			}
			if !strings.Contains(resp.Warning, tt.want) || resp.WarningKind != WarningSetup {
				t.Fatalf("warning = %q (%s), want one containing %q of kind %s", resp.Warning, resp.WarningKind, tt.want, WarningSetup)
			}
			if tt.want == recipeMessage && resp.WarningDocsURL != calicoGKESetupAgainDocsURL {
				t.Errorf("docs link = %q, want the section on running the setup again", resp.WarningDocsURL)
			}
		})
	}
}

func TestCalicoGoldmaneVersionBehindCalico(t *testing.T) {
	node := calicoNodeDaemonSet
	const note = "different Calico release"
	tests := []struct {
		name     string
		goldmane string
		node     string
		mtls     bool
		flows    bool
		noted    bool
	}{
		{name: "same release, GKE build", node: "gke.gcr.io/calico/node:v3.30.4-gke.8@sha256:abc", flows: true},
		{name: "same release, other patch", node: "gke.gcr.io/calico/node:v3.30.6-gke.1", flows: true},
		{name: "GKE upgraded Calico, flows shown", node: "gke.gcr.io/calico/node:v3.31.2-gke.1", flows: true, noted: true},
		{name: "GKE upgraded Calico, map empty", node: "gke.gcr.io/calico/node:v3.31.2-gke.1", noted: true},
		{name: "3.33 Goldmane from the calico image", goldmane: "quay.io/calico/calico:v3.33.1", node: "gke.gcr.io/calico/node:v3.33.1-gke.2", flows: true},
		{name: "3.33 calico-node, Goldmane left on 3.30", node: "gke.gcr.io/calico/node:v3.33.1-gke.2", flows: true, noted: true},
		{name: "operator Goldmane", node: "quay.io/calico/node:v3.31.2", mtls: true, flows: true},
	}
	certPEM, keyPEM, _ := whiskerCert(t, time.Now().Add(time.Hour))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects := append(goldmaneObjects(tt.mtls), node(tt.node))
			if tt.goldmane != "" {
				objects[1].(*corev1.Pod).Spec.Containers[0].Image = tt.goldmane
			}
			if tt.mtls {
				objects = append(objects, whiskerObjects(certPEM, keyPEM)...)
			}
			c := NewCalicoSource(fake.NewSimpleClientset(objects...))
			got, err := c.Detect(context.Background())
			if err != nil || !got.Available {
				t.Fatalf("Detect = %+v, %v", got, err)
			}
			if strings.Contains(got.Message, note) {
				t.Errorf("detection message = %q; the note belongs with the flows, not here as well", got.Message)
			}
			var records []*goldmanepb.Flow
			if tt.flows {
				records = []*goldmanepb.Flow{record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 1, 1, 1)}
			}
			attachGoldmane(t, c, &fakeGoldmane{list: pagesOf(records)})
			resp, err := c.GetFlows(context.Background(), FlowOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if noted := strings.Contains(resp.Warning, note); noted != tt.noted {
				t.Fatalf("warning = %q, want the version note: %v", resp.Warning, tt.noted)
			}
			if !tt.noted {
				if tt.flows && resp.Warning != "" {
					t.Errorf("warning = %q, want none", resp.Warning)
				}
				return
			}
			if resp.WarningKind != WarningSetup || resp.WarningDocsURL != calicoGKESetupAgainDocsURL {
				t.Errorf("warning = %q (%s, %q), want a setup warning linking to the fix, not retried", resp.Warning, resp.WarningKind, resp.WarningDocsURL)
			}
		})
	}
}

func calicoNodeDaemonSet(image string) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "calico-node"},
		Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "calico-node", Image: image}}}}}}
}

func TestCalicoSetupWarningNamesTheFixOnce(t *testing.T) {
	objects := append(goldmaneObjects(false), calicoNodeDaemonSet("gke.gcr.io/calico/node:v3.31.2-gke.1"))
	c := NewCalicoSource(fake.NewSimpleClientset(objects...))
	if _, err := c.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{felixConfigurations: "FelixConfigurationList"}, felixConfig(""))
	attachGoldmane(t, c, &fakeGoldmane{list: pagesOf(nil)})
	resp, _ := c.GetFlows(context.Background(), FlowOptions{})
	if strings.Count(resp.Warning, "GKE setup needs to run again") != 1 || !strings.Contains(resp.Warning, "different Calico release") || !strings.Contains(resp.Warning, "isn't sending flows") {
		t.Errorf("warning = %q, want both problems and the fix once", resp.Warning)
	}
}

func TestCalicoSetupWarningKeepsTheIncompleteNote(t *testing.T) {
	objects := append(goldmaneObjects(false), calicoNodeDaemonSet("gke.gcr.io/calico/node:v3.31.2-gke.1"))
	c := NewCalicoSource(fake.NewSimpleClientset(objects...))
	if _, err := c.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var records []*goldmanepb.Flow
	for i := range calicoMaxRecords + 1 {
		k := key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow)
		k.DestPort = int64(i)
		records = append(records, record(k, 1, 1, 1))
	}
	attachGoldmane(t, c, &fakeGoldmane{list: pagesOf(records)})
	resp, _ := c.GetFlows(context.Background(), FlowOptions{})
	if !strings.Contains(resp.Warning, "different Calico release") || !strings.Contains(resp.Warning, "missing some connections") {
		t.Errorf("warning = %q, want the setup note and that connections may be missing", resp.Warning)
	}
}

func TestCalicoVersionMismatchClearsOnceFixed(t *testing.T) {
	objects := append(goldmaneObjects(false), calicoNodeDaemonSet("gke.gcr.io/calico/node:v3.31.2-gke.1"))
	client := fake.NewSimpleClientset(objects...)
	c := NewCalicoSource(client)
	if _, err := c.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	attachGoldmane(t, c, &fakeGoldmane{list: pagesOf([]*goldmanepb.Flow{record(key(goldmanepb.Reporter_Src, goldmanepb.Action_Allow), 1, 1, 1)})})
	if resp, _ := c.GetFlows(context.Background(), FlowOptions{}); !strings.Contains(resp.Warning, "different Calico release") {
		t.Fatalf("warning = %q, want the version note", resp.Warning)
	}
	pod := objects[1].(*corev1.Pod).DeepCopy()
	pod.Spec.Containers[0].Image = "quay.io/calico/goldmane:v3.31.2"
	if _, err := client.CoreV1().Pods(pod.Namespace).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.versionCheckedAt = time.Time{}
	c.mu.Unlock()
	if resp, _ := c.GetFlows(context.Background(), FlowOptions{}); resp.Warning != "" {
		t.Errorf("warning = %q after Goldmane was matched to calico-node, want none", resp.Warning)
	}
}

func TestCalicoVersionParse(t *testing.T) {
	for image, want := range map[string]string{
		"quay.io/calico/goldmane:v3.30.4":                 "v3.30.4",
		"quay.io/calico/calico:v3.33.1":                   "v3.33.1",
		"quay.io/calico/calico:v3.33.1@sha256:abc":        "v3.33.1",
		"gke.gcr.io/calico/node:v3.30.4-gke.8@sha256:abc": "v3.30.4-gke.8",
		"registry.local:5000/calico/calico:v3.33.1":       "v3.33.1",
		"registry.local:5000/calico/calico@sha256:abc":    "",
	} {
		if got := imageTag(image); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
	for _, tt := range []struct {
		a, b string
		same bool
	}{
		{"v3.33.1", "v3.33.1-gke.2", true},
		{"v3.30.4", "v3.33.1-gke.2", false},
		{"v3.31.7", "v3.31.2-gke.1", true},
		{"", "v3.33.1", true},
	} {
		if got := sameCalicoMinor(tt.a, tt.b); got != tt.same {
			t.Errorf("sameCalicoMinor(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.same)
		}
	}
}

// goldmaneAPI serves the goldmane Service and its pod to a port-forward
// manager, and tunnels a port-forward to backend.
func goldmaneAPI(t *testing.T, backend string, forwards *atomic.Int32) *rest.Config {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/calico-goldmane/services/goldmane", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"kind":"Service","apiVersion":"v1","metadata":{"name":"goldmane","namespace":"calico-goldmane"},"spec":{"selector":{"k8s-app":"goldmane"}}}`)
	})
	mux.HandleFunc("GET /api/v1/namespaces/calico-goldmane/pods", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"goldmane-1"},"status":{"phase":"Running"}}]}`)
	})
	mux.HandleFunc("POST /api/v1/namespaces/calico-goldmane/pods/goldmane-1/portforward", func(w http.ResponseWriter, r *http.Request) {
		forwards.Add(1)
		if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
			return
		}
		conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, replied <-chan struct{}) error {
			if stream.Headers().Get(corev1.StreamType) == corev1.StreamTypeData {
				go func() {
					<-replied
					defer stream.Close()
					peer, err := net.DialTimeout("tcp", backend, time.Second)
					if err != nil {
						return
					}
					defer peer.Close()
					go func() {
						io.Copy(peer, stream)
						peer.Close()
					}()
					io.Copy(stream, peer)
				}()
			}
			return nil
		})
		if conn != nil {
			<-conn.CloseChan()
		}
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	return &rest.Config{Host: api.URL}
}

func serveGoldmane(t *testing.T, address string) net.Listener {
	t.Helper()
	lis, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("can't listen on %s: %v", address, err)
	}
	srv := grpc.NewServer()
	goldmanepb.RegisterFlowsServer(srv, &fakeGoldmane{list: pagesOf(nil)})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return lis
}

// calicoForConnect is a plaintext Goldmane already detected in
// calico-goldmane, behind a ClusterIP Radar can reach only from inside.
func calicoForConnect(t *testing.T, cfg *rest.Config, inCluster bool, clusterIP string) *CalicoSource {
	t.Helper()
	client := kubernetes.NewForConfigOrDie(cfg)
	c := NewCalicoSource(client)
	c.forwards = portforward.NewManager(client, cfg, "ctx")
	t.Cleanup(c.forwards.Close)
	t.Cleanup(func() { c.Close() })
	c.inCluster, c.namespace, c.clusterIP, c.targetPort = inCluster, "calico-goldmane", clusterIP, goldmanePort
	return c
}

func TestCalicoConnect_Lanes(t *testing.T) {
	goldmane := serveGoldmane(t, "127.0.0.1:0")

	t.Run("in the cluster, direct first", func(t *testing.T) {
		// The direct lane dials the Service's own port, so this needs 7443 free.
		serveGoldmane(t, net.JoinHostPort("127.0.0.1", fmt.Sprint(goldmanePort)))
		var forwards atomic.Int32
		c := calicoForConnect(t, goldmaneAPI(t, goldmane.Addr().String(), &forwards), true, "127.0.0.1")
		info, err := c.Connect(t.Context(), "ctx")
		if err != nil || !info.Connected || info.LocalPort != 0 || forwards.Load() != 0 {
			t.Fatalf("Connect = %+v, %v, %d port-forwards; want a direct connection and no port-forward", info, err, forwards.Load())
		}
	})

	t.Run("in the cluster, port-forward when direct fails", func(t *testing.T) {
		var forwards atomic.Int32
		// 192.0.2.1 is reserved for documentation and routes nowhere.
		c := calicoForConnect(t, goldmaneAPI(t, goldmane.Addr().String(), &forwards), true, "192.0.2.1")
		info, err := c.Connect(t.Context(), "ctx")
		if err != nil || !info.Connected || info.LocalPort == 0 || forwards.Load() != 1 {
			t.Fatalf("Connect = %+v, %v, %d port-forwards; want connected through one port-forward", info, err, forwards.Load())
		}
	})

	t.Run("in the cluster, both lanes fail", func(t *testing.T) {
		c := calicoForConnect(t, goldmaneAPI(t, goldmane.Addr().String(), new(atomic.Int32)), true, "192.0.2.1")
		c.forwards.Close()
		c.forwards = nil
		info, err := c.Connect(t.Context(), "ctx")
		if err != nil || info.Connected || !strings.Contains(info.Error, "Direct connection:") {
			t.Fatalf("Connect = %+v, %v; want an error naming the direct attempt", info, err)
		}
	})

	t.Run("outside the cluster, port-forward only", func(t *testing.T) {
		c := calicoForConnect(t, goldmaneAPI(t, goldmane.Addr().String(), new(atomic.Int32)), false, "127.0.0.1")
		c.forwards.Close()
		c.forwards = nil
		info, err := c.Connect(t.Context(), "ctx")
		if err != nil || info.Connected || strings.Contains(info.Error, "Direct connection") || !strings.Contains(info.Error, "through a port-forward") {
			t.Fatalf("Connect = %+v, %v; want only the port-forward's error", info, err)
		}
	})

	t.Run("outside the cluster, a reachable ClusterIP is not dialed", func(t *testing.T) {
		serveGoldmane(t, net.JoinHostPort("127.0.0.1", fmt.Sprint(goldmanePort)))
		var forwards atomic.Int32
		c := calicoForConnect(t, goldmaneAPI(t, goldmane.Addr().String(), &forwards), false, "127.0.0.1")
		info, err := c.Connect(t.Context(), "ctx")
		if err != nil || !info.Connected || info.LocalPort == 0 || forwards.Load() != 1 {
			t.Fatalf("Connect = %+v, %v, %d port-forwards; want connected through one port-forward", info, err, forwards.Load())
		}
	})
}

func TestCalicoGetFlows_RetriesConnectAtMostOncePerInterval(t *testing.T) {
	// Goldmane needs Whisker's certificate and it is missing, so every connect
	// fails after reading the Secret: each read is one attempt.
	client := fake.NewSimpleClientset(goldmaneObjects(true)...)
	c := NewCalicoSource(client)
	c.namespace, c.mtls, c.currentContext = "calico-system", true, "ctx"
	attempts := func() int {
		n := 0
		for _, a := range client.Actions() {
			if a.GetVerb() == "get" && a.GetResource().Resource == "secrets" {
				n++
			}
		}
		return n
	}

	for i := range 3 {
		resp, err := c.GetFlows(t.Context(), FlowOptions{})
		if err != nil || resp.WarningKind != WarningTransient || !strings.Contains(resp.Warning, "Not connected") {
			t.Fatalf("GetFlows %d = %+v, %v", i, resp, err)
		}
	}
	if got := attempts(); got != 1 {
		t.Fatalf("connect attempts = %d, want 1 within %s", got, calicoRetryInterval)
	}

	c.mu.Lock()
	c.retryAfter = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if _, err := c.GetFlows(t.Context(), FlowOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := attempts(); got != 2 {
		t.Fatalf("connect attempts = %d, want a second one once the interval passed", got)
	}
}
