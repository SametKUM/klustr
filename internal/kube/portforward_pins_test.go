package kube

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/portforward"
)

func ownedPod(name, kind, owner string, labels map[string]string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "apps", Name: name, UID: types.UID(name), Labels: labels}}
	if kind != "" {
		controller := true
		p.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: owner, Controller: &controller}}
	}
	p.Status.Phase = corev1.PodRunning
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return p
}

func pinTestManager(t *testing.T, pods ...*corev1.Pod) *ClientManager {
	t.Helper()
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "apps"}}
	m := serviceTestManager(t, svc, pods...)
	m.watchLocks = map[string]*sync.Mutex{}
	m.pf.usePins(filepath.Join(t.TempDir(), "klustr", "port-forwards.json"))
	t.Cleanup(m.pf.stopAll)
	return m
}

func onlyForward(t *testing.T, m *ClientManager) PortForwardInfo {
	t.Helper()
	list := m.pf.list()
	if len(list) != 1 {
		t.Fatalf("want one forward, got %+v", list)
	}
	return list[0]
}

func TestForwardOwner(t *testing.T) {
	for _, tc := range []struct {
		pod  *corev1.Pod
		want string
	}{
		{ownedPod("web-7d9f-x", "ReplicaSet", "web-7d9f", map[string]string{"pod-template-hash": "7d9f"}), "Deployment/web"},
		{ownedPod("web-7d9f-x", "ReplicaSet", "web-7d9f", map[string]string{"rollouts-pod-template-hash": "7d9f"}), "Rollout/web"},
		{ownedPod("solo-x", "ReplicaSet", "solo", nil), "ReplicaSet/solo"},
		{ownedPod("agent-x", "DaemonSet", "agent", nil), "DaemonSet/agent"},
		{ownedPod("db-0", "StatefulSet", "db", nil), "Pod/db-0"},
		{ownedPod("debug", "", "", nil), "Pod/debug"},
	} {
		if kind, name := forwardOwner(tc.pod); kind+"/"+name != tc.want {
			t.Errorf("%s: got %s/%s, want %s", tc.pod.Name, kind, name, tc.want)
		}
	}
}

func TestOwnedForwardTargets(t *testing.T) {
	hash := func(h string) map[string]string { return map[string]string{"pod-template-hash": h} }
	unready := ownedPod("web-new-b", "ReplicaSet", "web-new", hash("new"))
	unready.Status.Conditions[0].Status = corev1.ConditionFalse
	leaving := ownedPod("web-old-a", "ReplicaSet", "web-old", hash("old"))
	now := metav1.Now()
	leaving.DeletionTimestamp = &now
	db := ownedPod("db-0", "StatefulSet", "db", nil)
	db.Status.Conditions[0].Status = corev1.ConditionFalse
	m := pinTestManager(t, unready, leaving, db,
		ownedPod("web-new-a", "ReplicaSet", "web-new", hash("new")),
		ownedPod("web-api-x-a", "ReplicaSet", "web-api-x", hash("x")),
		ownedPod("db-1", "StatefulSet", "db", nil))

	for _, tc := range []struct{ kind, name, want string }{
		{"Deployment", "web", "web-new-a"},
		{"Pod", "db-0", "db-0"},
	} {
		got, err := m.ownedForwardTargets("ctx", "apps", tc.kind, tc.name, 8080)
		if err != nil || len(got) != 1 || got[0].name != tc.want || got[0].port != 8080 {
			t.Errorf("%s/%s: got %+v %v, want %s", tc.kind, tc.name, got, err, tc.want)
		}
	}
	if _, err := m.ownedForwardTargets("ctx", "apps", "Deployment", "gone", 80); err == nil || err.Error() != "no ready Pod for deployment/gone" {
		t.Errorf("missing workload: %v", err)
	}

	for name, want := range map[string]bool{"web-new-b": true, "web-old-a": false, "missing": false} {
		if got := m.podAlive("ctx", "apps", forwardTarget{name: name, uid: types.UID(name)}); got != want {
			t.Errorf("podAlive(%s) = %v", name, got)
		}
	}
	if m.podAlive("ctx", "apps", forwardTarget{name: "db-0", uid: "previous"}) {
		t.Error("a recreated Pod counts as the old one")
	}
	if !m.podAlive("disconnected", "apps", forwardTarget{name: "db-0"}) {
		t.Error("an unknown Pod counts as gone")
	}
}

func TestPinServiceForward(t *testing.T) {
	h := startServiceHarness(t, forwardSingle, false)
	path := filepath.Join(t.TempDir(), "klustr", "port-forwards.json")
	h.m.pf.usePins(path)
	info, err := h.m.PinPortForward(h.info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Pinned || info.LocalPort != h.info.LocalPort || info.Status != "ready" {
		t.Fatalf("unexpected pin: %+v", info)
	}
	h.check(t, "", "a")
	if again, err := h.m.PinPortForward(info.ID); err != nil || again.ID != info.ID {
		t.Fatalf("pinning twice: %+v %v", again, err)
	}
	onlyForward(t, h.m)

	// A restarted app reads the same definition back.
	restarted := newPFManager()
	restarted.usePins(path)
	t.Cleanup(restarted.stopAll)
	stored := restarted.list()
	if len(stored) != 1 || stored[0].Status != "stopped" || !stored[0].Pinned || stored[0].ServiceName != "web" ||
		stored[0].LocalPort != h.info.LocalPort || stored[0].Mode != forwardSingle || stored[0].Targets == nil {
		t.Fatalf("stored pin: %+v", stored)
	}

	h.m.pf.stopForContext("ctx")
	if got := onlyForward(t, h.m); got.Status != "stopped" || got.ID != info.ID {
		t.Fatalf("disconnect dropped the pin: %+v", got)
	}

	// It resumes without a ready Pod and picks one up later.
	pin, _ := h.m.pf.pin(info.ID)
	pods := h.targets
	h.targets = nil
	h.m.pf.resume(pin, h.source, "")
	if got := onlyForward(t, h.m); got.Status != "waiting" || got.LocalPort != h.info.LocalPort {
		t.Fatalf("resumed: %+v", got)
	}
	h.targets = pods
	h.m.pf.refreshServices("ctx", "", nil)
	h.client.CloseIdleConnections()
	h.check(t, "", "a")

	if err := h.m.UnpinPortForward(info.ID); err != nil {
		t.Fatal(err)
	}
	if got := onlyForward(t, h.m); got.Pinned || got.Status != "ready" {
		t.Fatalf("unpin stopped the forward: %+v", got)
	}
	h.m.StopPortForward(info.ID)
	if got := h.m.pf.list(); len(got) != 0 {
		t.Fatalf("unpinned forward is still listed: %+v", got)
	}
}

// listeningForwarder holds a real local port until its session ends, like the
// client-go forwarder does.
func listeningForwarder(t *testing.T, port *uint16) func(context.Context, chan struct{}) (portForwarder, error) {
	return func(ctx context.Context, ready chan struct{}) (portForwarder, error) {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		*port = uint16(l.Addr().(*net.TCPAddr).Port)
		return &fakePortForwarder{
			run: func() error { close(ready); <-ctx.Done(); return l.Close() },
			ports: func() ([]portforward.ForwardedPort, error) {
				return []portforward.ForwardedPort{{Local: *port, Remote: 8080}}, nil
			},
		}, nil
	}
}

func TestPinPodForwardFollowsWorkload(t *testing.T) {
	labels := map[string]string{"pod-template-hash": "7d9f"}
	m := pinTestManager(t,
		ownedPod("web-7d9f-a", "ReplicaSet", "web-7d9f", labels),
		ownedPod("web-7d9f-b", "ReplicaSet", "web-7d9f", labels))
	var port uint16
	direct, err := m.pf.start("ctx", "apps", "web-7d9f-b", listeningForwarder(t, &port))
	if err != nil {
		t.Fatal(err)
	}
	info, err := m.PinPortForward(direct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.WorkloadKind != "Deployment" || info.WorkloadName != "web" || info.PodName != "web-7d9f-b" ||
		info.LocalPort != port || info.RemotePort != 8080 || info.Status != "ready" || info.ReadyPods != 2 {
		t.Fatalf("unexpected pin: %+v", info)
	}
	if got := onlyForward(t, m); got.ID != info.ID {
		t.Fatalf("direct forward survived: %+v", got)
	}
}

func TestPinRetriesTakenPort(t *testing.T) {
	m := pinTestManager(t, ownedPod("db-0", "StatefulSet", "db", nil))
	taken, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := uint16(taken.Addr().(*net.TCPAddr).Port)
	pin, err := m.pf.addPin(pinnedForward{Context: "ctx", Namespace: "apps", Kind: "Pod", Name: "db-0", LocalPort: port, RemotePort: 5432, Mode: forwardSingle})
	if err != nil {
		t.Fatal(err)
	}
	m.resumePins("other")
	if got := onlyForward(t, m); got.Status != "stopped" {
		t.Fatalf("another context started the pin: %+v", got)
	}
	m.resumePins("ctx")
	if got := onlyForward(t, m); got.Status != "error" || got.Error == "" || got.LocalPort != port || !got.Pinned {
		t.Fatalf("taken port: %+v", got)
	}
	taken.Close()
	if err := m.StartPinnedForward(pin.ID); err != nil {
		t.Fatal(err)
	}
	if got := onlyForward(t, m); got.Status != "ready" || got.PodName != "db-0" || got.LocalPort != port {
		t.Fatalf("retry: %+v", got)
	}
	m.pf.stopForContext("ctx")
	delete(m.watchers, "ctx")
	if err := m.StartPinnedForward(pin.ID); err == nil || !strings.Contains(err.Error(), "connect to") {
		t.Fatalf("started without a watcher: %v", err)
	}
}

func TestPinsKeepUnreadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "port-forwards.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := newPFManager()
	mgr.usePins(path)
	if _, err := mgr.addPin(pinnedForward{Name: "web"}); err == nil {
		t.Fatal("overwrote a file it could not read")
	}
	if data, _ := os.ReadFile(path); string(data) != "{broken" {
		t.Fatalf("file changed: %s", data)
	}
	if _, err := newPFManager().addPin(pinnedForward{Name: "web"}); err == nil {
		t.Fatal("reported a pin it could not store")
	}
}

func TestPinsMergeOtherWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "port-forwards.json")
	first, second := newPFManager(), newPFManager()
	first.usePins(path)
	second.usePins(path)
	for i, mgr := range []*pfManager{first, second} {
		if _, err := mgr.addPin(pinnedForward{Context: "ctx", Name: "web", LocalPort: uint16(8080 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := loadPinnedForwards(path)
	if err != nil || len(stored) != 2 {
		t.Fatalf("second window dropped a pin: %+v %v", stored, err)
	}
}
