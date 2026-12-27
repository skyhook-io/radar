package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func topNodesTestPod(namespace, name, node, cpuReq, cpuLim, memLim string) *corev1.Pod {
	limits := corev1.ResourceList{}
	if cpuLim != "" {
		limits[corev1.ResourceCPU] = resource.MustParse(cpuLim)
	}
	if memLim != "" {
		limits[corev1.ResourceMemory] = resource.MustParse(memLim)
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpuReq), corev1.ResourceMemory: resource.MustParse("128Mi")},
			Limits:   limits,
		}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func topNodesTestNode(name, cpu, memory string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

// big (16 CPU) and small (2 CPU), metrics for both; quiet (4 CPU) has none.
// mine/a on big, hidden/b on small (no memory limit), hidden/c on big.
func initTopNodesFixture(t *testing.T) {
	t.Helper()
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(invalidateTestPermCache)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mine"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "hidden"}},
		topNodesTestNode("big", "16", "64Gi"),
		topNodesTestNode("small", "2", "8Gi"),
		topNodesTestNode("quiet", "4", "16Gi"),
		topNodesTestPod("mine", "a", "big", "2", "4", "4Gi"),
		topNodesTestPod("hidden", "b", "small", "1", "3", ""),
		topNodesTestPod("hidden", "c", "big", "500m", "1", "1Gi"),
	)); err != nil {
		t.Fatal(err)
	}
	stop, err := k8s.InitTestNodeMetrics("big", "small")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
}

func callTopNodes(t *testing.T, ctx context.Context, input topResourcesInput) (topNodesAnswer, string) {
	t.Helper()
	input.Kind = "nodes"
	result, _, err := handleTopResources(ctx, nil, input)
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var answer topNodesAnswer
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if err := answer.PodCoverage.Validate(); err != nil {
		t.Fatalf("podCoverage: %v (%s)", err, text)
	}
	return answer, text
}

func asUser(t *testing.T, name string, namespaces []string) context.Context {
	t.Helper()
	perms := &pkgauth.UserPermissions{AllowedNamespaces: namespaces}
	perms.SetCanI("list", "", "nodes", "", true)
	seedTestPermCache(name, nil, perms)
	return pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: name})
}

func rowNamed(t *testing.T, a topNodesAnswer, name string) topNodeItem {
	t.Helper()
	for _, item := range a.Items {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("no row %q in %+v", name, a.Items)
	return topNodeItem{}
}

func names(a topNodesAnswer) string {
	s := make([]string, len(a.Items))
	for i, item := range a.Items {
		s[i] = item.Name
	}
	return strings.Join(s, ",")
}

func TestTopNodes_ExactFiguresAndNodesWithoutMetrics(t *testing.T) {
	initTopNodesFixture(t)
	a, text := callTopNodes(t, context.Background(), topResourcesInput{})
	if a.Certainty != capacityapi.CertaintyExact || a.TotalNodes != 3 || a.NoMetrics != 1 || len(a.Items) != 3 {
		t.Fatalf("answer %s", text)
	}
	big := rowNamed(t, a, "big")
	if *big.PodCount != 2 || *big.CPURequestMilli != 2500 || *big.CPULimitsMilli != 5000 || *big.MemoryLimitsMi != 5120 ||
		*big.CPUUnlimitedPods != 0 || *big.MemoryUnlimitedPods != 0 || big.Status != "Ready" {
		t.Fatalf("big %+v", big)
	}
	if big.CPURequestPercent != "16%" || big.CPULimitsPercent != "31%" {
		t.Fatalf("big percents %q %q", big.CPURequestPercent, big.CPULimitsPercent)
	}
	small := rowNamed(t, a, "small")
	if *small.CPULimitsMilli != 3000 || small.CPULimitsPercent != "150%" || *small.MemoryUnlimitedPods != 1 {
		t.Fatalf("small %+v", small)
	}
	quiet := rowNamed(t, a, "quiet")
	if quiet.CPUMilli != nil || quiet.CPUPercent != "" || quiet.PodCount == nil || *quiet.PodCount != 0 || quiet.CPURequestPercent != "0%" {
		t.Fatalf("a node without metrics keeps its sums and has no usage: %+v", quiet)
	}
	if !strings.Contains(a.Summary, "1 node has no metrics-server reading") || !strings.Contains(a.Summary, "exact") {
		t.Fatalf("summary %q", a.Summary)
	}
	for _, noise := range []string{`"cpu":`, `"memory":`, `"cpuAllocatable":`, `"cpuLimitMilli"`} {
		if strings.Contains(text, noise) {
			t.Fatalf("answer carries %s: %s", noise, text)
		}
	}
}

// Same orders as the Nodes list: usage and exact sums by share of
// allocatable, a node without a reading last on usage.
func TestTopNodes_SortsLikeTheNodesList(t *testing.T) {
	initTopNodesFixture(t)
	for sortBy, want := range map[string]string{
		"":                 "small,big,quiet", // 100m of 2 CPU beats 100m of 16; quiet has no reading
		"cpu_requested":    "small,big,quiet", // 50% beats 16%
		"cpu_limits":       "small,big,quiet", // 150% beats 31%
		"memory_limits":    "big,quiet,small", // 8%; quiet and small tie at 0, the name breaks it
		"memory_requested": "small,big,quiet",
	} {
		a, _ := callTopNodes(t, context.Background(), topResourcesInput{Sort: sortBy})
		if got := names(a); got != want {
			t.Errorf("sort %q: %s, want %s", sortBy, got, want)
		}
	}
	if _, _, err := handleTopResources(context.Background(), nil, topResourcesInput{Kind: "nodes", Sort: "pods"}); err == nil {
		t.Fatal("unknown node sort accepted")
	}
	if _, _, err := handleTopResources(context.Background(), nil, topResourcesInput{Kind: "pods", Sort: "cpu_limits"}); err == nil {
		t.Fatal("node sort accepted for pods")
	}
}

func TestTopNodes_LimitedUserGetsLowerBounds(t *testing.T) {
	initTopNodesFixture(t)
	a, text := callTopNodes(t, asUser(t, "bob", []string{"mine"}), topResourcesInput{Sort: "cpu_requested"})
	if a.Certainty != capacityapi.CertaintyLowerBound {
		t.Fatalf("certainty %q: %s", a.Certainty, text)
	}
	big, small := rowNamed(t, a, "big"), rowNamed(t, a, "small")
	if *big.PodCount != 1 || *big.CPURequestMilli != 2000 || *big.CPULimitsMilli != 4000 || big.CPURequestPercent != "" || big.CPULimitsPercent != "" {
		t.Fatalf("big %+v", big)
	}
	if *small.PodCount != 0 || *small.CPULimitsMilli != 0 {
		t.Fatalf("small counts hidden Pods: %+v", small)
	}
	// A lower bound sorts by amount, as the Nodes list does.
	if got := names(a); got != "big,quiet,small" {
		t.Fatalf("order %s", got)
	}
	if !strings.Contains(a.Summary, "lower bounds") || !strings.Contains(a.Summary, "mine") {
		t.Fatalf("summary %q", a.Summary)
	}
}

// The share would be of hidden Pods too, so a partial ranking is by amount and
// says so.
func TestTopNodes_PartialRanksByAmountAndSaysSo(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mine"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "hidden"}},
		topNodesTestNode("large", "32", "64Gi"), topNodesTestNode("tiny", "2", "8Gi"),
		topNodesTestPod("mine", "a", "large", "1", "4", "1Gi"), topNodesTestPod("mine", "b", "tiny", "1", "2", "1Gi"),
	)); err != nil {
		t.Fatal(err)
	}
	partial, _ := callTopNodes(t, asUser(t, "gail", []string{"mine"}), topResourcesInput{Sort: "cpu_limits"})
	if names(partial) != "large,tiny" || !strings.Contains(partial.Summary, "ranked by visible CPU limits (the amount, not the share of the node)") {
		t.Fatalf("%s: %q", names(partial), partial.Summary)
	}
	exact, _ := callTopNodes(t, context.Background(), topResourcesInput{Sort: "cpu_limits"})
	if names(exact) != "tiny,large" || !strings.Contains(exact.Summary, "ranked by CPU limits as a share of allocatable") {
		t.Fatalf("%s: %q", names(exact), exact.Summary)
	}
}

func TestTopNodes_NoPodAccessLeavesFiguresOut(t *testing.T) {
	initTopNodesFixture(t)
	a, text := callTopNodes(t, asUser(t, "dave", []string{}), topResourcesInput{})
	if a.Certainty != capacityapi.CertaintyUnknown || len(a.PodCoverage.Gaps) == 0 {
		t.Fatalf("answer %s", text)
	}
	for _, item := range a.Items {
		if item.PodCount != nil || item.CPURequestMilli != nil || item.CPULimitsMilli != nil || item.MemoryUnlimitedPods != nil {
			t.Fatalf("unknown sums leaked a figure: %+v", item)
		}
	}
	if !strings.Contains(a.Summary, "left out: you can't list Pods in any namespace.") || strings.Contains(a.Summary, "still count") {
		t.Fatalf("summary %q", a.Summary)
	}
	if a, _ := callTopNodes(t, asUser(t, "dave", []string{}), topResourcesInput{Sort: "cpu_limits"}); !strings.Contains(a.Summary, "in name order") || strings.Contains(a.Summary, ", ranked by") {
		t.Fatalf("summary claims a ranking it has no figures for: %q", a.Summary)
	}
}

// A Pod waiting for a node is on none, so the summary must not say the
// namespace has no Pods.
func TestTopNodes_SummaryCountsOnlyPodsOnNodes(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestResourceCache(fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		topNodesTestNode("n", "4", "8Gi"),
		topNodesTestPod("shop", "waiting", "", "8", "8", "1Gi"),
	)); err != nil {
		t.Fatal(err)
	}
	a, _ := callTopNodes(t, asUser(t, "erin", []string{"shop"}), topResourcesInput{})
	if !strings.Contains(a.Summary, `no pods active on nodes in namespace "shop"`) {
		t.Fatalf("summary %q", a.Summary)
	}
}

// Status is the Nodes list's word, so a node on its way out never reads Ready.
func TestTopNodes_StatusSaysRemovalAndCordon(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	leaving, cordoned := topNodesTestNode("leaving", "4", "8Gi"), topNodesTestNode("cordoned", "4", "8Gi")
	leaving.Spec.Taints = []corev1.Taint{{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule}}
	cordoned.Spec.Unschedulable = true
	if err := k8s.InitTestResourceCache(fake.NewClientset(leaving, cordoned, topNodesTestNode("fine", "4", "8Gi"))); err != nil {
		t.Fatal(err)
	}
	a, _ := callTopNodes(t, context.Background(), topResourcesInput{})
	for name, want := range map[string]string{"leaving": "Removing (Karpenter)", "cordoned": "Cordoned", "fine": "Ready"} {
		if got := rowNamed(t, a, name).Status; got != want {
			t.Errorf("%s status = %q, want %q", name, got, want)
		}
	}
}

func TestTopNodes_LimitAndNext(t *testing.T) {
	initTopNodesFixture(t)
	a, _ := callTopNodes(t, context.Background(), topResourcesInput{Limit: 2})
	if len(a.Items) != 2 || a.TotalNodes != 3 || !strings.Contains(a.Next, "Raise limit") || !strings.HasPrefix(a.Summary, "2 of 3 nodes") {
		t.Fatalf("answer %+v", a)
	}
}

// Diagnose's ranking card reads cpuLimitMilli/memoryLimitMi as a Pod's limit
// and draws usage against it. Node rows name summed limits differently so the
// card never shows them as a ceiling.
func TestTopNodes_NodeLimitsAreNotPodLimitFields(t *testing.T) {
	initTopNodesFixture(t)
	_, text := callTopNodes(t, context.Background(), topResourcesInput{})
	if strings.Contains(text, `"cpuLimitMilli"`) || strings.Contains(text, `"memoryLimitMi"`) || !strings.Contains(text, `"cpuLimitsMilli"`) {
		t.Fatalf("node rows use the Pod limit field names: %s", text)
	}
}

func TestTopNodes_AnswerSizeAt100Nodes(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	nodes := make([]string, 0, 100)
	client := fake.NewClientset()
	for i := range 100 {
		name := fmt.Sprintf("ip-10-0-%03d-%03d.eu-west-1.compute.internal", i/10, i)
		nodes = append(nodes, name)
		if _, err := client.CoreV1().Nodes().Create(context.Background(), topNodesTestNode(name, "16", "64Gi"), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.CoreV1().Pods("default").Create(context.Background(), topNodesTestPod("default", fmt.Sprintf("p-%d", i), name, "1", "2", ""), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	stop, err := k8s.InitTestNodeMetrics(nodes...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	_, text := callTopNodes(t, context.Background(), topResourcesInput{Limit: 100})
	// About 500 bytes a row with long node names; 64 KB leaves room for the
	// summary and coverage without letting a row double unnoticed.
	if len(text) > 64*1024 {
		t.Fatalf("answer for 100 nodes is %d bytes", len(text))
	}
	t.Logf("100 nodes: %d bytes", len(text))
}

func TestSharePercentMatchesTheNodesList(t *testing.T) {
	for _, tc := range []struct {
		value, alloc float64
		want         string
	}{
		{0, 4, "0%"}, {0.01, 4, "<1%"}, {1, 4, "25%"}, {3.999, 4, "99.9%"}, {4, 4, "100%"}, {4.001, 4, ">100%"}, {6, 4, "150%"}, {1, 0, ""},
	} {
		if got := sharePercent(tc.value, tc.alloc); got != tc.want {
			t.Errorf("sharePercent(%v, %v) = %q, want %q", tc.value, tc.alloc, got, tc.want)
		}
	}
}

// Ranks on exact figures, not the rounded ones in the row: 1.9m of 4 CPU
// (0.0475%) beats 1.1m of 3 (0.0367%) though both rows read 1m.
func TestTopNodes_RanksOnExactFigures(t *testing.T) {
	cpu := func(name string, cpuAlloc int64, usage int64) (*corev1.Node, k8s.TopNodeMetrics) {
		n := topNodesTestNode(name, fmt.Sprint(cpuAlloc), "8Gi")
		return n, k8s.TopNodeMetrics{Name: name, CPU: usage}
	}
	a, ma := cpu("a", 4, 1_900_000)
	b, mb := cpu("b", 3, 1_100_000)
	usage := map[string]k8s.TopNodeMetrics{"a": ma, "b": mb}
	rowA, _ := topNodeRow(a, usage, nil, capacityapi.CertaintyUnknown, nodeSortCPU)
	rowB, _ := topNodeRow(b, usage, nil, capacityapi.CertaintyUnknown, nodeSortCPU)
	if *rowA.CPUMilli != 1 || *rowB.CPUMilli != 1 || rowA.sortValue <= rowB.sortValue {
		t.Fatalf("a %v (%dm) should outrank b %v (%dm)", rowA.sortValue, *rowA.CPUMilli, rowB.sortValue, *rowB.CPUMilli)
	}
}

// Without any metrics sample the answer says so the way other rankings do, so
// Diagnose's card shows the "Live metrics" limitation, and the rows keep the sums.
func TestTopNodes_NoMetricsAtAll(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestResourceCache(fake.NewClientset(topNodesTestNode("n1", "4", "8Gi"), topNodesTestPod("ns", "p", "n1", "1", "2", ""))); err != nil {
		t.Fatal(err)
	}
	a, text := callTopNodes(t, context.Background(), topResourcesInput{})
	if a.MetricsAvailable || a.Reason == "" || len(a.Items) != 1 || a.Items[0].CPURequestMilli == nil || *a.Items[0].CPURequestMilli != 1000 {
		t.Fatalf("answer %s", text)
	}
}

// Nodes Radar doesn't collect fail the call with the reason, not "0 of 0 nodes".
func TestTopNodes_NodesNotCollected(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(topNodesTestNode("n1", "4", "8Gi")), map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	_, _, err := handleTopResources(context.Background(), nil, topResourcesInput{Kind: "nodes"})
	var re *readError
	if !errors.As(err, &re) || re.code == "" {
		t.Fatalf("err = %v", err)
	}
	t.Logf("code %s: %v", re.code, err)
}
