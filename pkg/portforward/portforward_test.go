package portforward

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/portforward"
)

func relayPod(name string, ready bool, deleting bool) *corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kube-system", Labels: map[string]string{"k8s-app": "hubble-relay"}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}},
		},
	}
	if deleting {
		now := metav1.Now()
		pod.DeletionTimestamp = &now
		pod.Finalizers = []string{"test"}
	}
	return pod
}

func relayService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "hubble-relay", Namespace: "kube-system"},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.0.0.1", Selector: map[string]string{"k8s-app": "hubble-relay"}},
	}
}

func TestFindPodForServicePrefersAPodThatCanServe(t *testing.T) {
	cases := []struct {
		name string
		pods []*corev1.Pod
		want string
	}{
		{
			// The replica stuck terminating on a node that went away still
			// reads Running, and lists first.
			name: "skips a pod being deleted",
			pods: []*corev1.Pod{relayPod("a-terminating", true, true), relayPod("b-live", true, false)},
			want: "b-live",
		},
		{
			name: "prefers a ready pod",
			pods: []*corev1.Pod{relayPod("a-not-ready", false, false), relayPod("b-ready", true, false)},
			want: "b-ready",
		},
		{
			name: "takes a running pod that is not ready when none is",
			pods: []*corev1.Pod{relayPod("a-terminating", true, true), relayPod("b-not-ready", false, false)},
			want: "b-not-ready",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(relayService())
			for _, p := range tc.pods {
				if _, err := client.CoreV1().Pods("kube-system").Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := FindPodForService(context.Background(), client, "kube-system", "hubble-relay")
			if err != nil {
				t.Fatalf("FindPodForService: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("only pods being deleted", func(t *testing.T) {
		client := fake.NewSimpleClientset(relayService(), relayPod("a-terminating", true, true))
		if got, err := FindPodForService(context.Background(), client, "kube-system", "hubble-relay"); err == nil {
			t.Errorf("got %q, want an error: no pod can serve", got)
		}
	})
}

type openTunnel struct{ closed chan bool }

func (t openTunnel) Dial(...string) (httpstream.Connection, string, error) {
	return t, portforward.PortForwardProtocolV1Name, nil
}
func (t openTunnel) CreateStream(http.Header) (httpstream.Stream, error) {
	return nil, errors.New("no streams in this test")
}
func (t openTunnel) Close() error                       { return nil }
func (t openTunnel) CloseChan() <-chan bool             { return t.closed }
func (t openTunnel) SetIdleTimeout(time.Duration)       {}
func (t openTunnel) RemoveStreams(...httpstream.Stream) {}

func TestForwardNeverSharesItsPort(t *testing.T) {
	for _, held := range []string{"127.0.0.1", "::1"} {
		t.Run(held, func(t *testing.T) {
			other, err := net.Listen("tcp", net.JoinHostPort(held, "0"))
			if err != nil && held == "::1" {
				t.Skipf("no ::1 here: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			stop, ready := make(chan struct{}), make(chan int, 1)
			ended := make(chan error, 1)
			go func() {
				ended <- forwardPort(openTunnel{make(chan bool)}, other.Addr().(*net.TCPAddr).Port, 80, stop, ready)
			}()
			select {
			case err := <-ended:
				if err == nil || !strings.Contains(err.Error(), held) {
					t.Fatalf("error %v does not name %s", err, held)
				}
			case port := <-ready:
				close(stop)
				t.Fatalf("the forward is ready on port %d, which another program holds on %s", port, held)
			case <-time.After(5 * time.Second):
				close(stop)
				t.Fatal("the forward neither failed nor became ready")
			}
		})
	}
}

func TestLoopbackAddresses(t *testing.T) {
	v4 := &net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}
	v6 := &net.IPNet{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)}
	other := &net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)}
	both := []string{"127.0.0.1", "::1"}
	for name, tc := range map[string]struct {
		machine []net.Addr
		err     error
		want    []string
	}{
		"has ::1":       {[]net.Addr{v4, v6}, nil, both},
		"has no ::1":    {[]net.Addr{v4, other}, nil, []string{"127.0.0.1"}},
		"lookup failed": {nil, errors.New("too many open files"), both},
	} {
		if got := loopbackAddresses(tc.machine, tc.err); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestForwardReportsNothingAfterItEnds(t *testing.T) {
	listened := 0
	for range 200 {
		stop, ready := make(chan struct{}), make(chan int, 1)
		close(stop)
		if err := forwardPort(openTunnel{make(chan bool)}, 0, 80, stop, ready); err == nil {
			listened++
		}
		close(ready)
	}
	if listened == 0 {
		t.Fatal("no forward got as far as listening")
	}
}
