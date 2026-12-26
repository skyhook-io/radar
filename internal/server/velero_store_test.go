package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/portforward/forwardtest"
)

const signedQuery = "X-Amz-Expires=600&X-Amz-Signature=5ecret&X-Amz-SignedHeaders=host"

// veleroStoreCluster is an API server with a finished Backup, a Velero that
// answers every DownloadRequest with link, and the Services given to it.
type veleroStoreCluster struct {
	link     string
	services map[string]corev1.Service
	pods     []corev1.Pod
	denied   string // "verb resource" the API server refuses
	tunnel   http.HandlerFunc

	mu          sync.Mutex
	coreReads   []string
	tunnels     atomic.Int32
	tunnelPort  atomic.Value
	openTunnels atomic.Int32
	requests    atomic.Int32 // DownloadRequests not deleted yet
}

func storeService(name string, change func(*corev1.Service)) corev1.Service {
	svc := corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "store"},
		Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.9", Selector: map[string]string{"app": "minio"},
			Ports: []corev1.ServicePort{{Port: 9000, TargetPort: intstr.FromString("s3")}}},
	}
	if change != nil {
		change(&svc)
	}
	return svc
}

func storePod(name, portName string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "store", Labels: map[string]string{"app": "minio"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Ports: []corev1.ContainerPort{{Name: portName, ContainerPort: 9443}}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func (c *veleroStoreCluster) reads() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.coreReads...)
}

func (c *veleroStoreCluster) start(t *testing.T) {
	t.Helper()
	resolveNames(t, dnsmessage.RCodeNameError, 0)
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	refuse := func(w http.ResponseWriter, status int, reason metav1.StatusReason, message string) {
		write(w, status, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Code: int32(status), Reason: reason, Message: message})
	}
	core := func(operation string, serve http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			c.coreReads = append(c.coreReads, operation+" "+r.PathValue("ns")+"/"+r.PathValue("name"))
			c.mu.Unlock()
			if c.denied == operation {
				verb, resource, _ := strings.Cut(operation, " ")
				refuse(w, http.StatusForbidden, metav1.StatusReasonForbidden, fmt.Sprintf(`User "u" cannot %s resource %q in API group "" in the namespace %q`, verb, resource, r.PathValue("ns")))
				return
			}
			serve(w, r)
		}
	}
	object := func(kind string, r *http.Request, status map[string]any) map[string]any {
		return map[string]any{"apiVersion": "velero.io/v1", "kind": kind, "status": status,
			"metadata": map[string]any{"name": r.PathValue("name"), "namespace": "velero"}}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/{ns}/services/{name}", core("get services", func(w http.ResponseWriter, r *http.Request) {
		svc, ok := c.services[r.PathValue("ns")+"/"+r.PathValue("name")]
		if !ok {
			refuse(w, http.StatusNotFound, metav1.StatusReasonNotFound, "services not found")
			return
		}
		write(w, http.StatusOK, svc)
	}))
	mux.HandleFunc("GET /api/v1/namespaces/{ns}/pods", core("list pods", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: c.pods})
	}))
	mux.HandleFunc("/api/v1/namespaces/{ns}/pods/{name}/portforward", core("create pods/portforward", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			c.tunnels.Add(1)
			c.tunnelPort.Store(r.URL.Query().Get("ports"))
			c.openTunnels.Add(1)
			defer c.openTunnels.Add(-1)
		}
		c.tunnel(w, r)
	}))
	mux.HandleFunc("GET /apis/velero.io/v1/namespaces/velero/backups/{name}", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, object("Backup", r, map[string]any{"phase": "Completed"}))
	})
	mux.HandleFunc("POST /apis/velero.io/v1/namespaces/velero/downloadrequests", func(w http.ResponseWriter, r *http.Request) {
		c.requests.Add(1)
		r.SetPathValue("name", "nightly-x")
		write(w, http.StatusCreated, object("DownloadRequest", r, nil))
	})
	mux.HandleFunc("GET /apis/velero.io/v1/namespaces/velero/downloadrequests/{name}", func(w http.ResponseWriter, r *http.Request) {
		write(w, http.StatusOK, object("DownloadRequest", r, map[string]any{"phase": "Processed", "downloadURL": c.link}))
	})
	mux.HandleFunc("DELETE /apis/velero.io/v1/namespaces/velero/downloadrequests/{name}", func(w http.ResponseWriter, _ *http.Request) {
		c.requests.Add(-1)
		write(w, http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Success"})
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	if _, err := k8s.InstallTestServingConnectionFromConfig("velero-store", &rest.Config{Host: api.URL}, mountedActionsDiscovery()); err != nil {
		t.Fatal(err)
	}
}

func readVeleroLog(t *testing.T, cfg Config) *httptest.ResponseRecorder {
	t.Helper()
	cfg.DevMode = true
	if cfg.ListenAddress == "" {
		cfg.ListenAddress = "localhost"
	}
	srv := New(cfg)
	t.Cleanup(srv.Stop)
	rec := httptest.NewRecorder()
	handler := srv.Handler()
	if k8s.RemoteClusterConfigured() {
		handler = cloud.AuthenticatedTunnelHandler(handler)
	}
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://localhost/api/velero/backups/velero/nightly/log?levels=info", nil))
	return rec
}

func veleroLogStore(t *testing.T, handle http.HandlerFunc) *httptest.Server {
	t.Helper()
	if handle == nil {
		handle = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(gzipped(t, "level=info msg=\"backed up\"\n"))
		}
	}
	store := httptest.NewServer(handle)
	t.Cleanup(store.Close)
	return store
}

func forwardedCluster(store *httptest.Server) *veleroStoreCluster {
	return &veleroStoreCluster{
		link:     "http://minio.store.svc:9000/bucket/backups/nightly/nightly-logs.gz?" + signedQuery,
		services: map[string]corev1.Service{"store/minio": storeService("minio", nil)},
		// The first Pod matches the selector but does not serve the named port.
		pods:   []corev1.Pod{storePod("console", "web"), storePod("minio-0", "s3")},
		tunnel: forwardtest.ServeTunnelTo(store.Listener.Addr().String()),
	}
}

func TestVeleroStoreServiceFor(t *testing.T) {
	for link, want := range map[string]string{
		"http://minio.store.svc:9000/f":                 "store/minio:9000 only",
		"http://MinIO.Store.SVC:9000/f":                 "store/minio:9000 only",
		"http://minio.store.svc.cluster.local:9000/f":   "store/minio:9000 only",
		"http://minio.store.svc.cluster.local.:9000/f":  "store/minio:9000 only",
		"http://minio.store.svc/f":                      "store/minio:80 only",
		"https://minio.store.svc/f":                     "store/minio:443 only",
		"http://minio:9000/f":                           "velero/minio:9000",
		"http://minio.store:9000/f":                     "store/minio:9000",
		"http://minio.store.:9000/f":                    "",
		"http://minio.store.svc.:9000/f":                "",
		"http://minio.:9000/f":                          "",
		"http://localhost:9000/f":                       "",
		"http://10.0.0.9:9000/f":                        "",
		"http://[::1]:9000/f":                           "",
		"http://[fe80::1%25en0]:9000/f":                 "",
		"http://minio-0.minio.store.svc:9000/f":         "",
		"http://bucket.minio.store.svc:9000/f":          "",
		"http://minio.store.svc.corp.example:9000/f":    "",
		"http://minio.store.svc.cluster.example:9000/f": "",
		"https://s3.us-east-1.amazonaws.com/f":          "",
		"http://minio.store.svc:0/f":                    "",
		"http://minio.store.svc:70000/f":                "",
		"ftp://minio.store.svc:9000/f":                  "",
		"http://minio%C2%A0x.store.svc:9000/f":          "",
		"http:///f":                                     "",
	} {
		parsed, err := url.Parse(link)
		if err != nil {
			t.Fatalf("%s: %v", link, err)
		}
		got := ""
		if svc, ok := veleroStoreServiceFor(parsed, "velero"); ok {
			got = fmt.Sprintf("%s/%s:%d", svc.namespace, svc.name, svc.port)
			if svc.serviceOnly {
				got += " only"
			}
		}
		if got != want {
			t.Errorf("%s = %q, want %q", link, got, want)
		}
	}
}

func TestVeleroLogArrivesThroughAPortForward(t *testing.T) {
	var seen atomic.Value
	store := veleroLogStore(t, func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Host + r.URL.RequestURI())
		_, _ = w.Write(gzipped(t, "level=info msg=\"backed up\"\n"))
	})
	cluster := forwardedCluster(store)
	cluster.start(t)

	rec := readVeleroLog(t, Config{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "backed up") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if want := strings.TrimPrefix(cluster.link, "http://"); seen.Load() != want {
		t.Errorf("store saw %v, want the signed link unchanged: %s", seen.Load(), want)
	}
	if got := strings.Join(cluster.reads(), ", "); !strings.Contains(got, "create pods/portforward store/minio-0") || strings.Contains(got, "console") {
		t.Errorf("cluster reads = %s, want the Pod that serves the port", got)
	}
	if got := cluster.tunnelPort.Load(); got != "9443" {
		t.Errorf("tunnel to port %v, want the Pod's own port", got)
	}
	expectVeleroForwardsClosed(t, cluster)
}

func expectVeleroForwardsClosed(t *testing.T, cluster *veleroStoreCluster) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for cluster.openTunnels.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the port-forward outlived the download")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := cluster.requests.Load(); got != 0 {
		t.Errorf("%d DownloadRequests left behind", got)
	}
}

func TestVeleroForwardKeepsTheTLSName(t *testing.T) {
	var name atomic.Value
	store := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the link was sent over a connection whose certificate was not verified")
	}))
	store.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		name.Store(hello.ServerName)
		return nil, nil
	}}
	store.StartTLS()
	t.Cleanup(store.Close)
	cluster := forwardedCluster(store)
	cluster.link = strings.Replace(cluster.link, "http://", "https://", 1)
	cluster.start(t)

	rec := readVeleroLog(t, Config{})
	if name.Load() != "minio.store.svc" {
		t.Errorf("TLS server name = %v, want the link's host", name.Load())
	}
	if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "minio.store.svc:9000, whose certificate Radar could not verify") {
		t.Errorf("%d %s", rec.Code, body)
	}
}

func TestVeleroHTTPSLinkToAPlainPort(t *testing.T) {
	cluster := forwardedCluster(veleroLogStore(t, nil))
	cluster.link = strings.Replace(cluster.link, "http://", "https://", 1)
	cluster.start(t)
	if rec := readVeleroLog(t, Config{}); !strings.Contains(rec.Body.String(), "points at minio.store.svc:9000. Radar could not reach it directly, and the port a port-forward reaches does not use TLS, while the link uses https. If the object store has no TLS, change the address to http in the storage location's config, or set publicUrl") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}

	// The link's own address may still answer with TLS. The test's certificate
	// is not trusted, so reaching that check proves the attempt.
	direct := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(direct.Close)
	_, port, _ := net.SplitHostPort(direct.Listener.Addr().String())
	number, _ := strconv.Atoi(port)
	cluster = forwardedCluster(veleroLogStore(t, nil))
	cluster.link = strings.NewReplacer("http://", "https://", ":9000", ":"+port).Replace(cluster.link)
	cluster.services["store/minio"] = storeService("minio", func(s *corev1.Service) { s.Spec.Ports[0].Port = int32(number) })
	cluster.start(t)
	resolveNames(t, dnsmessage.RCodeSuccess, 0)
	if rec := readVeleroLog(t, Config{}); cluster.tunnels.Load() == 0 || !strings.Contains(rec.Body.String(), "whose certificate Radar could not verify") {
		t.Errorf("%d %s, want the direct attempt's answer", rec.Code, rec.Body)
	}
}

func TestVeleroInterruptedDownloadIsNotCalledAWrongFile(t *testing.T) {
	whole := gzipped(t, strings.Repeat("level=info msg=\"backed up\"\n", 50))
	for name, tc := range map[string]struct {
		sent int
		hang bool
		want string
	}{
		"cut in the header": {5, false, "broke before the whole file arrived. Try again."},
		"cut in the log":    {len(whole) - 8, false, "broke before the whole file arrived. Try again."},
		"too slow":          {len(whole) - 8, true, "did not arrive within Radar's 30-second limit."},
	} {
		t.Run(name, func(t *testing.T) {
			store := veleroLogStore(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(len(whole)))
				_, _ = w.Write(whole[:tc.sent])
				w.(http.Flusher).Flush()
				if tc.hang {
					<-r.Context().Done()
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			if tc.hang {
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			}
			defer cancel()
			_, err := fetchVeleroArtifact(ctx, store.URL, veleroPolicyDial(localVeleroDownloadPolicy), maxVeleroCompressedBytes, maxVeleroDecodedBytes, func(r io.Reader) (any, error) {
				return decodeVeleroLog(r, map[string]bool{"info": true}, "", false)
			})
			if got := veleroArtifactFetchMessage(err, "log", store.URL); !strings.HasSuffix(got, tc.want) {
				t.Errorf("message = %q, want it to end %q", got, tc.want)
			}
		})
	}
}

func TestVeleroStoreIsForwardedOnlyOnAPrivateLocalRadar(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg   Config
		setup func() func()
	}{
		"shared listener": {cfg: Config{ListenAddress: "0.0.0.0"}},
		"cloud tunnel":    {cfg: Config{CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true}}},
		"in-cluster":      {setup: func() func() { k8s.ForceInCluster = true; return func() { k8s.ForceInCluster = false } }},
		"remote cluster":  {setup: k8s.SetTestRemoteMode},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := forwardedCluster(veleroLogStore(t, nil))
			cluster.start(t)
			if tc.setup != nil {
				t.Cleanup(tc.setup())
			}
			rec := readVeleroLog(t, tc.cfg)
			if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || strings.Contains(body, "port-forward") || !strings.Contains(body, "publicUrl") {
				t.Errorf("%d %s", rec.Code, body)
			}
			if got := cluster.reads(); len(got) != 0 {
				t.Errorf("read %v, want no Service or Pod read", got)
			}
		})
	}

	t.Run("signed-in users", func(t *testing.T) {
		cluster := forwardedCluster(veleroLogStore(t, nil))
		cluster.start(t)
		srv := New(Config{DevMode: true, ListenAddress: "localhost", AuthConfig: auth.Config{Mode: "proxy"}})
		t.Cleanup(srv.Stop)
		if forward, blocked := srv.forwardToVeleroStore(t.Context(), k8s.Current(), "velero", cluster.link); forward != nil || blocked != nil || len(cluster.reads()) != 0 {
			t.Errorf("forward=%v blocked=%v reads=%v, want Radar's own identity left out of it", forward, blocked, cluster.reads())
		}
	})
}

func TestVeleroForwardSaysWhyItCouldNotHelp(t *testing.T) {
	t.Run("turned off", func(t *testing.T) {
		portforward.SetAutoDisabled(true)
		t.Cleanup(func() { portforward.SetAutoDisabled(false) })
		cluster := forwardedCluster(veleroLogStore(t, nil))
		cluster.start(t)
		if body := readVeleroLog(t, Config{}).Body.String(); !strings.Contains(body, "Radar could not reach it directly, and automatic port-forwarding is turned off. Restart Radar without --disable-auto-port-forward (disableAutoPortForward in its config file), or set publicUrl") {
			t.Error(body)
		}
		if got := cluster.reads(); len(got) != 0 {
			t.Errorf("read %v with forwards turned off", got)
		}
	})

	for name, tc := range map[string]struct {
		host   string
		denied string
		change func(*corev1.Service)
		pods   []corev1.Pod
		want   string
	}{
		"no such Service":    {host: "nope.store.svc:9000", want: "and the cluster has no Service nope in namespace store. Correct the address in the storage location's config."},
		"short, not Service": {host: "nope.invalid:9000", want: "points at nope.invalid:9000, a name Radar could not resolve. Make the object store reachable from where Radar runs, or set publicUrl"},
		"alias": {change: func(s *corev1.Service) {
			s.Spec.Type, s.Spec.ExternalName = corev1.ServiceTypeExternalName, "minio.example.com"
		}, want: "and Service minio has no Pods of its own to forward to. Make the object store reachable from where Radar runs, or set publicUrl"},
		"no selector":         {change: func(s *corev1.Service) { s.Spec.Selector = nil }, want: "and Service minio has no Pods of its own to forward to."},
		"other port":          {host: "minio.store.svc:9001", want: "and Service minio has no port 9001. Correct the address in the storage location's config."},
		"no running Pod":      {pods: []corev1.Pod{}, want: "and Service minio has no running Pod that serves port 9000. Check that the object store is running."},
		"may not get Service": {denied: "get services", want: "and your cluster access does not allow get services in namespace store. A port-forward needs get services, list pods and create pods/portforward there. Ask for that access, or set publicUrl"},
		"may not list Pods":   {denied: "list pods", want: "does not allow list pods in namespace store."},
		"may not forward":     {denied: "create pods/portforward", want: "does not allow create pods/portforward in namespace store."},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := forwardedCluster(veleroLogStore(t, nil))
			cluster.denied = tc.denied
			if tc.host != "" {
				cluster.link = strings.Replace(cluster.link, "minio.store.svc:9000", tc.host, 1)
			}
			if tc.change != nil {
				cluster.services["store/minio"] = storeService("minio", tc.change)
			}
			if tc.pods != nil {
				cluster.pods = tc.pods
			}
			cluster.start(t)
			rec := readVeleroLog(t, Config{})
			if body := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, tc.want) || strings.Contains(body, "5ecret") {
				t.Errorf("%d %s\nwant %s", rec.Code, body, tc.want)
			}
			if got := cluster.tunnels.Load(); got != 0 {
				t.Errorf("%d tunnels opened", got)
			}
		})
	}
}

func TestVeleroShortHostIsOnlyCalledAServiceWhenItIsOne(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(*veleroStoreCluster)
		want  string
	}{
		"forwards turned off": {func(*veleroStoreCluster) { portforward.SetAutoDisabled(true) }, "points at nas.office:9000, a name Radar could not resolve."},
		"may not get Service": {func(c *veleroStoreCluster) { c.denied = "get services" }, "points at nas.office:9000. Radar could not reach it directly, and it could not check for a Service of that name: your cluster access does not allow get services in namespace office. If it is a Service in this cluster, ask for that access; otherwise make the object store reachable from where Radar runs, or set publicUrl"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { portforward.SetAutoDisabled(false) })
			cluster := forwardedCluster(veleroLogStore(t, nil))
			cluster.link = strings.Replace(cluster.link, "minio.store.svc", "nas.office", 1)
			tc.setup(cluster)
			cluster.start(t)
			if body := readVeleroLog(t, Config{}).Body.String(); !strings.Contains(body, tc.want) {
				t.Error(body)
			}
		})
	}
}

func TestVeleroShortHostIsNotLookedUpWithForwardsOff(t *testing.T) {
	forwardedCluster(veleroLogStore(t, nil)).start(t)
	portforward.SetAutoDisabled(true)
	t.Cleanup(func() { portforward.SetAutoDisabled(false); veleroStoreResolver = nil })
	veleroStoreResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		t.Error("asked DNS about a name no port-forward will be opened for")
		return nil, errors.New("no DNS in this test")
	}}
	srv := New(Config{DevMode: true, ListenAddress: "localhost"})
	t.Cleanup(srv.Stop)
	if forward, blocked := srv.forwardToVeleroStore(t.Context(), k8s.BoundOrCurrent(t.Context()), "velero", "http://nas.office:9000/log"); forward != nil || blocked != nil {
		t.Errorf("forward %v, blocked %v", forward, blocked)
	}
}

func TestVeleroForwardPicksThePortVeleroUses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*corev1.Service)
		port   string
	}{
		"UDP listed first": {func(s *corev1.Service) {
			s.Spec.Ports = append([]corev1.ServicePort{{Port: 9000, Protocol: corev1.ProtocolUDP, TargetPort: intstr.FromString("web")}}, s.Spec.Ports...)
		}, "9443"},
		"headless without ports": {func(s *corev1.Service) { s.Spec.ClusterIP, s.Spec.Ports = corev1.ClusterIPNone, nil }, "9000"},
	} {
		t.Run(name, func(t *testing.T) {
			cluster := forwardedCluster(veleroLogStore(t, nil))
			cluster.services["store/minio"] = storeService("minio", tc.change)
			cluster.start(t)
			if rec := readVeleroLog(t, Config{}); rec.Code != http.StatusOK {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
			if got := cluster.tunnelPort.Load(); got != tc.port {
				t.Errorf("tunnel to port %v, want %s", got, tc.port)
			}
			if got := strings.Join(cluster.reads(), ", "); name == "UDP listed first" && strings.Contains(got, "portforward store/console") {
				t.Errorf("forwarded to the Pod behind the UDP port: %s", got)
			}
		})
	}
}

func TestVeleroForwardFailureTextStaysInTheLog(t *testing.T) {
	cluster := forwardedCluster(veleroLogStore(t, nil))
	cluster.tunnel = func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "<html>proxy says no</html>", http.StatusBadGateway)
	}
	cluster.start(t)
	if body := readVeleroLog(t, Config{}).Body.String(); strings.Contains(body, "proxy says no") || !strings.Contains(body, "a port-forward to it failed (the reason is in Radar's log). Try again, or set publicUrl") {
		t.Error(body)
	}
}

// client-go reports a tunnel open before the Pod is contacted, so a store that
// listens only on its Pod's address is found out by the request.
func TestVeleroSilentForwardIsFollowedByADirectAttempt(t *testing.T) {
	gone := veleroLogStore(t, nil)
	cluster := forwardedCluster(gone)
	gone.Close()
	cluster.start(t)
	rec := readVeleroLog(t, Config{})
	if body := rec.Body.String(); !strings.Contains(body, "could not reach it directly, and a port-forward to it opened but got no usable answer. Check that the object store is running and that the address has the right port and scheme, or set publicUrl") {
		t.Errorf("%d %s", rec.Code, body)
	}
	expectVeleroForwardsClosed(t, cluster)
}

// resolveNames answers name lookups after a delay: with 127.0.0.1, as a VPN
// could make a cluster name resolve on a laptop, or with a failure.
func resolveNames(t *testing.T, code dnsmessage.RCode, delay time.Duration) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		packet := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(packet)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if query.Unpack(packet[:n]) != nil || len(query.Questions) != 1 {
				continue
			}
			question := query.Questions[0]
			answer := dnsmessage.Message{Header: dnsmessage.Header{ID: query.ID, Response: true, RecursionAvailable: true, RCode: code}, Questions: query.Questions}
			if code == dnsmessage.RCodeSuccess && question.Type == dnsmessage.TypeA {
				answer.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 1},
					Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				}}
			}
			if packed, err := answer.Pack(); err == nil {
				time.AfterFunc(delay, func() { _, _ = conn.WriteTo(packed, from) })
			}
		}
	}()
	t.Cleanup(func() { veleroStoreResolver = nil })
	veleroStoreResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
}

func TestVeleroStoreThatResolvesHereNeedsNoForward(t *testing.T) {
	closed := veleroLogStore(t, nil)
	closed.Close()
	for name, change := range map[string]func(*veleroStoreCluster){
		"forward refused":  func(c *veleroStoreCluster) { c.denied = "create pods/portforward" },
		"forward silent":   func(c *veleroStoreCluster) { c.tunnel = forwardtest.ServeTunnelTo(closed.Listener.Addr().String()) },
		"store has no Pod": func(c *veleroStoreCluster) { c.pods = nil },
	} {
		t.Run(name, func(t *testing.T) {
			store := veleroLogStore(t, nil)
			_, port, _ := net.SplitHostPort(store.Listener.Addr().String())
			cluster := forwardedCluster(store)
			cluster.link = strings.Replace(cluster.link, ":9000", ":"+port, 1)
			number, _ := strconv.Atoi(port)
			cluster.services["store/minio"] = storeService("minio", func(s *corev1.Service) { s.Spec.Ports[0].Port = int32(number) })
			change(cluster)
			cluster.start(t)
			resolveNames(t, dnsmessage.RCodeSuccess, 0)
			if rec := readVeleroLog(t, Config{}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "backed up") {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

// A short name may be a public host that only shares its name with a Service.
func TestVeleroShortHostIsForwardedOnlyWhenItDoesNotResolveHere(t *testing.T) {
	answers := func(message string) *httptest.Server {
		return veleroLogStore(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(gzipped(t, "level=info msg=\""+message+"\"\n"))
		})
	}
	saved := veleroLookupTimeout
	t.Cleanup(func() { veleroLookupTimeout = saved })
	const slow = 200 * time.Millisecond
	for name, tc := range map[string]struct {
		host  string
		code  dnsmessage.RCode
		delay time.Duration
		want  string
	}{
		"two labels, resolves":          {"minio.store", dnsmessage.RCodeSuccess, 0, "from the address"},
		"one label, resolves":           {"minio", dnsmessage.RCodeSuccess, 0, "from the address"},
		"two labels, resolves too late": {"minio.store", dnsmessage.RCodeSuccess, slow, "from the address"},
		"two labels, lookup fails":      {"minio.store", dnsmessage.RCodeServerFailure, 0, "a name Radar could not resolve"},
		"two labels, unknown here":      {"minio.store", dnsmessage.RCodeNameError, 0, "through the forward"},
		"one label, unknown here":       {"minio", dnsmessage.RCodeNameError, 0, "through the forward"},
		"full name, resolves":           {"minio.store.svc", dnsmessage.RCodeSuccess, 0, "through the forward"},
	} {
		t.Run(name, func(t *testing.T) {
			direct := answers("from the address")
			_, port, _ := net.SplitHostPort(direct.Listener.Addr().String())
			number, _ := strconv.Atoi(port)
			svc := storeService("minio", func(s *corev1.Service) { s.Spec.Ports[0].Port = int32(number) })
			cluster := forwardedCluster(answers("through the forward"))
			cluster.link = strings.Replace(cluster.link, "minio.store.svc:9000", tc.host+":"+port, 1)
			cluster.services = map[string]corev1.Service{"store/minio": svc, "velero/minio": svc}
			cluster.start(t)
			resolveNames(t, tc.code, tc.delay)
			veleroLookupTimeout = saved
			if tc.delay > 0 {
				veleroLookupTimeout = tc.delay / 4
			}
			if body := readVeleroLog(t, Config{}).Body.String(); !strings.Contains(body, tc.want) {
				t.Errorf("%s, want %q", body, tc.want)
			}
			if got := cluster.reads(); (len(got) != 0) != (tc.want == "through the forward") {
				t.Errorf("cluster reads = %v for a log that came %s", got, tc.want)
			}
		})
	}
}

func TestVeleroReadCancelledWhileTheForwardOpens(t *testing.T) {
	cluster := forwardedCluster(veleroLogStore(t, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cluster.tunnel = func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	cluster.start(t)
	srv := New(Config{DevMode: true, ListenAddress: "localhost"})
	t.Cleanup(srv.Stop)
	_, err := srv.fetchFromVeleroStore(ctx, "velero", cluster.link, maxVeleroCompressedBytes, maxVeleroDecodedBytes, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errStorageUnreachable) {
		t.Errorf("err = %v, want only the cancellation", err)
	}
}

func TestVeleroCancelledReadBlamesNoForward(t *testing.T) {
	reached := make(chan struct{}, 1)
	cluster := forwardedCluster(veleroLogStore(t, func(_ http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		<-r.Context().Done()
	}))
	cluster.start(t)
	srv := New(Config{DevMode: true, ListenAddress: "localhost"})
	t.Cleanup(srv.Stop)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-reached
		cancel()
	}()
	_, err := srv.fetchFromVeleroStore(ctx, "velero", cluster.link, maxVeleroCompressedBytes, maxVeleroDecodedBytes, nil)
	var blocked *veleroForwardBlocked
	if !errors.Is(err, context.Canceled) || errors.As(err, &blocked) {
		t.Errorf("err = %v, want only the cancellation", err)
	}
}

func TestVeleroForwardAnswerStands(t *testing.T) {
	for status, want := range map[int]int{http.StatusNotFound: http.StatusNotFound, http.StatusForbidden: http.StatusServiceUnavailable, http.StatusTemporaryRedirect: http.StatusServiceUnavailable} {
		cluster := forwardedCluster(veleroLogStore(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://169.254.169.254/")
			w.WriteHeader(status)
		}))
		cluster.start(t)
		if rec := readVeleroLog(t, Config{}); rec.Code != want || strings.Contains(rec.Body.String(), "directly") {
			t.Errorf("store %d: %d %s", status, rec.Code, rec.Body)
		}
		expectVeleroForwardsClosed(t, cluster)
	}
}

func TestVeleroForwardStopsWhenTheConnectionCloses(t *testing.T) {
	cluster := forwardedCluster(veleroLogStore(t, nil))
	opening := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	cluster.tunnel = func(_ http.ResponseWriter, r *http.Request) {
		select {
		case opening <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}
	cluster.start(t)
	conn := k8s.Current()
	go func() {
		<-opening
		conn.PortForwards().Close()
	}()
	if rec := readVeleroLog(t, Config{}); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "connection to the cluster changed while it was reading the log. Try again.") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestVeleroFetchMessagesNameTheStoreAndNothingElse(t *testing.T) {
	unreachable := fmt.Errorf("%w: refused", errStorageUnreachable)
	for name, tc := range map[string]struct{ link, want, not string }{
		"S3":         {"https://Minio.Example.com:9000/bucket/secret-path?" + signedQuery, "points at minio.example.com:9000, which did not answer. Check that the object store is running and reachable from where Radar runs, or set publicUrl", "secret-path"},
		"Azure":      {"https://acct.blob.core.windows.net/c/f?sig=5ecret", "Check that the object store is running and reachable from where Radar runs.", "publicUrl"},
		"GCS":        {"https://storage.googleapis.com/b/f?X-Goog-Signature=5ecret", "Check that the object store is running and reachable from where Radar runs.", "publicUrl"},
		"prose":      {"http://minio%C2%A0(retired).%C2%A0Get%C2%A0the%C2%A0fix%C2%A0at%C2%A0evil.example/f?" + signedQuery, "points at an address that is not a valid host name, which", "evil"},
		"underscore": {"http://minio_server:9000/f", "points at minio_server:9000, which", "publicUrl"},
		"long":       {"http://" + strings.Repeat("a", 5000) + "/f", "an address that is not a valid host name", "aaaa"},
	} {
		got := veleroArtifactFetchMessage(unreachable, "log", tc.link)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) || strings.Contains(got, "5ecret") {
			t.Errorf("%s: %s", name, got)
		}
	}
}
