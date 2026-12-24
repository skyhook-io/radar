// Package portforward provides low-level K8s port-forwarding primitives.
// These are the pure K8s API building blocks: finding pods and running
// tunnels. Lifecycle management and singleton state live in each
// consumer (e.g., Radar's internal/portforward for metrics proxying).
package portforward

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	streamhttp "k8s.io/streaming/pkg/httpstream"
)

// NewDialer builds a port-forward dialer that uses the WebSocket API
// (SPDY-over-WebSocket), falling back to the legacy raw-SPDY API when the
// apiserver doesn't support the WebSocket port-forward subprotocol.
func NewDialer(config *rest.Config, u *url.URL) (httpstream.Dialer, error) {
	wsDialer, err := portforward.NewSPDYOverWebsocketDialer(u, config)
	if err != nil {
		return nil, fmt.Errorf("failed to create websocket dialer: %w", err)
	}

	transport, upgrader, err := spdy.RoundTripperFor(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create round tripper: %w", err)
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, "POST", u)

	// The WebSocket dialer is built on k8s.io/streaming/pkg/httpstream, so a
	// rejected upgrade surfaces as that package's error types.
	shouldFallback := func(err error) bool {
		return streamhttp.IsUpgradeFailure(err) || streamhttp.IsHTTPSProxyError(err)
	}
	return portforward.NewFallbackDialer(wsDialer, spdyDialer, shouldFallback), nil
}

// RunPortForward runs a port-forward from a free local port to targetPort on the given pod.
// It blocks until the port-forward terminates (stopCh closed or context cancelled).
// Once the tunnel accepts connections, its local port is sent on ready. Nothing
// is sent after RunPortForward has returned.
func RunPortForward(ctx context.Context, client kubernetes.Interface, config *rest.Config,
	namespace, podName string, targetPort int, stopCh <-chan struct{}, ready chan<- int,
) error {
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("portforward").
		VersionedParams(&corev1.PodPortForwardOptions{
			Ports: []int32{int32(targetPort)},
		}, scheme.ParameterCodec)

	attempt, cancel := context.WithCancel(ctx)
	detach := context.AfterFunc(wait.ContextForChannel(stopCh), cancel)
	defer detach()
	defer cancel()

	dialer, err := NewDialerWithContext(attempt, config, req.URL())
	if err != nil {
		return err
	}

	return forwardPort(dialer, 0, targetPort, attempt.Done(), ready)
}

// forwardPort holds localPort on every loopback address or fails, so that no
// other program receives what Radar sends to it. With 0 the port is chosen
// while it is bound; one chosen beforehand could be gone by then.
func forwardPort(dialer httpstream.Dialer, localPort, targetPort int, stopCh <-chan struct{}, ready chan<- int) error {
	listening := make(chan struct{})
	var bindErrors strings.Builder
	pf, err := portforward.NewOnAddresses(dialer, loopbackAddresses(net.InterfaceAddrs()), []string{fmt.Sprintf("%d:%d", localPort, targetPort)}, stopCh, listening, io.Discard, &bindErrors)
	if err != nil {
		return fmt.Errorf("failed to create port forwarder: %w", err)
	}
	ended, reported := make(chan struct{}), make(chan struct{})
	defer func() {
		close(ended)
		<-reported
	}()
	go func() {
		defer close(reported)
		select {
		case <-listening:
			if ports, err := pf.GetPorts(); err == nil {
				select {
				case ready <- int(ports[0].Local):
				case <-ended:
				}
			}
		case <-ended:
		}
	}()
	err = pf.ForwardPorts()
	if err != nil && bindErrors.Len() > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(bindErrors.String()))
	}
	return err
}

// loopbackAddresses returns every address "localhost" can lead to on a machine
// with these interface addresses. Named one by one, the forwarder has to bind
// the port on all of them; given "localhost", it would settle for one and leave
// the other to any program. Only a machine known to have no ::1 goes without
// it: a failed bind there can be another program's doing.
func loopbackAddresses(machine []net.Addr, err error) []string {
	hasIPv6 := slices.ContainsFunc(machine, func(a net.Addr) bool {
		ip, ok := a.(*net.IPNet)
		return ok && ip.IP.Equal(net.IPv6loopback)
	})
	if err == nil && !hasIPv6 {
		return []string{"127.0.0.1"}
	}
	return []string{"127.0.0.1", "::1"}
}

// FindPodForService finds a running pod backing the given service by selector matching.
func FindPodForService(ctx context.Context, client kubernetes.Interface, namespace, serviceName string) (string, error) {
	svc, err := client.CoreV1().Services(namespace).Get(ctx, serviceName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to get service: %w", err)
	}

	if svc.Spec.ClusterIP == "None" || svc.Spec.ClusterIP == "" {
		if len(svc.Spec.Selector) == 0 {
			return "", fmt.Errorf("headless service %s has no selector", serviceName)
		}
	} else if len(svc.Spec.Selector) == 0 {
		return "", fmt.Errorf("service %s has no selector", serviceName)
	}

	var selector string
	for k, v := range svc.Spec.Selector {
		if selector != "" {
			selector += ","
		}
		selector += k + "=" + v
	}

	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return "", fmt.Errorf("failed to list pods: %w", err)
	}

	if len(pods.Items) == 0 {
		return "", fmt.Errorf("no pods found matching selector for service %s", serviceName)
	}

	if serving := ServingPods(pods.Items); len(serving) > 0 {
		return serving[0].Name, nil
	}
	return "", fmt.Errorf("no running pod found for service %s (pods being deleted are skipped)", serviceName)
}

// ServingPods returns the pods a forward can be pointed at, best first: ready
// pods, then running pods that are not ready. A pod being deleted can still
// read Running, and a forward to it can hang until it times out, so none is
// returned. A pod that is not ready is kept because readiness can fail for a
// reason unrelated to the forwarded port.
func ServingPods(pods []corev1.Pod) []*corev1.Pod {
	var ready, notReady []*corev1.Pod
	for i := range pods {
		pod := &pods[i]
		if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
			continue
		}
		if podReady(pod) {
			ready = append(ready, pod)
		} else {
			notReady = append(notReady, pod)
		}
	}
	return append(ready, notReady...)
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
