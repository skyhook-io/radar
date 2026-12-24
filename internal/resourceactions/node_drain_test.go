package resourceactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func drainTestPod(ns, name, ownerKind string, labels map[string]string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(name + "-uid"), Labels: labels},
		Spec:       corev1.PodSpec{NodeName: "worker-1"},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	if ownerKind != "" {
		yes := true
		pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: ownerKind, Name: name + "-owner", UID: "owner-uid", Controller: &yes}}
	}
	return pod
}

func drainTestPDB(ns, name, app string, allowed int32) *policyv1.PodDisruptionBudget {
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}},
		Status:     policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: allowed},
	}
}

// newDrainTestClient builds a node with a Deployment pod (evict), a StatefulSet pod whose
// budget allows no disruption (may-block), a bare pod (skip unless force) and a DaemonSet
// pod (expected skip). Accepted evictions delete the pod, as the kubelet would.
func newDrainTestClient(t *testing.T) (*fake.Clientset, *[]string) {
	t.Helper()
	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-1", ResourceVersion: "41"}},
		drainTestPod("shop", "web-1", "ReplicaSet", map[string]string{"app": "web"}),
		drainTestPod("data", "db-0", "StatefulSet", map[string]string{"app": "db"}),
		drainTestPod("shop", "bare", "", nil),
		drainTestPod("kube-system", "agent-x", "DaemonSet", nil),
		drainTestPDB("shop", "web-pdb", "web", 1),
		drainTestPDB("data", "db-pdb", "db", 0),
	)
	var mu sync.Mutex
	evicted := []string{}
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		mu.Lock()
		evicted = append(evicted, ev.Namespace+"/"+ev.Name)
		mu.Unlock()
		return true, nil, client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), ev.Namespace, ev.Name)
	})
	return client, &evicted
}

func drainDef(t *testing.T) (*Engine, ActionDefinition) {
	t.Helper()
	eng := DefaultEngine()
	def, ok := eng.Lookup(pkgactions.ActionNodeDrain)
	if !ok {
		t.Fatalf("missing %s in DefaultEngine", pkgactions.ActionNodeDrain)
	}
	return eng, def
}

func previewDrain(t *testing.T, client *fake.Clientset, params string) (*pkgactions.PreviewResponse, *Error) {
	t.Helper()
	eng, def := drainDef(t)
	return eng.Preview(context.Background(), def, ActionCall{TypedClient: client}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Name: "worker-1"},
		Parameters: json.RawMessage(params),
	})
}

func executeDrain(t *testing.T, client *fake.Clientset, params string, from *pkgactions.FromPreview) (*pkgactions.ExecuteResponse, int, *Error) {
	t.Helper()
	eng, def := drainDef(t)
	resp, status, _, err := eng.Execute(context.Background(), def, ActionCall{TypedClient: client}, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Name: "worker-1"},
		Parameters:  json.RawMessage(params),
		ExecutionID: "drain-1",
		FromPreview: from,
	})
	return resp, status, err
}

func nodeUnschedulable(t *testing.T, client *fake.Clientset) bool {
	t.Helper()
	node, err := client.CoreV1().Nodes().Get(context.Background(), "worker-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return node.Spec.Unschedulable
}

func TestNodeDrainProtectionBeforeCordon(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, "{}")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestProtectedNamespace("https://cluster", "shop"))
	ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: "owner", Groups: []string{"radar:owner"}})
	eng, def := drainDef(t)
	call := ActionCall{TypedClient: client}
	target := pkgactions.TargetRef{Name: "worker-1"}
	_, previewErr := eng.Preview(ctx, def, call, pkgactions.PreviewRequest{Target: target, Parameters: json.RawMessage("{}")})
	_, _, _, executeErr := eng.Execute(ctx, def, call, pkgactions.ExecuteRequest{
		Target: target, Parameters: json.RawMessage("{}"), ExecutionID: "drain-1", FromPreview: &prev.FromPreview,
	})
	for _, failure := range []*Error{previewErr, executeErr} {
		if failure == nil || failure.Code != pkgactions.ErrCodeForbidden || failure.Dispatch != pkgactions.DispatchNotDispatched || !strings.Contains(failure.Message, "shop/web-1") {
			t.Fatalf("expected protected eviction refusal, got %+v", failure)
		}
	}
	if _, err := k8s.DrainNodeWithClient(ctx, "worker-1", k8s.DrainOptions{}, client); !apierrors.IsForbidden(err) {
		t.Fatalf("direct drain = %v, want forbidden", err)
	}
	if nodeUnschedulable(t, client) || len(*evicted) != 0 {
		t.Fatalf("drain changed the node or evicted pods: %v", *evicted)
	}
}

func TestNodeDrainProtectionIgnoresSkippedPods(t *testing.T) {
	client, _ := newDrainTestClient(t)
	t.Cleanup(k8s.SetTestProtectedNamespace("https://cluster", "kube-system"))
	ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: "owner"})
	eng, def := drainDef(t)
	if _, err := eng.Preview(ctx, def, ActionCall{TypedClient: client}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"}, Parameters: json.RawMessage("{}"),
	}); err != nil {
		t.Fatalf("a skipped DaemonSet pod must not block drain: %v", err)
	}
}

func TestNodeDrainPreviewIsTheDrainPlan(t *testing.T) {
	client, _ := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}

	want, planErr := k8score.PlanNodeDrain(context.Background(), client, "worker-1", k8score.DrainOptions{IgnoreDaemonSets: true})
	if planErr != nil {
		t.Fatal(planErr)
	}
	got := prev.Detail.(*k8score.DrainPlan)
	got.GeneratedAt = want.GeneratedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("preview detail differs from the drain plan:\n got: %+v\nwant: %+v", got, want)
	}
	if want.Summary != (k8score.DrainPlanSummary{Evict: 1, Skip: 2, MayBlock: 1}) {
		t.Fatalf("fixture plan summary = %+v", want.Summary)
	}

	var changes []string
	for _, c := range prev.Changes {
		changes = append(changes, string(c.ChangeType)+" "+c.Object.Kind+" "+c.Object.Namespace+"/"+c.Object.Name)
	}
	wantChanges := []string{"update Node /worker-1", "evict Pod data/db-0", "evict Pod shop/web-1"}
	if !reflect.DeepEqual(changes, wantChanges) {
		t.Fatalf("changes = %v, want %v", changes, wantChanges)
	}
	var codes []string
	for _, w := range prev.Warnings {
		codes = append(codes, w.Code)
	}
	if !reflect.DeepEqual(codes, []string{"pdb_may_block", "pods_left_on_node"}) {
		t.Fatalf("warnings = %+v", prev.Warnings)
	}
	if prev.Target.UID != "node-uid-1" || !strings.HasPrefix(prev.FromPreview.Digest, pkgactions.DigestPrefix) {
		t.Fatalf("preview target/digest = %+v / %s", prev.Target, prev.FromPreview.Digest)
	}
	if nodeUnschedulable(t, client) {
		t.Fatal("preview must not cordon")
	}

	forced, err := previewDrain(t, client, `{"force":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if forced.FromPreview.Digest == prev.FromPreview.Digest {
		t.Fatal("parameters must be bound in the digest")
	}
}

func TestNodeDrainExecuteDrainsTheNode(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{"force":true}`)
	if err != nil {
		t.Fatal(err)
	}
	resp, status, err := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if status != 200 || resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 || resp.Effects[0].Object.Kind != "Node" || resp.Effects[0].Object.UID != "node-uid-1" || resp.Effects[0].ResourceVersion != "41" {
		t.Fatalf("execute = %d %+v", status, resp)
	}
	if !nodeUnschedulable(t, client) {
		t.Fatal("node was not cordoned")
	}
	if len(*evicted) != 3 {
		t.Fatalf("evicted = %v, want web-1, db-0 and bare", *evicted)
	}

	// Executing the same approval again: the node is drained, so nothing is left to do.
	again, err := previewDrain(t, client, `{"force":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Changes) != 0 {
		t.Fatalf("drained node preview changes = %+v, want none", again.Changes)
	}
	resp, _, err = executeDrain(t, client, `{"force":true}`, &again.FromPreview)
	if err != nil || resp.Outcome != pkgactions.OutcomeNoop {
		t.Fatalf("drained node execute = %+v, %v; want noop", resp, err)
	}
}

func TestNodeDrainRefusesAChangedPlan(t *testing.T) {
	for name, mutate := range map[string]func(*fake.Clientset){
		"new pod": func(c *fake.Clientset) {
			_ = c.Tracker().Add(drainTestPod("shop", "web-2", "ReplicaSet", map[string]string{"app": "web"}))
		},
		"pod left": func(c *fake.Clientset) {
			_ = c.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "web-1")
		},
		"pod replaced under the same name": func(c *fake.Clientset) {
			_ = c.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "data", "db-0")
			replacement := drainTestPod("data", "db-0", "StatefulSet", map[string]string{"app": "db"})
			replacement.UID = "db-0-uid-2"
			_ = c.Tracker().Add(replacement)
		},
		"blocking pod appeared": func(c *fake.Clientset) {
			_ = c.Tracker().Add(drainTestPod("shop", "bare-2", "", nil))
		},
		"blocking pod left": func(c *fake.Clientset) {
			_ = c.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "bare")
		},
		"node cordoned": func(c *fake.Clientset) {
			_, _ = c.CoreV1().Nodes().Patch(context.Background(), "worker-1", types.MergePatchType, []byte(`{"spec":{"unschedulable":true}}`), metav1.PatchOptions{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, evicted := newDrainTestClient(t)
			prev, err := previewDrain(t, client, `{}`)
			if err != nil {
				t.Fatal(err)
			}
			mutate(client)
			cordonedBefore := nodeUnschedulable(t, client)
			_, _, err = executeDrain(t, client, `{}`, &prev.FromPreview)
			if err == nil || err.Code != pkgactions.ErrCodePreviewMismatch || err.Retry != pkgactions.RetryReapprove {
				t.Fatalf("execute err = %+v, want preview_mismatch", err)
			}
			if len(*evicted) != 0 || nodeUnschedulable(t, client) != cordonedBefore {
				t.Fatalf("refused drain wrote: evicted=%v", *evicted)
			}
		})
	}

	t.Run("different parameters", func(t *testing.T) {
		client, evicted := newDrainTestClient(t)
		prev, err := previewDrain(t, client, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		_, _, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
		if actErr == nil || actErr.Code != pkgactions.ErrCodePreviewMismatch || len(*evicted) != 0 {
			t.Fatalf("execute err = %+v evicted=%v, want preview_mismatch", actErr, *evicted)
		}
	})
}

func TestNodeDrainStopsOnAPodOutsideTheApproval(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	// The pod lands between the execute-time plan check and the drain's own pod list.
	client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		_ = client.Tracker().Add(drainTestPod("shop", "web-2", "ReplicaSet", map[string]string{"app": "web"}))
		return false, nil, nil
	})
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown || !strings.Contains(actErr.Message, "shop/web-2") || actErr.Partial != nil {
		t.Fatalf("execute err = %+v, want dispatch_unknown naming shop/web-2", actErr)
	}
	if len(*evicted) != 0 || !nodeUnschedulable(t, client) {
		t.Fatalf("evicted=%v cordoned=%v, want nothing evicted on a cordoned node", *evicted, nodeUnschedulable(t, client))
	}
}

func terminatingDrainTestPod(ns, name string) *corev1.Pod {
	pod := drainTestPod(ns, name, "ReplicaSet", map[string]string{"app": "web"})
	pod.DeletionTimestamp = &metav1.Time{}
	return pod
}

func TestNodeDrainDoesNotBindTerminatingPods(t *testing.T) {
	t.Run("one that leaves before execute", func(t *testing.T) {
		client, evicted := newDrainTestClient(t)
		_ = client.Tracker().Add(terminatingDrainTestPod("shop", "web-old"))
		prev, err := previewDrain(t, client, `{"force":true}`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prev.Summary, "evict 3 pods, wait for 1 pod already terminating") {
			t.Fatalf("summary = %q, want separate evicted and already-terminating counts", prev.Summary)
		}
		_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "web-old")
		resp, status, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
		if actErr != nil || status != 200 || resp.Outcome != pkgactions.OutcomeApplied || len(*evicted) != 3 {
			t.Fatalf("execute = %d %+v %v evicted=%v, want applied", status, resp, actErr, *evicted)
		}
	})

	t.Run("cordoned node with only an already-terminating pod is not a noop", func(t *testing.T) {
		client := fake.NewSimpleClientset(
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-1", ResourceVersion: "41"},
				Spec:       corev1.NodeSpec{Unschedulable: true},
			},
			terminatingDrainTestPod("shop", "web-old"),
		)
		prev, err := previewDrain(t, client, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prev.Summary, "evict 0 pods, wait for 1 pod already terminating") {
			t.Fatalf("summary = %q, want 0 evicted and 1 already terminating", prev.Summary)
		}
		// Simulate the pod departing during the wait.
		listCount := 0
		client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			listCount++
			if listCount >= 3 {
				_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "web-old")
			}
			return false, nil, nil
		})
		resp, status, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
		if actErr != nil || status != 200 || resp.Outcome != pkgactions.OutcomeApplied {
			t.Fatalf("execute = %d %+v %v, want applied (not noop)", status, resp, actErr)
		}
	})

	t.Run("one that arrives after the cordon is waited on without sending eviction", func(t *testing.T) {
		client, evicted := newDrainTestClient(t)
		prev, err := previewDrain(t, client, `{"force":true}`)
		if err != nil {
			t.Fatal(err)
		}
		client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
			_ = client.Tracker().Add(terminatingDrainTestPod("shop", "web-old"))
			return false, nil, nil
		})
		// Simulate the kubelet finishing web-old's termination during the wait poll.
		listCount := 0
		client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			listCount++
			if listCount >= 3 {
				_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "web-old")
			}
			return false, nil, nil
		})
		resp, status, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
		if actErr != nil || status != 200 || resp.Outcome != pkgactions.OutcomeApplied || len(*evicted) != 3 {
			t.Fatalf("execute = %d %+v %v evicted=%v, want applied with 3 evictions (not redundant eviction for terminating web-old)", status, resp, actErr, *evicted)
		}
	})
}

func TestNodeDrainRefusesRemovingAndNVSentinelQuarantinedNodes(t *testing.T) {
	now := metav1.Now()
	t.Run("removing nodes refused on preview and execute", func(t *testing.T) {
		cases := map[string]func(*corev1.Node){
			"deleted": func(n *corev1.Node) { n.DeletionTimestamp = &now; n.Finalizers = []string{"x"} },
			"karpenter": func(n *corev1.Node) {
				n.Spec.Taints = []corev1.Taint{{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule}}
			},
			"cluster autoscaler": func(n *corev1.Node) {
				n.Spec.Taints = []corev1.Taint{{Key: "ToBeDeletedByClusterAutoscaler", Value: "1700000000", Effect: corev1.TaintEffectNoSchedule}}
			},
		}
		for name, mutate := range cases {
			t.Run(name, func(t *testing.T) {
				client, evicted := newDrainTestClient(t)
				prev, err := previewDrain(t, client, `{}`)
				if err != nil {
					t.Fatal(err)
				}
				node, _ := client.CoreV1().Nodes().Get(context.Background(), "worker-1", metav1.GetOptions{})
				mutate(node)
				_ = client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), node, "")

				if _, pErr := previewDrain(t, client, `{}`); pErr == nil || pErr.Code != pkgactions.ErrCodeActionNotApplicable {
					t.Fatalf("preview = %+v, want action_not_applicable", pErr)
				}
				if _, _, eErr := executeDrain(t, client, `{}`, &prev.FromPreview); eErr == nil || eErr.Code != pkgactions.ErrCodeActionNotApplicable {
					t.Fatalf("execute = %+v, want action_not_applicable", eErr)
				}
				if len(*evicted) != 0 {
					t.Fatalf("evicted = %v, want nothing evicted", *evicted)
				}
			})
		}
	})

	t.Run("nvsentinel drain ownership refused, dry-run and terminal drain states allowed", func(t *testing.T) {
		cases := []struct {
			name        string
			annotations map[string]string
			labels      map[string]string
			wantRefused bool
		}{
			{name: "active quarantine", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, wantRefused: true},
			{name: "draining", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "draining"}, wantRefused: true},
			{name: "dry-run", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`, "quarantineHealthEventDryRun": "True"}, wantRefused: false},
			{name: "empty quarantine", annotations: map[string]string{"quarantineHealthEvent": "[]"}, wantRefused: false},
			{name: "drain-failed allows manual drain", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "drain-failed"}, wantRefused: false},
			{name: "drain-stopped allows manual drain", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "drain-stopped"}, wantRefused: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				client, evicted := newDrainTestClient(t)
				prev, err := previewDrain(t, client, `{"force":true}`)
				if err != nil {
					t.Fatal(err)
				}
				node, _ := client.CoreV1().Nodes().Get(context.Background(), "worker-1", metav1.GetOptions{})
				node.Annotations = tc.annotations
				node.Labels = tc.labels
				_ = client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), node, "")

				_, pErr := previewDrain(t, client, `{"force":true}`)
				_, _, eErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
				if tc.wantRefused {
					if pErr == nil || pErr.Code != pkgactions.ErrCodeActionNotApplicable {
						t.Fatalf("preview = %+v, want action_not_applicable", pErr)
					}
					if eErr == nil || eErr.Code != pkgactions.ErrCodeActionNotApplicable {
						t.Fatalf("execute = %+v, want action_not_applicable", eErr)
					}
					if len(*evicted) != 0 {
						t.Fatalf("evicted = %v, want none", *evicted)
					}
				} else {
					if pErr != nil {
						t.Fatalf("preview = %+v, want allowed", pErr)
					}
					if eErr != nil {
						t.Fatalf("execute = %+v, want allowed", eErr)
					}
				}
			})
		}
	})

	t.Run("dispatch re-checks removal and nvsentinel on cordoned node before evicting", func(t *testing.T) {
		cases := map[string]func(*corev1.Node){
			"removal taint raced between prepare and patch": func(n *corev1.Node) {
				n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule})
			},
			"nvsentinel quarantine raced between prepare and patch": func(n *corev1.Node) {
				if n.Annotations == nil {
					n.Annotations = map[string]string{}
				}
				n.Annotations["quarantineHealthEvent"] = `{"checkName":"GpuMemWatch"}`
			},
		}
		for name, mutate := range cases {
			t.Run(name, func(t *testing.T) {
				client, evicted := newDrainTestClient(t)
				prev, err := previewDrain(t, client, `{"force":true}`)
				if err != nil {
					t.Fatal(err)
				}
				client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
					obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("nodes"), "", "worker-1")
					if err != nil {
						return true, nil, err
					}
					node := obj.(*corev1.Node).DeepCopy()
					node.Spec.Unschedulable = true
					mutate(node)
					return true, node, nil
				})
				_, _, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
				if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown {
					t.Fatalf("execute = %+v, want dispatch_unknown", actErr)
				}
				if len(*evicted) != 0 {
					t.Fatalf("evicted = %v, want nothing evicted", *evicted)
				}
			})
		}
	})
}

func TestNodeCordonUncordonRemovalAndQuarantineGuards(t *testing.T) {
	eng := DefaultEngine()
	scheme := runtime.NewScheme()
	makeNodeObj := func(unsched bool, taints []any, annotations map[string]any) *unstructured.Unstructured {
		spec := map[string]any{"unschedulable": unsched}
		if taints != nil {
			spec["taints"] = taints
		}
		meta := map[string]any{"name": "worker-1", "uid": "node-uid-1", "resourceVersion": "41"}
		if annotations != nil {
			meta["annotations"] = annotations
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Node",
			"metadata":   meta,
			"spec":       spec,
		}}
	}

	for _, actionID := range []ActionID{pkgactions.ActionNodeCordon, pkgactions.ActionNodeUncordon} {
		def, ok := eng.Lookup(actionID)
		if !ok {
			t.Fatalf("missing %s", actionID)
		}
		for name, taint := range map[string]map[string]any{
			"karpenter":          {"key": "karpenter.sh/disrupted", "effect": "NoSchedule"},
			"cluster autoscaler": {"key": "ToBeDeletedByClusterAutoscaler", "value": "1700000000", "effect": "NoSchedule"},
		} {
			t.Run(string(actionID)+" refuses "+name, func(t *testing.T) {
				dyn := dynamicfake.NewSimpleDynamicClient(scheme, makeNodeObj(actionID == pkgactions.ActionNodeUncordon, []any{taint}, nil))
				_, err := eng.Preview(context.Background(), def, ActionCall{Client: dyn}, pkgactions.PreviewRequest{
					Target: pkgactions.TargetRef{Name: "worker-1"},
				})
				if err == nil || err.Code != pkgactions.ErrCodeActionNotApplicable {
					t.Fatalf("preview = %+v, want action_not_applicable", err)
				}
			})
		}
	}

	// Uncordon remains allowed on an NVSentinel-quarantined node (only Drain is blocked).
	uncordonDef, _ := eng.Lookup(pkgactions.ActionNodeUncordon)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, makeNodeObj(true, nil, map[string]any{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}))
	if _, err := eng.Preview(context.Background(), uncordonDef, ActionCall{Client: dyn}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"},
	}); err != nil {
		t.Fatalf("uncordon preview on quarantined node = %+v, want allowed", err)
	}

	// Malformed Node fails closed rather than silently bypassing the removal check.
	malformed := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Node",
		"metadata":   map[string]any{"name": "worker-1", "uid": "node-uid-1", "resourceVersion": "41"},
		"spec":       map[string]any{"unschedulable": false, "taints": "not-a-list"},
	}}
	cordonDef, _ := eng.Lookup(pkgactions.ActionNodeCordon)
	dynMalformed := dynamicfake.NewSimpleDynamicClient(scheme, malformed)
	if _, err := eng.Preview(context.Background(), cordonDef, ActionCall{Client: dynMalformed}, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Name: "worker-1"},
	}); err == nil || err.Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("malformed node preview = %+v, want action_not_applicable", err)
	}
}

func TestNodeDrainToleratesChurnOfExpectedSkips(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{"force":true}`)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "kube-system", "agent-x")
	_ = client.Tracker().Add(drainTestPod("kube-system", "agent-y", "DaemonSet", nil))
	mirror := drainTestPod("kube-system", "static-1", "", nil)
	mirror.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "hash"}
	_ = client.Tracker().Add(mirror)
	done := drainTestPod("shop", "job-done", "Job", nil)
	done.Status.Phase = corev1.PodSucceeded
	_ = client.Tracker().Add(done)

	resp, status, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
	if actErr != nil || status != 200 || resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("execute = %d %+v %v, want applied", status, resp, actErr)
	}
	if len(*evicted) != 3 {
		t.Fatalf("evicted = %v, want web-1, db-0 and bare", *evicted)
	}
}

func TestNodeDrainTargetRefusals(t *testing.T) {
	client, _ := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("nodes"), "", "worker-1")
	if _, err := previewDrain(t, client, `{}`); err == nil || err.Code != pkgactions.ErrCodeTargetNotFound {
		t.Fatalf("preview of a missing node = %+v, want target_not_found", err)
	}
	if _, _, err := executeDrain(t, client, `{}`, &prev.FromPreview); err == nil || err.Code != pkgactions.ErrCodeTargetNotFound {
		t.Fatalf("execute on a missing node = %+v, want target_not_found", err)
	}

	_ = client.Tracker().Add(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-2"}})
	if _, _, err := executeDrain(t, client, `{}`, &prev.FromPreview); err == nil || err.Code != pkgactions.ErrCodeTargetReplaced {
		t.Fatalf("execute on a replaced node = %+v, want target_replaced", err)
	}
}

func TestNodeDrainReportsAnIncompleteDrain(t *testing.T) {
	client, _ := newDrainTestClient(t)
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() == "eviction" && a.GetNamespace() == "data" {
			return true, nil, apierrors.NewInternalError(errors.New("etcd unavailable"))
		}
		return false, nil, nil
	})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown || actErr.Partial != nil {
		t.Fatalf("execute err = %+v, want dispatch_unknown: an eviction whose result is unknown is not partial", actErr)
	}
	for _, want := range []string{"incomplete", "1 eviction was accepted", "evictions that failed: data/db-0", "shop/bare (not managed by a controller"} {
		if !strings.Contains(actErr.Message, want) {
			t.Errorf("message %q lacks %q", actErr.Message, want)
		}
	}
	if strings.Contains(actErr.Message, "etcd unavailable") {
		t.Errorf("message %q exposes the Kubernetes error", actErr.Message)
	}
	if !nodeUnschedulable(t, client) {
		t.Fatal("node should stay cordoned after a partial drain")
	}
}

func TestNodeDrainCordonedNodeWithPodsLeftIsNotANoop(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "web-1")
	_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "data", "db-0")
	_, _ = client.CoreV1().Nodes().Patch(context.Background(), "worker-1", types.MergePatchType, []byte(`{"spec":{"unschedulable":true}}`), metav1.PatchOptions{})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(prev.Changes) != 0 {
		t.Fatalf("changes = %+v, want none", prev.Changes)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodePartiallyApplied || !strings.Contains(actErr.Message, "left in place: shop/bare") ||
		actErr.Partial == nil || actErr.Partial.RemainingTotal != 1 || actErr.Partial.Remaining[0].State != pkgactions.RemainingLeftInPlace {
		t.Fatalf("execute err = %+v, want partially_applied naming shop/bare", actErr)
	}
	if len(*evicted) != 0 {
		t.Fatalf("evicted = %v", *evicted)
	}
}

func TestNodeDrainFailureAfterCordonIsNotUndispatched(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var cordoned bool
	client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		cordoned = true
		return false, nil, nil
	})
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if cordoned {
			return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("denied"))
		}
		return false, nil, nil
	})
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown || !strings.Contains(actErr.Message, "is cordoned") {
		t.Fatalf("execute err = %+v, want dispatch_unknown saying the node is cordoned", actErr)
	}
	if !nodeUnschedulable(t, client) || len(*evicted) != 0 {
		t.Fatalf("cordoned=%v evicted=%v", nodeUnschedulable(t, client), *evicted)
	}
}

func TestNodeDrainRefusedCordonIsNotDispatched(t *testing.T) {
	client, _ := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("nodes"), "worker-1", errors.New("denied"))
	})
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeForbidden || actErr.Dispatch != pkgactions.DispatchNotDispatched {
		t.Fatalf("execute err = %+v, want forbidden not_dispatched", actErr)
	}
}

func TestNodeDrainCordonIsGuardedByTheApprovedUID(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var patch string
	client.PrependReactor("patch", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		patch = string(a.(k8stesting.PatchAction).GetPatch())
		return true, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Node").GroupKind(), "worker-1", field.ErrorList{
			field.Invalid(field.NewPath("metadata", "uid"), "node-uid-1", "field is immutable"),
		})
	})
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if !strings.Contains(patch, `"uid":"node-uid-1"`) {
		t.Fatalf("cordon patch %s does not carry the approved UID", patch)
	}
	if actErr == nil || actErr.Code != pkgactions.ErrCodeTargetReplaced || actErr.Dispatch != pkgactions.DispatchNotDispatched || len(*evicted) != 0 {
		t.Fatalf("execute err = %+v evicted=%v, want target_replaced not_dispatched", actErr, *evicted)
	}
}

func TestNodeDrainStopsWhenTheCordonIsNotStored(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-1"}}, nil
	})
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || len(*evicted) != 0 {
		t.Fatalf("execute err = %+v evicted=%v, want dispatch_unknown with no evictions", actErr, *evicted)
	}
}

func TestNodeDrainEvictionNamespaces(t *testing.T) {
	succeeded := drainTestPod("batch", "done", "Job", nil)
	succeeded.Status.Phase = corev1.PodSucceeded
	pods := []corev1.Pod{
		*drainTestPod("shop", "web-1", "ReplicaSet", nil),
		*drainTestPod("shop", "bare", "", nil),
		*drainTestPod("data", "db-0", "StatefulSet", nil),
		*drainTestPod("kube-system", "agent-x", "DaemonSet", nil),
		*terminatingDrainTestPod("leaving", "web-old"),
		*succeeded,
	}
	if got := NodeDrainEvictionNamespaces(pods); !reflect.DeepEqual(got, []string{"data", "shop"}) {
		t.Fatalf("namespaces = %v", got)
	}
}

func shortenNodeDrainTimeout(t *testing.T) {
	t.Helper()
	restore := nodeDrainTimeout
	nodeDrainTimeout = 300 * time.Millisecond
	t.Cleanup(func() { nodeDrainTimeout = restore })
}

func pdbRefusal() error {
	err := apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget: secret-pdb", 0)
	err.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "secret-pdb needs 1 healthy pod"}}
	return err
}

func TestNodeDrainReportsAPartialDrain(t *testing.T) {
	shortenNodeDrainTimeout(t)
	client, _ := newDrainTestClient(t)
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if a.GetNamespace() == "data" {
			return true, nil, pdbRefusal()
		}
		// Accepted, but web-1 is still shutting down at the deadline.
		pod := drainTestPod("shop", "web-1", "ReplicaSet", map[string]string{"app": "web"})
		pod.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		return true, nil, client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), pod, "shop")
	})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Status != 503 || actErr.Code != pkgactions.ErrCodePartiallyApplied ||
		actErr.Dispatch != pkgactions.DispatchPartial || actErr.Retry != pkgactions.RetryReapprove ||
		actErr.AuditOutcome != "partial" || actErr.ExecutionID != "drain-1" {
		t.Fatalf("execute err = %+v, want 503 partially_applied/partial/reapprove", actErr)
	}
	bareReason := k8score.ClassifyPodForDrain(*drainTestPod("shop", "bare", "", nil), nodeDrainOptions(pkgactions.DrainParams{}), nil).Reason
	want := &pkgactions.PartialOutcome{
		Remaining: []pkgactions.RemainingObject{
			{Object: pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "data", Name: "db-0", UID: "db-0-uid"}, State: pkgactions.RemainingPDBBlocked},
			{Object: pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "bare", UID: "bare-uid"}, State: pkgactions.RemainingLeftInPlace, Reason: bareReason},
			{Object: pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "web-1", UID: "web-1-uid"}, State: pkgactions.RemainingTerminating},
		},
		RemainingTotal: 3,
	}
	if !reflect.DeepEqual(actErr.Partial, want) {
		t.Fatalf("partial = %+v, want %+v", actErr.Partial, want)
	}
	wantMsg := "drain of Node worker-1 is incomplete: the node is cordoned and 1 eviction was accepted; still on the node: shop/web-1; " +
		"evictions that failed: data/db-0; left in place: shop/bare (" + bareReason + ")"
	if actErr.Message != wantMsg {
		t.Fatalf("message = %q, want %q", actErr.Message, wantMsg)
	}
	wire := actErr.Response()
	if wire.Dispatch != pkgactions.DispatchPartial || wire.Retry != pkgactions.RetryReapprove || !reflect.DeepEqual(wire.Partial, want) {
		t.Fatalf("wire envelope = %+v", wire)
	}
	encoded, _ := json.Marshal(wire)
	if strings.Contains(string(encoded), "secret-pdb") {
		t.Fatalf("envelope exposes the Kubernetes error: %s", encoded)
	}
	if !nodeUnschedulable(t, client) {
		t.Fatal("node should stay cordoned after a partial drain")
	}
}

func TestNodeDrainStaysUnknownWhenTheFinalCheckFails(t *testing.T) {
	shortenNodeDrainTimeout(t)
	client, _ := newDrainTestClient(t)
	var mu sync.Mutex
	accepted := false
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if a.GetNamespace() == "data" {
			return true, nil, pdbRefusal()
		}
		mu.Lock()
		accepted = true
		mu.Unlock()
		return true, nil, nil
	})
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if accepted {
			return true, nil, apierrors.NewServiceUnavailable("pods unavailable")
		}
		return false, nil, nil
	})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown || actErr.Partial != nil {
		t.Fatalf("execute err = %+v, want dispatch_unknown when the remaining pods could not be checked", actErr)
	}
}

func TestNodeDrainCapsThePartialList(t *testing.T) {
	client, _ := newDrainTestClient(t)
	for i := 0; i < 104; i++ {
		_ = client.Tracker().Add(drainTestPod("shop", fmt.Sprintf("bare-%03d", i), "", nil))
	}
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodePartiallyApplied || actErr.Partial == nil {
		t.Fatalf("execute err = %+v, want partially_applied", actErr)
	}
	p := actErr.Partial
	if p.RemainingTotal != 105 || len(p.Remaining) != pkgactions.MaxPartialRemaining {
		t.Fatalf("remaining = %d of %d, want %d of 105", len(p.Remaining), p.RemainingTotal, pkgactions.MaxPartialRemaining)
	}
	if p.Remaining[0].Object.Name != "bare" || p.Remaining[1].Object.Name != "bare-000" || p.Remaining[99].Object.Name != "bare-098" {
		t.Fatalf("remaining is not sorted by name: first %q, %q, last %q", p.Remaining[0].Object.Name, p.Remaining[1].Object.Name, p.Remaining[99].Object.Name)
	}
}

func TestDrainPartialOutcomeNeedsEveryRemainingPodAccountedFor(t *testing.T) {
	ref := func(name string) k8score.DrainPodRef {
		return k8score.DrainPodRef{Namespace: "shop", Name: name, UID: types.UID(name + "-uid")}
	}
	failure := func(name string, reason k8score.DrainEvictionFailureReason) k8score.DrainEvictionFailure {
		return k8score.DrainEvictionFailure{DrainPodRef: ref(name), Reason: reason}
	}
	notAttempted := &k8score.DrainResult{
		Outcome:          k8score.DrainIncomplete,
		Errors:           []string{"shop/web-2: deadline"},
		EvictionFailures: []k8score.DrainEvictionFailure{failure("web-2", k8score.DrainEvictionNotAttempted)},
	}
	if got := drainPartialOutcome(notAttempted); got == nil || got.Remaining[0].State != pkgactions.RemainingNotAttempted || got.Remaining[0].Object.UID != "web-2-uid" {
		t.Fatalf("not attempted = %+v", got)
	}

	for name, r := range map[string]*k8score.DrainResult{
		"an eviction with an unknown result": {
			Outcome:          k8score.DrainIncomplete,
			Errors:           []string{"a", "b"},
			EvictionFailures: []k8score.DrainEvictionFailure{failure("web-1", k8score.DrainEvictionPDBBlocked), failure("web-2", k8score.DrainEvictionUnknown)},
		},
		"unconfirmed pods": {
			Outcome:          k8score.DrainIncomplete,
			Errors:           []string{"a"},
			EvictionFailures: []k8score.DrainEvictionFailure{failure("web-1", k8score.DrainEvictionPDBBlocked)},
			UnconfirmedPods:  []string{"shop/web-3"},
		},
		"a failed final check": {
			Outcome:           k8score.DrainIncomplete,
			Errors:            []string{"a"},
			EvictionFailures:  []k8score.DrainEvictionFailure{failure("web-1", k8score.DrainEvictionPDBBlocked)},
			VerificationError: "list failed",
		},
		"a remaining pod not being deleted": {
			Outcome:        k8score.DrainIncomplete,
			PendingPods:    []string{"shop/web-1"},
			PendingPodRefs: []k8score.DrainPendingPod{{DrainPodRef: ref("web-1")}},
		},
		"pods outside the approval": {Outcome: k8score.DrainIncomplete, UnapprovedPods: []string{"shop/web-9"}},
		"nothing remaining":         {Outcome: k8score.DrainIncomplete},
	} {
		if got := drainPartialOutcome(r); got != nil {
			t.Errorf("%s: partial = %+v, want none", name, got)
		}
	}
}

func TestNodeDrainReconcilesDepartedBlockingPods(t *testing.T) {
	shortenNodeDrainTimeout(t)
	client, _ := newDrainTestClient(t)
	var once sync.Once
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if a.GetNamespace() == "data" {
			// While db-0 stays PDB-blocked, the skipped bare pod finishes and leaves the node.
			once.Do(func() {
				_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "shop", "bare")
			})
			return true, nil, pdbRefusal()
		}
		return false, nil, nil
	})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodePartiallyApplied || actErr.Dispatch != pkgactions.DispatchPartial {
		t.Fatalf("execute err = %+v, want partially_applied", actErr)
	}
	want := &pkgactions.PartialOutcome{
		Remaining: []pkgactions.RemainingObject{
			{Object: pkgactions.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "data", Name: "db-0", UID: "db-0-uid"}, State: pkgactions.RemainingPDBBlocked},
		},
		RemainingTotal: 1,
	}
	if !reflect.DeepEqual(actErr.Partial, want) {
		t.Fatalf("partial = %+v, want %+v", actErr.Partial, want)
	}
	if strings.Contains(actErr.Message, "shop/bare") {
		t.Fatalf("message still mentions departed bare pod: %q", actErr.Message)
	}
}

func TestNodeDrainStaysUnknownWhenFinalReconcileFailsWithoutEvictions(t *testing.T) {
	shortenNodeDrainTimeout(t)
	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", UID: "node-uid-1", ResourceVersion: "41"}},
		drainTestPod("data", "db-0", "StatefulSet", map[string]string{"app": "db"}),
		drainTestPod("shop", "bare", "", nil),
		drainTestPDB("data", "db-pdb", "db", 0),
	)
	var refused sync.Once
	var failLists bool
	var mu sync.Mutex
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		refused.Do(func() {
			mu.Lock()
			failLists = true
			mu.Unlock()
		})
		return true, nil, pdbRefusal()
	})
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		shouldFail := failLists
		mu.Unlock()
		if shouldFail {
			return true, nil, apierrors.NewServiceUnavailable("pods unavailable")
		}
		return false, nil, nil
	})
	prev, err := previewDrain(t, client, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, actErr := executeDrain(t, client, `{}`, &prev.FromPreview)
	if actErr == nil || actErr.Code != pkgactions.ErrCodeDispatchUnknown || actErr.Dispatch != pkgactions.DispatchUnknown || actErr.Partial != nil {
		t.Fatalf("execute err = %+v, want dispatch_unknown when final reconcile fails", actErr)
	}
}

func TestNodeDrainCordonsOnceWithUIDOnly(t *testing.T) {
	client, _ := newDrainTestClient(t)
	var nodePatches []string
	client.PrependReactor("patch", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		pa := a.(k8stesting.PatchAction)
		nodePatches = append(nodePatches, string(pa.GetPatch()))
		return false, nil, nil
	})
	prev, err := previewDrain(t, client, `{"force":true}`)
	if err != nil {
		t.Fatal(err)
	}
	res, _, actErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
	if actErr != nil {
		t.Fatalf("execute err = %+v", actErr)
	}
	if res == nil || res.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("outcome = %+v, want applied", res)
	}
	if len(nodePatches) != 1 {
		t.Fatalf("node patches = %d (%v), want exactly 1 UID-bound cordon", len(nodePatches), nodePatches)
	}
	if !strings.Contains(nodePatches[0], `"uid":"node-uid-1"`) {
		t.Fatalf("cordon patch = %s, want UID precondition", nodePatches[0])
	}
}

func TestNodeActionsStayAvailableWhileHyperPodReplacementIsPending(t *testing.T) {
	client, evicted := newDrainTestClient(t)
	node, err := client.CoreV1().Nodes().Get(context.Background(), "worker-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	node.Labels = map[string]string{"sagemaker.amazonaws.com/node-health-status": "UnschedulablePendingReplacement"}
	if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), node, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(node)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectRemovingNode(&unstructured.Unstructured{Object: raw}, "Node worker-1", time.Now()); err != nil {
		t.Fatalf("cordon check = %v, want allowed", err)
	}
	prev, pErr := previewDrain(t, client, `{"force":true}`)
	if pErr != nil {
		t.Fatalf("preview = %+v, want allowed", pErr)
	}
	resp, _, eErr := executeDrain(t, client, `{"force":true}`, &prev.FromPreview)
	if eErr != nil || resp.Outcome != pkgactions.OutcomeApplied || len(*evicted) == 0 {
		t.Fatalf("execute = %+v %+v evicted=%v, want applied", resp, eErr, *evicted)
	}
}
