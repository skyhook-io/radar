package k8score

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

func TestDrainNodeDistinguishesFailedVerificationFromPresence(t *testing.T) {
	for _, recoverList := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%t", recoverList), func(t *testing.T) {
			shortenDrainPoll(t)
			pod := drainTestPod("web-1")
			pod.UID = "old-web-uid"
			client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
			lists := 0
			client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				lists++
				if lists == 1 {
					return false, nil, nil
				}
				if recoverList && lists > 2 {
					return true, &corev1.PodList{}, nil
				}
				return true, nil, fmt.Errorf("pod listing unavailable")
			})
			acceptEvictions(client, func() {
				if err := client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), pod.Namespace, pod.Name); err != nil {
					t.Fatal(err)
				}
			})
			result, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{WaitForDeletion: true, Timeout: 50 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.PendingPods) != 0 {
				t.Fatalf("a failed read is not observed presence: %+v", result)
			}
			if recoverList {
				if result.Outcome != DrainComplete || result.VerificationError != "" || len(result.UnconfirmedPods) != 0 {
					t.Fatalf("recovered read must clear uncertainty: %+v", result)
				}
			} else if result.Outcome != DrainUnconfirmed || result.VerificationError != "pod listing unavailable" || len(result.UnconfirmedPods) != 1 || result.UnconfirmedPods[0] != "shop/web-1" {
				t.Fatalf("missing verification evidence: %+v", result)
			}
		})
	}
}

func TestDrainNodeSkipsFinalVerificationAfterCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pod := drainTestPod("web-1")
	pod.UID = "old-web-uid"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
	lists := 0
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists++
		return false, nil, nil
	})
	acceptEvictions(client, cancel)
	result, err := DrainNode(ctx, client, "worker-1", DrainOptions{WaitForDeletion: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if lists != 1 {
		t.Fatalf("caller cancellation must prevent further verification reads; got %d lists", lists)
	}
	if result.Outcome != DrainUnconfirmed || result.VerificationError != context.Canceled.Error() || len(result.UnconfirmedPods) != 1 || len(result.PendingPods) != 0 {
		t.Fatalf("canceled verification must stay unconfirmed: %+v", result)
	}
}

func TestDrainTimeout(t *testing.T) {
	tests := []struct {
		name string
		opts DrainOptions
		want time.Duration
	}{
		{name: "explicit timeout wins", opts: DrainOptions{Timeout: 5 * time.Second}, want: 5 * time.Second},
		{name: "explicit timeout wins even when waiting", opts: DrainOptions{Timeout: 5 * time.Second, WaitForDeletion: true}, want: 5 * time.Second},
		{name: "admit-only default", opts: DrainOptions{}, want: defaultDrainTimeout},
		{name: "waiting gets a larger default", opts: DrainOptions{WaitForDeletion: true}, want: defaultDrainWaitTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := drainTimeout(tt.opts); got != tt.want {
				t.Fatalf("drainTimeout(%+v) = %v, want %v", tt.opts, got, tt.want)
			}
		})
	}
	if defaultDrainWaitTimeout <= defaultDrainTimeout {
		t.Fatalf("the wait default (%v) must exceed the admit-only default (%v)", defaultDrainWaitTimeout, defaultDrainTimeout)
	}
}

// shortenDrainPoll speeds up the wait phase so tests do not sleep for whole seconds.
func shortenDrainPoll(t *testing.T) {
	t.Helper()
	restore := drainWaitPollInterval
	drainWaitPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { drainWaitPollInterval = restore })
}

func acceptEvictions(client *fake.Clientset, onAccept func()) {
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if onAccept != nil {
			onAccept()
		}
		return true, nil, nil
	})
}

func TestDrainNodeWaitsUntilEvictedPodsAreGone(t *testing.T) {
	shortenDrainPoll(t)

	pod := drainTestPod("web-1")
	pod.UID = "uid-web-1"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	var mu sync.Mutex
	present := true
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		list := &corev1.PodList{}
		if present {
			list.Items = append(list.Items, pod)
		}
		return true, list, nil
	})
	// The eviction is accepted, then the kubelet finishes terminating the pod shortly after.
	acceptEvictions(client, func() {
		go func() {
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			present = false
			mu.Unlock()
		}()
	})

	res, err := DrainNode(context.Background(), client, "worker-1",
		DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: true, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if !res.WaitedForDeletion {
		t.Fatalf("result must record that the drain waited for deletion")
	}
	if len(res.EvictedPods) != 1 || res.EvictedPods[0] != "shop/web-1" {
		t.Fatalf("want the pod recorded as evicted, got %+v", res.EvictedPods)
	}
	if len(res.PendingPods) != 0 {
		t.Fatalf("no pods should remain once the evicted pod is gone, got %v", res.PendingPods)
	}
}

func TestDrainNodeReportsPendingWhenPodDoesNotLeave(t *testing.T) {
	shortenDrainPoll(t)

	pod := drainTestPod("db-1")
	pod.UID = "uid-db-1"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.PodList{Items: []corev1.Pod{pod}}, nil
	})
	acceptEvictions(client, nil) // accepted, but the pod never leaves

	res, err := DrainNode(context.Background(), client, "worker-1",
		DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: true, Timeout: 60 * time.Millisecond})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if !res.WaitedForDeletion {
		t.Fatalf("result must record that the drain waited for deletion")
	}
	if len(res.EvictedPods) != 1 {
		t.Fatalf("the eviction was accepted, want it recorded: %+v", res.EvictedPods)
	}
	if len(res.PendingPods) != 1 || res.PendingPods[0] != "shop/db-1" {
		t.Fatalf("a pod that never leaves must be reported pending, got %v", res.PendingPods)
	}
}

func TestDrainNodeWithoutWaitReturnsOnceEvictionsAccepted(t *testing.T) {
	pod := drainTestPod("web-1")
	pod.UID = "uid-web-1"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	var mu sync.Mutex
	lists := 0
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		lists++
		mu.Unlock()
		return true, &corev1.PodList{Items: []corev1.Pod{pod}}, nil
	})
	acceptEvictions(client, nil)

	res, err := DrainNode(context.Background(), client, "worker-1",
		DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: false, Timeout: time.Second})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if res.WaitedForDeletion {
		t.Fatalf("the drain must not wait when WaitForDeletion is false")
	}
	if len(res.PendingPods) != 0 {
		t.Fatalf("no pending pods when not waiting, got %v", res.PendingPods)
	}
	mu.Lock()
	n := lists
	mu.Unlock()
	if n != 1 {
		t.Fatalf("without waiting the pods are listed once (the initial drain list), got %d", n)
	}
}

func TestDrainNodeTreatsRecreatedPodAsGone(t *testing.T) {
	shortenDrainPoll(t)

	pod := drainTestPod("web-1")
	pod.UID = "uid-old"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	var mu sync.Mutex
	recreated := false
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		p := pod
		if recreated {
			p.UID = "uid-new" // same name, a new instance the old eviction did not target
		}
		return true, &corev1.PodList{Items: []corev1.Pod{p}}, nil
	})
	acceptEvictions(client, func() {
		go func() {
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			recreated = true
			mu.Unlock()
		}()
	})

	res, err := DrainNode(context.Background(), client, "worker-1",
		DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: true, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if len(res.PendingPods) != 0 {
		t.Fatalf("a pod replaced under a new UID is gone, got pending %v", res.PendingPods)
	}
}

// ctxHonouringClient fails pod lists on a done context, as a real API client does; the fake
// clientset ignores the context entirely, which would hide a list made after the deadline.
type ctxHonouringClient struct{ *fake.Clientset }

func (c ctxHonouringClient) CoreV1() corev1client.CoreV1Interface {
	return ctxHonouringCoreV1{c.Clientset.CoreV1()}
}

type ctxHonouringCoreV1 struct{ corev1client.CoreV1Interface }

func (c ctxHonouringCoreV1) Pods(ns string) corev1client.PodInterface {
	return ctxHonouringPods{c.CoreV1Interface.Pods(ns)}
}

type ctxHonouringPods struct{ corev1client.PodInterface }

func (p ctxHonouringPods) List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p.PodInterface.List(ctx, opts)
}

var _ kubernetes.Interface = ctxHonouringClient{}

// A PDB-blocked eviction retries until the shared deadline, so the wait phase starts with the
// deadline already spent. A pod that was evicted and left in the meantime must still be
// reported gone, not pending.
func TestDrainNodeConfirmsDepartedPodsAfterPDBExhaustsDeadline(t *testing.T) {
	shortenDrainPoll(t)

	web := drainTestPod("web-1")
	web.UID = "uid-web-1"
	db := drainTestPod("db-1")
	db.UID = "uid-db-1"
	fakeClient := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	var mu sync.Mutex
	webPresent := true
	fakeClient.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		list := &corev1.PodList{Items: []corev1.Pod{db}}
		if webPresent {
			list.Items = append(list.Items, web)
		}
		return true, list, nil
	})
	fakeClient.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		if ev.Name == db.Name {
			return true, nil, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 0)
		}
		mu.Lock()
		webPresent = false
		mu.Unlock()
		return true, nil, nil
	})

	res, err := DrainNode(context.Background(), ctxHonouringClient{fakeClient}, "worker-1",
		DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: true, Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if len(res.EvictedPods) != 1 || res.EvictedPods[0] != "shop/web-1" {
		t.Fatalf("want web-1 evicted, got %+v", res.EvictedPods)
	}
	if len(res.Errors) != 1 {
		t.Fatalf("want the PDB-blocked db-1 reported as a failed eviction, got %+v", res.Errors)
	}
	if len(res.PendingPods) != 0 {
		t.Fatalf("web-1 left the node before the final check; it must not be pending, got %v", res.PendingPods)
	}
}

func TestCordonAndUncordonNodeStrategicMergePatchOnly(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})

	if err := CordonNode(context.Background(), client, "worker-1"); err != nil {
		t.Fatalf("CordonNode: %v", err)
	}
	if err := UncordonNode(context.Background(), client, "worker-1"); err != nil {
		t.Fatalf("UncordonNode: %v", err)
	}

	actions := client.Actions()
	if len(actions) != 2 {
		t.Fatalf("expected exactly 2 PATCH actions (no GET), got %d: %v", len(actions), actions)
	}
	wantPayloads := []string{
		`{"spec":{"unschedulable":true}}`,
		`{"spec":{"unschedulable":null}}`,
	}
	for i, want := range wantPayloads {
		pa, ok := actions[i].(k8stesting.PatchAction)
		if !ok {
			t.Fatalf("action[%d] = %T (%s), want PatchAction", i, actions[i], actions[i].GetVerb())
		}
		if pa.GetNamespace() != "" || pa.GetName() != "worker-1" || pa.GetResource().Resource != "nodes" {
			t.Fatalf("action[%d] target = (%q, %q, %q), want cluster nodes/worker-1", i, pa.GetNamespace(), pa.GetResource().Resource, pa.GetName())
		}
		if pa.GetPatchType() != types.StrategicMergePatchType {
			t.Fatalf("action[%d] patchType = %q, want %q", i, pa.GetPatchType(), types.StrategicMergePatchType)
		}
		if string(pa.GetPatch()) != want {
			t.Fatalf("action[%d] patch = %s, want %s", i, pa.GetPatch(), want)
		}
	}
}

func TestDrainNodeEvictionsCarryThePodUID(t *testing.T) {
	pod := drainTestPod("web-1")
	pod.UID = "uid-web-1"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
	var got *metav1.Preconditions
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if opts := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction).DeleteOptions; opts != nil {
			got = opts.Preconditions
		}
		return true, nil, nil
	})

	if _, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{IgnoreDaemonSets: true, Timeout: time.Second}); err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if got == nil || got.UID == nil || *got.UID != "uid-web-1" {
		t.Fatalf("eviction preconditions = %+v, want UID uid-web-1", got)
	}
}

// A namesake that replaced the pod fails the UID precondition with a 409: the
// pod the drain listed has left, so that is not a failed eviction.
func TestDrainNodeCountsAReplacedPodAsGone(t *testing.T) {
	pod := drainTestPod("web-1")
	pod.UID = "uid-web-1"
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if err := client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), pod.Namespace, pod.Name); err != nil {
			t.Errorf("delete: %v", err)
		}
		return true, nil, apierrors.NewConflict(corev1.Resource("pods"), pod.Name, fmt.Errorf("precondition failed: UID in precondition: uid-web-1, UID in object meta: uid-web-1b"))
	})

	res, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{IgnoreDaemonSets: true, Timeout: 2 * time.Second, WaitForDeletion: true})
	if err != nil {
		t.Fatalf("DrainNode: %v", err)
	}
	if len(res.Errors) != 0 || res.Outcome != DrainComplete {
		t.Fatalf("result = %+v, want the replaced pod counted as gone and the drain complete", res)
	}
}

func TestDrainNodeEvictsOnlyApprovedPods(t *testing.T) {
	web := drainTestPod("web-1")
	web.UID = "uid-web-1"
	other := drainTestPod("web-2")
	other.UID = "uid-web-2"

	t.Run("an unapproved pod stops the drain", func(t *testing.T) {
		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &web, &other)
		evictions := 0
		acceptEvictions(client, func() { evictions++ })
		res, err := DrainNode(context.Background(), client, "worker-1",
			DrainOptions{IgnoreDaemonSets: true, Timeout: time.Second, ApprovedPodUIDs: []types.UID{"uid-web-1", "uid-gone"}})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		if evictions != 0 || len(res.UnapprovedPods) != 1 || res.UnapprovedPods[0] != "shop/web-2" || res.Outcome != DrainIncomplete {
			t.Fatalf("evictions=%d result=%+v, want none evicted and shop/web-2 unapproved", evictions, res)
		}
	})

	t.Run("approved pods are evicted, terminating pods are waited on without eviction, missing ones ignored", func(t *testing.T) {
		terminating := drainTestPod("web-old")
		terminating.UID = "uid-web-old"
		terminating.DeletionTimestamp = &metav1.Time{}
		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &web, &terminating)
		evictedNames := []string{}
		client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.GetSubresource() != "eviction" {
				return false, nil, nil
			}
			ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
			evictedNames = append(evictedNames, ev.Namespace+"/"+ev.Name)
			_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), ev.Namespace, ev.Name)
			return true, nil, nil
		})
		res, err := DrainNode(context.Background(), client, "worker-1",
			DrainOptions{IgnoreDaemonSets: true, Timeout: time.Second, ApprovedPodUIDs: []types.UID{"uid-web-1", "uid-gone"}})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		if len(res.UnapprovedPods) != 0 || len(res.EvictedPods) != 1 || res.EvictedPods[0] != "shop/web-1" || len(evictedNames) != 1 || evictedNames[0] != "shop/web-1" {
			t.Fatalf("result=%+v evictedNames=%v, want only shop/web-1 evicted (not terminating shop/web-old)", res, evictedNames)
		}
	})

	t.Run("WaitForDeletion still waits on already-terminating pods without sending eviction", func(t *testing.T) {
		origPoll := drainWaitPollInterval
		drainWaitPollInterval = 10 * time.Millisecond
		defer func() { drainWaitPollInterval = origPoll }()

		terminating := drainTestPod("web-old")
		terminating.UID = "uid-web-old"
		now := metav1.Now()
		terminating.DeletionTimestamp = &now
		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &terminating)
		evictions := 0
		acceptEvictions(client, func() { evictions++ })

		res, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{
			IgnoreDaemonSets: true,
			WaitForDeletion:  true,
			Timeout:          60 * time.Millisecond,
			ApprovedPodUIDs:  []types.UID{},
		})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		if evictions != 0 || len(res.EvictedPods) != 0 {
			t.Fatalf("evictions=%d evicted=%v, want zero eviction calls for already-terminating pod", evictions, res.EvictedPods)
		}
		if res.Outcome != DrainIncomplete || !res.WaitedForDeletion || len(res.PendingPods) != 1 || res.PendingPods[0] != "shop/web-old" {
			t.Fatalf("result=%+v, want DrainIncomplete waiting on shop/web-old", res)
		}
		if len(res.PendingPodRefs) != 1 || !res.PendingPodRefs[0].Deleting || res.PendingPodRefs[0].UID != "uid-web-old" {
			t.Fatalf("PendingPodRefs=%+v, want Deleting=true for uid-web-old", res.PendingPodRefs)
		}
		if len(res.TerminatingPods) != 1 || res.TerminatingPods[0] != "shop/web-old" {
			t.Fatalf("TerminatingPods=%v, want [shop/web-old]", res.TerminatingPods)
		}
	})

	t.Run("WaitForDeletion=false with only already-terminating pods returns DrainStarted", func(t *testing.T) {
		terminating := drainTestPod("web-old")
		terminating.UID = "uid-web-old"
		now := metav1.Now()
		terminating.DeletionTimestamp = &now
		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &terminating)
		evictions := 0
		acceptEvictions(client, func() { evictions++ })

		res, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{
			IgnoreDaemonSets: true,
			WaitForDeletion:  false,
			Timeout:          time.Second,
		})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		if evictions != 0 || len(res.EvictedPods) != 0 {
			t.Fatalf("evictions=%d evicted=%v, want zero eviction calls", evictions, res.EvictedPods)
		}
		if res.Outcome != DrainStarted || len(res.TerminatingPods) != 1 || res.TerminatingPods[0] != "shop/web-old" {
			t.Fatalf("result=%+v, want DrainStarted with TerminatingPods=[shop/web-old]", res)
		}
	})

	t.Run("GracePeriodSeconds shortening still evicts already-terminating pods without requiring approval", func(t *testing.T) {
		now := metav1.Now()
		grace30 := int64(30)
		grace5 := int64(5)
		shortGrace := int64(0)

		longPod := drainTestPod("web-long")
		longPod.UID = "uid-web-long"
		longPod.DeletionTimestamp = &now
		longPod.DeletionGracePeriodSeconds = &grace30

		shortPod := drainTestPod("web-short")
		shortPod.UID = "uid-web-short"
		shortPod.DeletionTimestamp = &now
		shortPod.DeletionGracePeriodSeconds = &grace5

		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &longPod, &shortPod)
		var evictedNames []string
		client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.GetSubresource() != "eviction" {
				return false, nil, nil
			}
			ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
			evictedNames = append(evictedNames, ev.Namespace+"/"+ev.Name)
			return true, nil, nil
		})

		// Override grace to 5s: shortens longPod (30s -> 5s), skips shortPod (5s >= 5s).
		res, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{
			IgnoreDaemonSets:   true,
			GracePeriodSeconds: &grace5,
			Timeout:            time.Second,
			ApprovedPodUIDs:    []types.UID{},
		})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		if len(res.UnapprovedPods) != 0 {
			t.Fatalf("terminating pod must not require approval, got UnapprovedPods=%v", res.UnapprovedPods)
		}
		if len(evictedNames) != 1 || evictedNames[0] != "shop/web-long" {
			t.Fatalf("evictedNames=%v, want [shop/web-long]", evictedNames)
		}
		if len(res.TerminatingPods) != 1 || res.TerminatingPods[0] != "shop/web-short" {
			t.Fatalf("TerminatingPods=%v, want [shop/web-short]", res.TerminatingPods)
		}

		// Grace 0s shortens both.
		evictedNames = nil
		res, err = DrainNode(context.Background(), client, "worker-1", DrainOptions{
			IgnoreDaemonSets:   true,
			GracePeriodSeconds: &shortGrace,
			Timeout:            time.Second,
		})
		if err != nil {
			t.Fatalf("DrainNode(0s): %v", err)
		}
		if len(evictedNames) != 2 || len(res.TerminatingPods) != 0 {
			t.Fatalf("evictedNames=%v TerminatingPods=%v, want both evicted", evictedNames, res.TerminatingPods)
		}
	})
}

func TestDrainNodeRecordsWhyEachEvictionFailed(t *testing.T) {
	pdbDenied := func() error {
		err := apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 0)
		err.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "needs 3 healthy pods"}}
		return err
	}
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		evict   func(attempt int) error
		want    DrainEvictionFailureReason
		// minAttempts makes sure a mixed sequence really reached its later attempts.
		minAttempts int
	}{
		{"refused by a budget until the deadline", 100 * time.Millisecond, func(int) error { return pdbDenied() }, DrainEvictionPDBBlocked, 0},
		{"throttled without a budget cause", 100 * time.Millisecond, func(int) error {
			return apierrors.NewTooManyRequests("slow down", 0)
		}, DrainEvictionUnknown, 0},
		// The first backoff is 500ms, so the deadline must allow a second attempt.
		{"a throttle then budget refusals", 700 * time.Millisecond, func(attempt int) error {
			if attempt == 1 {
				return apierrors.NewTooManyRequests("slow down", 0)
			}
			return pdbDenied()
		}, DrainEvictionUnknown, 2},
		{"server error", 100 * time.Millisecond, func(int) error { return apierrors.NewInternalError(fmt.Errorf("etcd unavailable")) }, DrainEvictionUnknown, 0},
		{"deadline during the call", 100 * time.Millisecond, func(int) error { return context.DeadlineExceeded }, DrainEvictionUnknown, 0},
		{"deadline before the first attempt", time.Nanosecond, func(int) error { return nil }, DrainEvictionNotAttempted, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := drainTestPod("web-1")
			pod.UID = "uid-web-1"
			client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
			var mu sync.Mutex
			attempts := 0
			client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "eviction" {
					return false, nil, nil
				}
				mu.Lock()
				attempts++
				n := attempts
				mu.Unlock()
				return true, nil, tc.evict(n)
			})

			res, err := DrainNode(context.Background(), client, "worker-1", DrainOptions{IgnoreDaemonSets: true, Timeout: tc.timeout})
			if err != nil {
				t.Fatalf("DrainNode: %v", err)
			}
			want := []DrainEvictionFailure{{DrainPodRef: DrainPodRef{Namespace: "shop", Name: "web-1", UID: "uid-web-1"}, Reason: tc.want}}
			if fmt.Sprint(res.EvictionFailures) != fmt.Sprint(want) {
				t.Fatalf("EvictionFailures = %+v, want %+v", res.EvictionFailures, want)
			}
			if attempts < tc.minAttempts {
				t.Fatalf("attempts = %d, want at least %d", attempts, tc.minAttempts)
			}
			if len(res.Errors) != 1 || res.Outcome != DrainIncomplete {
				t.Fatalf("the failure must still be reported as before: %+v", res)
			}
		})
	}
}

func TestDrainNodeNamesPendingPodsByUID(t *testing.T) {
	shortenDrainPoll(t)

	for _, deleting := range []bool{true, false} {
		pod := drainTestPod("db-1")
		pod.UID = "uid-db-1"
		client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}, &pod)
		acceptEvictions(client, func() {
			if !deleting {
				return
			}
			terminating := pod.DeepCopy()
			terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
			if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), terminating, "shop"); err != nil {
				t.Errorf("mark pod terminating: %v", err)
			}
		})

		res, err := DrainNode(context.Background(), client, "worker-1",
			DrainOptions{IgnoreDaemonSets: true, WaitForDeletion: true, Timeout: 60 * time.Millisecond})
		if err != nil {
			t.Fatalf("DrainNode: %v", err)
		}
		want := []DrainPendingPod{{DrainPodRef: DrainPodRef{Namespace: "shop", Name: "db-1", UID: "uid-db-1"}, Deleting: deleting}}
		if fmt.Sprint(res.PendingPodRefs) != fmt.Sprint(want) || len(res.EvictionFailures) != 0 {
			t.Fatalf("PendingPodRefs = %+v, failures = %+v, want %+v and none", res.PendingPodRefs, res.EvictionFailures, want)
		}
	}
}

// A legacy drain keeps client-go's own retry of a 503 carrying Retry-After; a reviewed
// drain (marked single-attempt) sends each eviction once and treats that 503 as unknown.
func TestDrainNodeEvictionRetriesFollowTheCaller(t *testing.T) {
	for _, reviewed := range []bool{false, true} {
		t.Run(fmt.Sprintf("reviewed=%t", reviewed), func(t *testing.T) {
			pod := drainTestPod("web-1")
			pod.UID = "uid-web-1"
			var evictions atomic.Int32
			cfg := &rest.Config{
				Host: "http://apiserver.test",
				Transport: k8sRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					switch {
					case r.Method == http.MethodPatch:
						_ = json.NewEncoder(rec).Encode(&corev1.Node{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}})
					case r.Method == http.MethodGet:
						_ = json.NewEncoder(rec).Encode(&corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{pod}})
					case evictions.Add(1) == 1:
						rec.Header().Set("Retry-After", "0")
						rec.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(rec, marshalStatus(t, metav1.Status{Status: metav1.StatusFailure, Code: 503, Reason: metav1.StatusReasonServiceUnavailable}))
					default:
						rec.WriteHeader(http.StatusCreated)
						_, _ = io.WriteString(rec, marshalStatus(t, metav1.Status{Status: metav1.StatusSuccess, Code: 201}))
					}
					return rec.Result(), nil
				}),
			}
			client, err := kubernetes.NewForConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if reviewed {
				ctx = WithSingleAttemptWrite(ctx)
			}
			res, err := DrainNode(ctx, client, "worker-1", DrainOptions{IgnoreDaemonSets: true, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("DrainNode: %v", err)
			}
			if reviewed {
				if evictions.Load() != 1 || len(res.EvictionFailures) != 1 || res.EvictionFailures[0].Reason != DrainEvictionUnknown {
					t.Fatalf("evictions=%d failures=%+v, want one attempt recorded as unknown", evictions.Load(), res.EvictionFailures)
				}
				return
			}
			if evictions.Load() != 2 || len(res.EvictedPods) != 1 || len(res.Errors) != 0 {
				t.Fatalf("evictions=%d result=%+v, want the 503 retried and the pod evicted", evictions.Load(), res)
			}
		})
	}
}
