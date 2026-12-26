package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/portforward"
)

func serviceTestManager(t *testing.T, svc *corev1.Service, pods ...*corev1.Pod) *ClientManager {
	t.Helper()
	cs := fake.NewClientset(svc)
	for _, pod := range pods {
		if err := cs.Tracker().Add(pod); err != nil {
			t.Fatal(err)
		}
	}
	f := informers.NewSharedInformerFactory(cs, 0)
	services := f.Core().V1().Services().Informer()
	instances := f.Core().V1().Pods().Informer()
	f.Start(t.Context().Done())
	if !cache.WaitForCacheSync(t.Context().Done(), services.HasSynced, instances.HasSynced) {
		t.Fatal("informer sync failed")
	}
	return &ClientManager{pf: newPFManager(), watchers: map[string]*contextWatcher{"ctx": {factory: f}}}
}

func TestServiceForwardPorts(t *testing.T) {
	https := "https"
	selector := map[string]string{"app": "web"}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "apps"}, Spec: corev1.ServiceSpec{
		Selector: selector, Ports: []corev1.ServicePort{
			{Protocol: corev1.ProtocolUDP, Port: 80, TargetPort: intstr.FromInt32(9999)},
			{Protocol: corev1.ProtocolTCP, Port: 80, TargetPort: intstr.FromString("http")},
			{Protocol: corev1.ProtocolTCP, Port: 443, AppProtocol: &https, TargetPort: intstr.FromInt32(8443)},
		},
	}}
	pod := func(name string, port int32) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: name, Labels: selector}}
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Ready: true}}
		p.Spec.Containers = []corev1.Container{{Name: "server"}}
		if port != 0 {
			p.Spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "http", Protocol: "TCP", ContainerPort: port}}
		}
		return p
	}
	missing := pod("a", 0)
	gated := pod("b", 80)
	gated.Status.Conditions[0].Status = corev1.ConditionFalse
	app := pod("c", 8080)
	sidecar := pod("d", 8081)
	always := corev1.ContainerRestartPolicyAlways
	sidecar.Spec.InitContainers = sidecar.Spec.Containers
	sidecar.Spec.InitContainers[0].RestartPolicy = &always
	sidecar.Spec.Containers = []corev1.Container{{Name: "app"}}
	init := sidecar.DeepCopy()
	init.Name = "e"
	init.Spec.InitContainers[0].RestartPolicy = nil
	gone := pod("terminating", 8082)
	now := metav1.Now()
	gone.DeletionTimestamp = &now
	other := pod("unrelated", 7777)
	other.Labels = map[string]string{"app": "other"}
	wrongNS := pod("other-namespace", 7777)
	wrongNS.Namespace = "other"
	pods := []*corev1.Pod{sidecar, missing, gated, init, app, gone, other, wrongNS}
	m := serviceTestManager(t, svc, pods...)
	ports, err := m.forwardPorts("ctx", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	want := []forwardTarget{{name: "c", port: 8080}, {name: "d", port: 8081}}
	if len(ports) != 2 || !reflect.DeepEqual(ports[0].targets, want) || ports[1].Ready != 4 || ports[1].targets[0].port != 8443 || ports[1].Protocol != "https" {
		t.Fatalf("unexpected ports: %+v", ports)
	}
	headless := svc.DeepCopy()
	headless.Spec.ClusterIP = corev1.ClusterIPNone
	resolved, err := resolveForwardPorts(headless, []*corev1.Pod{missing})
	if err != nil || resolved[0].targets[0].port != 80 {
		t.Fatalf("headless: %+v %v", resolved, err)
	}
	without := svc.DeepCopy()
	without.Spec.Selector = nil
	isolated := serviceTestManager(t, without, pods...)
	if _, err := isolated.ServiceForwardPorts("ctx", "apps", "web"); err == nil || !strings.Contains(err.Error(), "selector") {
		t.Fatalf("selector error: %v", err)
	}
	t.Cleanup(m.pf.stopAll)
	for _, tc := range []struct {
		port                 uint16
		mode, protocol, want string
	}{
		{22, forwardSingle, "tcp", "does not expose"},
		{80, forwardPage, "https", "plain HTTP"},
		{443, forwardPage, "http", "TLS"},
		{80, "other", "http", "unknown routing"},
	} {
		if _, err := m.StartServicePortForward("ctx", "apps", "web", 0, tc.port, tc.mode, tc.protocol); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %s, got %v", tc.want, err)
		}
	}
}

type serviceHarness struct {
	m       *ClientManager
	client  *http.Client
	info    PortForwardInfo
	url     string
	targets []forwardTarget
	// deleted Pods are gone for good; others missing from targets are unready.
	deleted []string
	source  forwardSource
}

// Substitute only the Kubernetes tunnel. Requests traverse the real local listener and proxy.
func startServiceHarness(t *testing.T, mode string, tls bool) *serviceHarness {
	t.Helper()
	h := &serviceHarness{m: &ClientManager{pf: newPFManager()}}
	servers := map[string]uint16{}
	scheme := "http"
	for _, name := range []string{"a", "b", "c"} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Host", r.Host)
			switch r.URL.Path {
			case "/start":
				http.Redirect(w, r, "step", http.StatusFound)
				return
			case "/step":
				http.Redirect(w, r, "/home?q=1#section", http.StatusTemporaryRedirect)
				return
			}
			_, _ = io.WriteString(w, name)
		})
		var server *httptest.Server
		if tls {
			server = httptest.NewTLSServer(handler)
			scheme = "https"
		} else {
			server = httptest.NewServer(handler)
		}
		t.Cleanup(server.Close)
		h.client = server.Client()
		h.client.Timeout = 3 * time.Second
		servers[name] = uint16(server.Listener.Addr().(*net.TCPAddr).Port)
		h.targets = append(h.targets, forwardTarget{name: name, port: 8080})
	}
	t.Cleanup(h.m.pf.stopAll)
	resolve := func() ([]forwardTarget, error) {
		if len(h.targets) == 0 {
			return nil, errors.New("no ready Pods")
		}
		return h.targets, nil
	}
	build := func(target forwardTarget) tunnelBuilder {
		return func(ctx context.Context, ready chan struct{}, _ context.CancelCauseFunc) (portForwarder, error) {
			return &fakePortForwarder{run: func() error { close(ready); <-ctx.Done(); return nil },
				ports: func() ([]portforward.ForwardedPort, error) {
					return []portforward.ForwardedPort{{Local: servers[target.name], Remote: target.port}}, nil
				},
			}, nil
		}
	}
	alive := func(target forwardTarget) bool { return !slices.Contains(h.deleted, target.name) }
	h.source = forwardSource{resolve: resolve, alive: alive, build: build}
	info, err := h.m.pf.startService(PortForwardInfo{Context: "ctx", Namespace: "apps", ServiceName: "web", Mode: mode, Protocol: scheme, RemotePort: 80}, h.source)
	if err != nil {
		t.Fatal(err)
	}
	h.info = info
	h.url = fmt.Sprintf("%s://127.0.0.1:%d", scheme, info.LocalPort)
	return h
}

func (h *serviceHarness) check(t *testing.T, dest, want string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dest != "" {
		req.Header.Set("Sec-Fetch-Dest", dest)
		req.Header.Set("Sec-Fetch-Mode", "navigate")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if want == "unavailable" && resp.StatusCode == 503 {
		return
	}
	if string(b) != want || resp.Header.Get("X-Host") != req.Host {
		t.Fatalf("%s: got %q host %q, want %q %q", dest, b, resp.Header.Get("X-Host"), want, req.Host)
	}
}

func TestServiceForwardPage(t *testing.T) {
	h := startServiceHarness(t, forwardPage, false)
	for _, want := range []string{"a", "b", "c", "a"} {
		h.check(t, "document", want)
		h.check(t, "style", want)
		h.check(t, "iframe", want)
		h.check(t, "", want)
	}
	targets := h.m.pf.list()[0].Targets
	if targets[0].Count != 2 || targets[1].Count != 1 || targets[2].Count != 1 {
		t.Fatalf("page loads: %+v", targets)
	}
	if err := h.m.NextPortForwardPod(h.info.ID); err != nil {
		t.Fatal(err)
	}
	h.client.CloseIdleConnections()
	h.check(t, "document", "b")
	h.targets = h.targets[:1]
	h.m.pf.refreshServices("ctx", "", nil)
	h.check(t, "document", "a")
	if err := h.m.NextPortForwardPod(h.info.ID); err == nil {
		t.Fatal("no alternative Pod")
	}
	all := h.targets
	h.targets = nil
	h.m.pf.refreshServices("ctx", "", nil)
	h.check(t, "document", "unavailable")
	if info := h.m.pf.list()[0]; info.ReadyPods != 0 || info.Status != "waiting" {
		t.Fatal(info)
	}
	h.targets = all
	h.m.pf.refreshServices("ctx", "", nil)
	h.check(t, "document", "a")
}

func TestServiceForwardRedirect(t *testing.T) {
	h := startServiceHarness(t, forwardPage, false)
	h.targets = h.targets[:2]
	h.m.pf.refreshServices("ctx", "", nil)
	base := h.url
	for _, want := range []string{"a", "b", "a", "b"} {
		h.url = base + "/start"
		h.check(t, "document", want)
		h.url = base + "/asset"
		h.check(t, "style", want)
	}
	targets := h.m.pf.list()[0].Targets
	if targets[0].Count != 2 || targets[1].Count != 2 {
		t.Fatalf("redirects counted as new visits: %+v", targets)
	}
}

func TestServiceForwardTLS(t *testing.T) {
	h := startServiceHarness(t, forwardConnection, true)
	for _, want := range []string{"a", "b", "c", "a"} {
		h.check(t, "document", want)
		h.check(t, "document", want)
		h.client.CloseIdleConnections()
	}
}

func TestServiceForwardProtocol(t *testing.T) {
	for _, tc := range []struct {
		port            int32
		name, app, want string
		required        bool
	}{
		{443, "web", "", "https", false},
		{8443, "web", "http", "http", false},
		{6379, "http", "", "tcp", false},
		{8888, "web", "kubernetes.io/wss", "https", true},
		{80, "https", "", "https", false},
	} {
		p := corev1.ServicePort{Name: tc.name, Port: tc.port}
		if tc.app != "" {
			p.AppProtocol = &tc.app
		}
		got, err := resolveForwardPorts(&corev1.Service{Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{p}}}, nil)
		if err != nil || got[0].Protocol != tc.want || got[0].TLSRequired != tc.required {
			t.Errorf("protocol for %+v: %+v %v", tc, got, err)
		}
	}
}

func TestServiceForwardColdWatcher(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	h.check(t, "", "a")
	r := h.m.pf.sessions[h.info.ID].service
	r.mu.Lock()
	first := r.tunnels[h.targets[0]]
	r.mu.Unlock()
	h.m.watchers = map[string]*contextWatcher{"ctx": {factory: informers.NewSharedInformerFactory(fake.NewClientset(), 0)}}
	resolve := r.resolve
	r.resolve = func() ([]forwardTarget, error) {
		_, err := h.m.forwardPorts("ctx", "apps", "web")
		return nil, err
	}
	h.m.pf.refreshServices("ctx", "", nil)
	if got := h.m.pf.list()[0]; got.Status != "waiting" || got.Error != errForwardSync.Error() || got.NextPod != "" || first.ctx.Err() != nil {
		t.Fatalf("cold watcher interrupted the route: %+v", got)
	}
	h.check(t, "", "a")
	r.resolve = resolve
	h.m.pf.refreshServices("ctx", "", nil)
	if got := h.m.pf.list()[0]; got.Status != "ready" || got.Targets[0].Count != 1 || first.ctx.Err() != nil {
		t.Fatalf("did not resume the existing connection: %+v", got)
	}
}

func TestServiceForwardDeltaScope(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	h.targets = nil
	h.m.pf.refreshServices("ctx", "Service", &KindDelta{Removed: []string{"apps/other"}, Upserts: []any{ServiceInfo{Namespace: "other", Name: "web"}}})
	h.m.pf.refreshServices("ctx", "Pod", &KindDelta{Upserts: []any{PodInfo{Namespace: "other", Name: "a"}}})
	if got := h.m.pf.list()[0]; got.Status != "ready" {
		t.Fatal("unrelated event refreshed the route")
	}
	h.m.pf.refreshServices("ctx", "Pod", &KindDelta{Removed: []string{"apps/a"}})
	if got := h.m.pf.list()[0]; got.Status != "waiting" || got.Targets == nil {
		t.Fatalf("missed Pod removal: %+v", got)
	}
}

func TestServiceForwardStaleListener(t *testing.T) {
	h := startServiceHarness(t, forwardPage, false)
	r := h.m.pf.sessions[h.info.ID].service
	tunnel := r.tunnels[h.targets[0]]
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tunnel.mu.Lock()
	tunnel.addr = l.Addr().String()
	old := tunnel.session
	tunnel.mu.Unlock()
	l.Close()
	h.check(t, "document", "a")
	if old.Err() == nil || h.m.pf.list()[0].Targets[0].Count != 1 {
		t.Fatal("failed to reopen the stale listener once")
	}
}

func TestServiceForwardFailedTunnel(t *testing.T) {
	h := startServiceHarness(t, forwardPage, false)
	h.check(t, "document", "a")
	r := h.m.pf.sessions[h.info.ID].service
	r.mu.Lock()
	build := r.build
	r.build = func(target forwardTarget) tunnelBuilder {
		open := build(target)
		if target.name != "b" {
			return open
		}
		fail := true
		return func(ctx context.Context, ready chan struct{}, cancel context.CancelCauseFunc) (portForwarder, error) {
			if fail {
				fail = false
				return nil, errors.New("test transport failure")
			}
			return open(ctx, ready, cancel)
		}
	}
	r.mu.Unlock()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got := h.m.pf.list()[0]
	if resp.StatusCode != 502 || got.Status != "degraded" || got.Error == "" || got.Targets[1].Count != 0 || got.Targets[1].Error == "" {
		t.Fatalf("failed dial counted or hidden: %d %+v", resp.StatusCode, got)
	}
	h.check(t, "style", "b")
	if h.m.pf.list()[0].Status != "degraded" {
		t.Fatal("asset hid the failed page")
	}
	for _, want := range []string{"c", "a", "b"} {
		h.check(t, "document", want)
	}
	if got = h.m.pf.list()[0]; got.Status != "ready" || got.Error != "" || got.Targets[1].Count != 1 {
		t.Fatalf("failed to recover: %+v", got)
	}
}

func TestServiceForwardSwitchDuringAccept(t *testing.T) {
	h := startServiceHarness(t, forwardConnection, true)
	r := h.m.pf.sessions[h.info.ID].service
	previous := r.clients
	if err := h.m.NextPortForwardPod(h.info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pick(previous, true, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("socket accepted before switch consumed a turn: %v", err)
	}
	h.check(t, "", "b")
	h.client.CloseIdleConnections()
	h.check(t, "", "c")
}

func TestServiceForwardTunnelLifetime(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	r := h.m.pf.sessions[h.info.ID].service
	first := r.tunnels[h.targets[0]]
	if err := h.m.NextPortForwardPod(h.info.ID); err != nil || first.ctx.Err() == nil {
		t.Fatalf("previous pinned tunnel still active: %v", err)
	}
	visit, err := r.pick(r.clients, true, "")
	if err != nil {
		t.Fatal(err)
	}
	visit.report(false)
	visit.release()
	r.mu.Lock()
	visit.tunnel.idle.Reset(0)
	r.mu.Unlock()
	select {
	case <-visit.tunnel.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("idle tunnel not released")
	}
	h.check(t, "", "b")
	if h.m.pf.list()[0].Targets[1].Count != 2 {
		t.Fatal("idle expiry lost counts")
	}
}

type transientListener struct {
	net.Listener
	attempts int
}

func (l *transientListener) Accept() (net.Conn, error) {
	l.attempts++
	if l.attempts == 1 {
		return nil, syscall.EMFILE
	}
	return nil, net.ErrClosed
}

func TestServiceForwardTransientAccept(t *testing.T) {
	l := &transientListener{}
	r := &serviceForward{ctx: t.Context()}
	if err := r.serve(l); !errors.Is(err, net.ErrClosed) || l.attempts != 2 {
		t.Fatalf("listener terminated after transient error: %v", err)
	}
}

func TestServiceForwardSingleReplacesDeletedPod(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	all := h.targets
	step := func(targets []forwardTarget, status, pod string) {
		t.Helper()
		h.targets = targets
		h.m.pf.refreshServices("ctx", "", nil)
		if info := h.m.pf.list()[0]; info.Status != status || info.PodName != pod || info.LocalPort != h.info.LocalPort {
			t.Fatalf("got %s on %s, want %s on %s", info.Status, info.PodName, status, pod)
		}
	}
	step(all[1:], "waiting", "a")
	step(all, "ready", "a")

	// The only replica goes away before its replacement is ready.
	h.deleted = []string{"a"}
	step(nil, "waiting", "a")
	step(all[1:2], "ready", "b")
	h.client.CloseIdleConnections()
	h.check(t, "", "b")

	// Deleted after it had already turned unready.
	step(all[2:], "waiting", "b")
	h.deleted = []string{"a", "b"}
	step(all[2:], "ready", "c")

	// A StatefulSet Pod returns under the same name with a new UID.
	h.deleted = []string{"a", "b", "c"}
	step([]forwardTarget{{name: "c", uid: "new", port: 8080}}, "ready", "c")
	h.client.CloseIdleConnections()
	h.check(t, "", "c")
}

func TestServiceForwardSingle(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	h.check(t, "", "a")
	h.client.CloseIdleConnections()
	h.check(t, "", "a")
	if err := h.m.NextPortForwardPod(h.info.ID); err != nil {
		t.Fatal(err)
	}
	h.client.CloseIdleConnections()
	h.check(t, "", "b")
	h.targets = h.targets[2:]
	h.m.pf.refreshServices("ctx", "", nil)
	if info := h.m.pf.list()[0]; info.Status != "waiting" || info.NextPod != "c" || info.PodName != "b" {
		t.Fatal(info)
	}
	if err := h.m.NextPortForwardPod(h.info.ID); err != nil {
		t.Fatal(err)
	}
	h.client.CloseIdleConnections()
	h.check(t, "", "c")
	if info := h.m.pf.list()[0]; info.LocalPort != h.info.LocalPort || info.PodName != "c" {
		t.Fatal(info)
	}
	h.m.pf.stopForContext("ctx")
	if len(h.m.pf.list()) != 0 {
		t.Fatal("forward survived disconnect")
	}
	if err := h.m.NextPortForwardPod(h.info.ID); err == nil {
		t.Fatal("switched a stopped forward")
	}
}
