package server

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	k8sexec "k8s.io/client-go/util/exec"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

// Runs the script over an invented /proc with a kill that only records.
func TestStopDebugContainerScriptSignalsOnlyItsOwnContainer(t *testing.T) {
	const own, app = "0::/", "0::/../cri-containerd-app.scope"
	const hostApp, hostDebug = "0::/kubepods/cri-containerd-app.scope", "0::/kubepods/cri-containerd-debugid.scope"
	const general, sysAdmin, privileged = "00000000a80c25fb", "00000000a82425fb", "000001ffffffffff"
	type process struct{ pid, mount, cgroup string }
	debugger := process{"40", "debug", own}
	for _, tc := range []struct {
		name      string
		nspid     string // of the script's own process; empty means its real PID
		cap, id   string // what the container could hold, and its ID
		cgroup    string // of the script's own process
		processes []process
		want      []string
		leaves    string // process that moves to the app's cgroup after the first signal
		killFails bool
		tracers   map[string]string // thread to the PID that traces it; process 1 has the threads 1 and 91
	}{
		{"shared process namespace", "", general, "debugid", own, []process{{"1", "app", app}, {"7", "app", app}, debugger, {"41", "debug", own}}, []string{"40", "41"}, "", false, nil},
		{"two debug containers", "", general, "debugid", own, []process{{"1", "app", app}, {"30", "other", "0::/../cri-containerd-other.scope"}, debugger}, []string{"40"}, "", false, nil},
		{"debug container in the app's mount namespace", "", general, "debugid", own, []process{{"1", "debug", app}, {"7", "debug", app}, debugger}, []string{"40"}, "", false, nil},
		{"exiting app process that reports the root cgroup", "", general, "debugid", own, []process{{"1", "app", own}, debugger}, []string{"40"}, "", false, nil},
		{"cgroup v1, first controller shared", "", general, "debugid", "9:rdma:/\n1:cpu:/pod/debug", []process{{"1", "debug", "9:rdma:/\n1:cpu:/pod/app"}, {"40", "debug", "9:rdma:/\n1:cpu:/pod/debug"}}, []string{"40"}, "", false, nil},
		{"own process namespace", "", general, "debugid", own, []process{{"1", "debug", own}}, []string{"1"}, "", false, nil},
		{"only the app is visible", "", general, "debugid", own, []process{{"1", "app", app}}, nil, "", false, nil},
		{"/proc of a parent process namespace", "3033746 $$", general, "debugid", own, []process{debugger}, nil, "", false, nil},
		{"/proc of an unrelated process namespace", "none", general, "debugid", own, []process{debugger}, nil, "", false, nil},
		{"no cgroup record", "", general, "debugid", "", []process{{"1", "debug", ""}, {"40", "debug", ""}}, nil, "", false, nil},
		{"privileged", "", privileged, "debugid", hostDebug, []process{{"1", "app", hostApp}, {"40", "debug", hostDebug}}, []string{"40"}, "", false, nil},
		{"privileged, in the app's mount namespace and cgroup", "", privileged, "debugid", hostApp, []process{{"1", "debug", hostApp}, {"40", "debug", hostApp}}, nil, "", false, nil},
		{"privileged, in the app's mount namespace, cgroup and cgroup namespace", "", privileged, "debugid", own, []process{{"1", "debug", own}, {"40", "debug", own}}, nil, "", false, nil},
		{"SYS_ADMIN alone, in the app's mount namespace and cgroup", "", sysAdmin, "debugid", hostApp, []process{{"1", "debug", hostApp}}, nil, "", false, nil},
		{"privileged, ID unknown", "", privileged, "", hostApp, []process{{"1", "debug", hostApp}}, nil, "", false, nil},
		{"capabilities unknown", "", "", "debugid", hostApp, []process{{"1", "debug", hostApp}}, nil, "", false, nil},
		{"PID that no longer belongs to the container", "", general, "debugid", own, []process{{"1", "app", app}, {"30", "debug", own}, debugger}, []string{"30", "40"}, "30", false, nil},
		{"no permission to signal", "", general, "debugid", own, []process{debugger}, nil, "", true, nil},
		{"debugger attached to the app", "", general, "debugid", own, []process{{"1", "app", app}, debugger, {"41", "debug", own}}, nil, "", false, map[string]string{"1": "41"}},
		{"debugger attached to a single thread of the app", "", general, "debugid", own, []process{{"1", "app", app}, debugger, {"41", "debug", own}}, nil, "", false, map[string]string{"91": "41"}},
		{"tracer of another user attached to the app", "", general, "debugid", own, []process{{"1", "app", app}, debugger, {"41", "unreadable", own}}, nil, "", false, map[string]string{"1": "41"}},
		{"tracing inside the container", "", general, "debugid", own, []process{{"1", "app", app}, debugger, {"41", "debug", own}}, []string{"40", "41"}, "", false, map[string]string{"41": "40"}},
		{"app traced from another container", "", general, "debugid", own, []process{{"1", "app", app}, {"30", "other", "0::/../cri-containerd-other.scope"}, debugger}, []string{"40"}, "", false, map[string]string{"1": "30"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proc := t.TempDir()
			write := func(path, content string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, mount := range []string{"app", "debug", "other"} {
				write(filepath.Join(proc, "mounts", mount), "")
			}
			for _, p := range tc.processes {
				if p.cgroup != "" {
					p.cgroup += "\n"
				}
				write(filepath.Join(proc, p.pid, "cgroup"), p.cgroup)
				for _, thread := range []string{p.pid, "9" + p.pid} {
					write(filepath.Join(proc, p.pid, "task", thread, "cgroup"), p.cgroup)
					write(filepath.Join(proc, p.pid, "task", thread, "status"), "Name:\tsh\nTracerPid:\t"+cmp.Or(tc.tracers[thread], "0")+"\nUid:\t0\n")
				}
				if err := os.Mkdir(filepath.Join(proc, p.pid, "ns"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(proc, "mounts", p.mount), filepath.Join(proc, p.pid, "ns", "mnt")); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(proc, "own-cgroup"), tc.cgroup+"\n")
			if tc.cgroup == "" {
				write(filepath.Join(proc, "own-cgroup"), "")
			}
			nspid := tc.nspid
			if nspid == "" {
				nspid = "$$"
			}
			kill, sleep := `echo "$1 $2"`, ":"
			if tc.killFails {
				kill = "return 1"
			}
			if tc.leaves != "" {
				sleep = `echo "` + app + `" > /proc/` + tc.leaves + "/cgroup"
			}
			script := `kill() { ` + kill + `; }; sleep() { ` + sleep + `; }
mkdir -p "/proc/$$/ns" /proc/self; cp /proc/own-cgroup "/proc/$$/cgroup"; ln -s /proc/mounts/debug "/proc/$$/ns/mnt"
printf 'Name:\tsh\nNSpid:\t%s\nCapBnd:\t%s\n' "` + nspid + `" "` + tc.cap + `" > /proc/self/status
` + stopDebugContainerScript
			out, err := exec.Command("/bin/sh", "-c", strings.ReplaceAll(script, "/proc", proc), "sh", tc.id).Output()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			var want []string
			for _, signal := range []string{"-TERM", "-HUP", "-KILL"} {
				for _, pid := range tc.want {
					if signal == "-TERM" || pid != tc.leaves {
						want = append(want, signal+" "+pid)
					}
				}
			}
			got := strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' })
			if !slices.Equal(got, want) {
				t.Fatalf("signals = %q, want %q", got, want)
			}
			wantExit, gotExit := 0, 0
			if tc.want == nil {
				wantExit = stopDebugExitUnproven
				if tc.tracers != nil {
					wantExit = stopDebugExitTracing
				}
			}
			if exit != nil {
				gotExit = exit.ExitCode()
			}
			if gotExit != wantExit {
				t.Fatalf("exit = %d, want %d", gotExit, wantExit)
			}
		})
	}
}

func TestStopDebugContainerScriptReadsSysAdmin(t *testing.T) {
	_, pattern, _ := strings.Cut(stopDebugContainerScript, "case $cap in\n")
	pattern, _, _ = strings.Cut(pattern, ") ;;")
	for digit := range 16 {
		capabilities := fmt.Sprintf("0000000000%x00000", digit)
		err := exec.Command("/bin/sh", "-c", "case $1 in "+pattern+") ;; *) exit 1;; esac", "sh", capabilities).Run()
		if without := err == nil; without != (digit&2 == 0) {
			t.Errorf("CapBnd %s: read as without SYS_ADMIN = %v", capabilities, without)
		}
	}
}

func debuggedPod(state corev1.ContainerState) corev1.Pod {
	return corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-0", UID: "reviewed"},
		Spec: corev1.PodSpec{
			Containers:          []corev1.Container{{Name: "api"}},
			EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug-1"}}},
		},
		Status: corev1.PodStatus{
			ContainerStatuses:          []corev1.ContainerStatus{{Name: "api", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
			EphemeralContainerStatuses: []corev1.ContainerStatus{{Name: "debug-1", ContainerID: "containerd://debugid", State: state}},
		},
	}
}

func TestStopDebugContainer(t *testing.T) {
	previous := stopDebugConfirmTimeout
	stopDebugConfirmTimeout = 10 * time.Millisecond
	defer func() { stopDebugConfirmTimeout = previous }()
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}}
	killed := k8sexec.CodeExitError{Err: errors.New("command terminated with exit code 137"), Code: 137}
	const stop = `{"uid":"reviewed","container":"debug-1"}`

	for _, tc := range []struct {
		name        string
		server      *Server
		body        string
		before      corev1.ContainerState
		execErr     error
		after       corev1.ContainerState
		wantExec    bool
		wantStatus  int
		wantText    string
		wantOutcome string
	}{
		{"ends", localServer(), stop, running, killed, ended, true, 200, `"status":"terminated"`, "success"},
		{"ends, on a shared Radar without sign-in", &Server{listenAddress: "0.0.0.0"}, stop, running, killed, ended, true, 200, `"status":"terminated"`, "success"},
		{"ends, as the signed-in user", &Server{listenAddress: "0.0.0.0", authConfig: auth.Config{Mode: "proxy"}}, stop, running, killed, ended, true, 200, `"status":"terminated"`, "success"},
		{"command succeeds but the container runs on", localServer(), stop, running, nil, running, true, 409, "debug-1 is still running. Its main program may ignore stop signals", "failed"},
		{"connection lost and the container runs on", localServer(), stop, running, errors.New("stream reset"), running, true, 504, "Kubernetes has not reported that it ended", "unknown"},
		{"connection lost but the container ended", localServer(), stop, running, errors.New("stream reset"), ended, true, 200, `"status":"terminated"`, "success"},
		{"Kubernetes doesn't say that it ended", localServer(), stop, running, killed, corev1.ContainerState{}, true, 504, "Kubernetes has not reported that it ended", "unknown"},
		{"debugger attached to the app", localServer(), stop, running, k8sexec.CodeExitError{Err: errors.New("exit 66"), Code: 66}, running, true, 409, "a debugger or tracer in debug-1 is attached to the app", "failed"},
		{"exec refused by a webhook", localServer(), stop, running, errors.New(`unable to upgrade connection: admission webhook "no-exec" denied the request: blocked`), running, true, 409, `Radar stopped nothing: it couldn't run a command in debug-1: unable to upgrade connection: admission webhook`, "failed"},
		{"kubelet out of reach", localServer(), stop, running, errors.New("unable to upgrade connection: error dialing backend: timeout"), running, true, 409, "Radar stopped nothing", "failed"},
		{"nothing provable", localServer(), stop, running, k8sexec.CodeExitError{Err: errors.New("exit 65"), Code: 65}, running, true, 409, "couldn't tell which processes belong to debug-1", "failed"},
		{"no shell", localServer(), stop, running, errors.New(`exec: "/bin/sh": stat /bin/sh: no such file or directory`), running, true, 409, "its image has no shell", "failed"},
		{"no shell, exit code 127", localServer(), stop, running, k8sexec.CodeExitError{Err: errors.New("exit 127"), Code: 127}, running, true, 409, "its image has no shell", "failed"},
		{"no shell, exit code 126", localServer(), stop, running, k8sexec.CodeExitError{Err: errors.New("exit 126"), Code: 126}, running, true, 409, "its image has no shell", "failed"},
		{"no permission", localServer(), stop, running, apierrors.NewForbidden(corev1.Resource("pods/exec"), "api-0", errors.New("no")), running, true, 403, "Kubernetes refused to run the stop command", "denied"},
		{"the app's container", localServer(), `{"uid":"reviewed","container":"api"}`, running, nil, running, false, 400, "api is not a debug container of this Pod", "failed"},
		{"unknown container", localServer(), `{"uid":"reviewed","container":"debug-2"}`, running, nil, running, false, 400, "debug-2 is not a debug container of this Pod", "failed"},
		{"another Pod under the name", localServer(), `{"uid":"older","container":"debug-1"}`, running, nil, running, false, 409, `"error":"The Pod was replaced since you opened it.`, "failed"},
		{"already ended", localServer(), stop, ended, nil, ended, false, 409, "debug-1 is not running", "failed"},
		{"no Pod UID", localServer(), `{"container":"debug-1"}`, running, nil, running, false, 400, "uid and container are required", ""},
		{"a command in the request", localServer(), `{"uid":"reviewed","container":"debug-1","command":"kill 1"}`, running, nil, running, false, 400, "invalid request body", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var execs []url.Values
			wantUser := ""
			if tc.server.authConfig.Mode == "proxy" {
				wantUser = "alice"
			}
			tc.server.newExecutor = func(config *rest.Config, u *url.URL) (remotecommand.Executor, error) {
				if config.Impersonate.UserName != wantUser {
					t.Errorf("ran as %q, want %q", config.Impersonate.UserName, wantUser)
				}
				execs = append(execs, u.Query())
				return &fakeExecutor{t: t, respond: func(*testing.T, remotecommand.StreamOptions) error { return tc.execErr }}, nil
			}
			response, audit := servePodDebug(t, tc.server, "/debug/stop", tc.body, func(w http.ResponseWriter, r *http.Request) {
				state := tc.before
				if len(execs) > 0 {
					state = tc.after
				}
				if user := r.Header.Get("Impersonate-User"); user != wantUser {
					t.Errorf("read the Pod as %q, want %q", user, wantUser)
				}
				_ = json.NewEncoder(w).Encode(debuggedPod(state))
			})
			if response.Code != tc.wantStatus || !strings.Contains(response.Body.String(), tc.wantText) {
				t.Fatalf("response = %d %s", response.Code, response.Body)
			}
			if (len(execs) == 1) != tc.wantExec {
				t.Fatalf("ran %d commands", len(execs))
			}
			if tc.wantExec && (execs[0].Get("container") != "debug-1" || !slices.Equal(execs[0]["command"], []string{"/bin/sh", "-c", stopDebugContainerScript, "sh", "debugid"})) {
				t.Fatalf("exec = %v", execs[0])
			}
			if tc.wantOutcome == "" && audit != "" || tc.wantOutcome != "" && !strings.Contains(audit, `outcome="`+tc.wantOutcome+`" debugContainer="`) {
				t.Fatalf("audit = %s, want outcome %s", audit, tc.wantOutcome)
			}
		})
	}
}

func TestStopDebugContainerWhenThePodCannotBeRead(t *testing.T) {
	previous := stopDebugConfirmTimeout
	stopDebugConfirmTimeout = 10 * time.Millisecond
	defer func() { stopDebugConfirmTimeout = previous }()
	forbidden := apiRefusal(403, metav1.StatusReasonForbidden, "pods is forbidden")
	unauthorized := apiRefusal(401, metav1.StatusReasonUnauthorized, "Unauthorized")
	missing := apiRefusal(404, metav1.StatusReasonNotFound, "pods not found")
	for _, tc := range []struct {
		name        string
		refusal     *metav1.Status
		afterExec   bool
		wantStatus  int
		wantOutcome string
	}{
		{"no permission", forbidden, false, 403, "denied"},
		{"no such Pod", missing, false, 404, "failed"},
		// The UI takes a 401 for its own sign-in and reloads the page.
		{"credentials rejected", unauthorized, false, 500, "failed"},
		{"Pod gone after the command ran", missing, true, 504, "unknown"},
		{"credentials rejected after the command ran", unauthorized, true, 504, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran, server := false, localServer()
			server.newExecutor = func(*rest.Config, *url.URL) (remotecommand.Executor, error) {
				return &fakeExecutor{t: t, respond: func(*testing.T, remotecommand.StreamOptions) error { ran = true; return nil }}, nil
			}
			response, audit := servePodDebug(t, server, "/debug/stop", `{"uid":"reviewed","container":"debug-1"}`, func(w http.ResponseWriter, _ *http.Request) {
				if ran == tc.afterExec {
					w.WriteHeader(int(tc.refusal.Code))
					_ = json.NewEncoder(w).Encode(tc.refusal)
					return
				}
				_ = json.NewEncoder(w).Encode(debuggedPod(corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}))
			})
			if response.Code == 500 && !strings.Contains(response.Body.String(), `"code":"unavailable"`) {
				t.Fatalf("the UI would read %s as a stop that may have happened", response.Body)
			}
			if response.Code != tc.wantStatus || ran != tc.afterExec || !strings.Contains(audit, `outcome="`+tc.wantOutcome+`"`) {
				t.Fatalf("response = %d %s, ran = %v, audit = %s", response.Code, response.Body, ran, audit)
			}
		})
	}
}

func TestStopDebugContainerFollowsTerminalAccess(t *testing.T) {
	previous := k8s.ForceDisableExec
	k8s.ForceDisableExec = true
	defer func() { k8s.ForceDisableExec = previous }()
	server := &Server{listenAddress: "0.0.0.0", authConfig: auth.Config{Mode: "proxy"}}
	response, _ := servePodDebug(t, server, "/debug/stop", `{"uid":"reviewed","container":"debug-1"}`, func(http.ResponseWriter, *http.Request) {
		t.Error("reached the API server with exec disabled")
	})
	if response.Code != http.StatusForbidden {
		t.Fatalf("response = %d %s", response.Code, response.Body)
	}
}
