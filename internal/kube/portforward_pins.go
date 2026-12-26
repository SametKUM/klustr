package kube

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// pinnedForward is a forward the user asked to keep. It names what to reach
// rather than the Pod behind it, so it outlives rollouts and app restarts.
type pinnedForward struct {
	ID         string `json:"id"`
	Context    string `json:"context"`
	Namespace  string `json:"namespace"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	LocalPort  uint16 `json:"localPort"`
	RemotePort uint16 `json:"remotePort"`
	Mode       string `json:"mode"`
	Protocol   string `json:"protocol"`
}

func (p pinnedForward) info() PortForwardInfo {
	info := PortForwardInfo{
		ID: p.ID, Context: p.Context, Namespace: p.Namespace,
		LocalPort: p.LocalPort, RemotePort: p.RemotePort, Mode: p.Mode, Protocol: p.Protocol,
		Status: "stopped", Targets: []ForwardTargetInfo{},
	}
	if p.Kind == "Service" {
		info.ServiceName = p.Name
	} else {
		info.WorkloadKind, info.WorkloadName = p.Kind, p.Name
	}
	return info
}

func pinFrom(info PortForwardInfo) pinnedForward {
	pin := pinnedForward{
		Context: info.Context, Namespace: info.Namespace, Kind: "Service", Name: info.ServiceName,
		LocalPort: info.LocalPort, RemotePort: info.RemotePort, Mode: info.Mode, Protocol: info.Protocol,
	}
	if info.WorkloadKind != "" {
		pin.Kind, pin.Name = info.WorkloadKind, info.WorkloadName
	}
	return pin
}

func pinnedForwardsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "klustr", "port-forwards.json"), nil
}

func loadPinnedForwards(path string) ([]pinnedForward, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pins []pinnedForward
	if err := json.Unmarshal(data, &pins); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return pins, nil
}

// savePinnedForwards replaces the file in one step, so a crash mid-write
// cannot leave a half-written list behind.
func savePinnedForwards(path string, pins []pinnedForward) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(append([]pinnedForward{}, pins...), "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".port-forwards-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// usePins points the manager at its store. A file that cannot be read leaves
// the list empty; the next edit reports why instead of overwriting it.
func (mgr *pfManager) usePins(path string) {
	pins, _ := loadPinnedForwards(path)
	mgr.mu.Lock()
	mgr.pinPath, mgr.pins = path, pins
	mgr.mu.Unlock()
}

// editPins applies edit to the stored list, not the one in memory: a second
// Klustr window may have changed the file since.
func (mgr *pfManager) editPins(edit func([]pinnedForward) []pinnedForward) error {
	mgr.pinMu.Lock()
	defer mgr.pinMu.Unlock()
	mgr.mu.Lock()
	path := mgr.pinPath
	mgr.mu.Unlock()
	if path == "" {
		return errors.New("no config directory to save pinned port-forwards in")
	}
	pins, err := loadPinnedForwards(path)
	if err != nil {
		return err
	}
	pins = edit(pins)
	if err := savePinnedForwards(path, pins); err != nil {
		return err
	}
	mgr.mu.Lock()
	mgr.pins = pins
	mgr.mu.Unlock()
	return nil
}

// addPin stores the pin and returns it with its ID. Pinning the same forward
// again returns the existing entry.
func (mgr *pfManager) addPin(pin pinnedForward) (pinnedForward, error) {
	pin.ID = "pin-" + rand.Text()
	err := mgr.editPins(func(pins []pinnedForward) []pinnedForward {
		for _, p := range pins {
			same := pin
			same.ID = p.ID
			if p == same {
				pin = p
				return pins
			}
		}
		return append(pins, pin)
	})
	return pin, err
}

func (mgr *pfManager) pin(id string) (pinnedForward, bool) {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	i := slices.IndexFunc(mgr.pins, func(p pinnedForward) bool { return p.ID == id })
	if i < 0 {
		return pinnedForward{}, false
	}
	return mgr.pins[i], true
}

// adopt files a running session under its pin's ID, dropping a failed attempt
// that still holds it.
func (mgr *pfManager) adopt(sess *pfSession, pin pinnedForward) {
	mgr.mu.Lock()
	old := mgr.sessions[pin.ID]
	if mgr.sessions[sess.info.ID] == sess {
		delete(mgr.sessions, sess.info.ID)
		sess.info.ID = pin.ID
		mgr.sessions[pin.ID] = sess
	}
	mgr.mu.Unlock()
	if old != nil && old != sess {
		old.close()
	}
}

// resume starts a pinned forward without needing a ready Pod: the local port
// opens now and the route fills in as the informers report Pods. Tunnels open
// on the first connection, so resuming never triggers a credential prompt. A
// failure, such as a taken port, stays listed for the user to retry.
func (mgr *pfManager) resume(pin pinnedForward, source forwardSource, preferPod string) {
	sess := mgr.newRoute(pin.info(), source)
	mgr.mu.Lock()
	if old := mgr.sessions[pin.ID]; old != nil && old.info.Status != "error" {
		mgr.mu.Unlock()
		sess.close()
		return
	}
	mgr.sessions[pin.ID] = sess
	mgr.mu.Unlock()
	sess.service.refresh()
	sess.service.prefer(preferPod)
	if _, err := mgr.listen(sess); err != nil {
		mgr.fail(sess, err)
		return
	}
	mgr.notify()
}

// prefer keeps the Pod a forward was already using when it gets pinned.
func (r *serviceForward) prefer(pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, target := range r.targets {
		if target.name == pod {
			r.current = target
		}
	}
}

func (m *ClientManager) pinSource(pin pinnedForward) forwardSource {
	if pin.Kind == "Service" {
		return m.serviceSource(pin.Context, pin.Namespace, pin.Name, pin.RemotePort, pin.Protocol)
	}
	return m.podSource(pin.Context, pin.Namespace, func() ([]forwardTarget, error) {
		return m.ownedForwardTargets(pin.Context, pin.Namespace, pin.Kind, pin.Name, pin.RemotePort)
	})
}

// resumePins starts the context's pinned forwards after it connects. The caller
// holds the context's watch lock.
func (m *ClientManager) resumePins(contextName string) {
	m.pf.mu.Lock()
	pins := slices.Clone(m.pf.pins)
	m.pf.mu.Unlock()
	for _, pin := range pins {
		if pin.Context == contextName {
			m.pf.resume(pin, m.pinSource(pin), "")
		}
	}
}

// StartPinnedForward starts a pinned forward the user stopped, or retries one
// that failed.
func (m *ClientManager) StartPinnedForward(id string) error {
	pin, ok := m.pf.pin(id)
	if !ok {
		return errors.New("port-forward is no longer pinned")
	}
	// Under the watch lock a disconnect cannot slip in between the check and
	// the start, which would leave the port open for a detached context.
	l := m.watchLock(pin.Context)
	l.Lock()
	defer l.Unlock()
	if _, ok := m.watcher(pin.Context); !ok {
		return fmt.Errorf("connect to %q first", pin.Context)
	}
	m.pf.resume(pin, m.pinSource(pin), "")
	return nil
}

// PinPortForward keeps a running forward: it starts again whenever its context
// connects, until it is unpinned. A Pod forward moves to a route that follows
// the Pod's workload, on the same local port.
func (m *ClientManager) PinPortForward(id string) (PortForwardInfo, error) {
	m.pf.mu.Lock()
	sess := m.pf.sessions[id]
	var info PortForwardInfo
	if sess != nil {
		info = sess.info
	}
	m.pf.mu.Unlock()
	if sess == nil || info.Status != "ready" {
		return PortForwardInfo{}, errors.New("port-forward is no longer active")
	}

	if sess.service != nil {
		pin, err := m.pf.addPin(pinFrom(info))
		if err != nil {
			return PortForwardInfo{}, err
		}
		m.pf.adopt(sess, pin)
		m.pf.notify()
		return m.pf.get(pin.ID)
	}

	l := m.watchLock(info.Context)
	l.Lock()
	defer l.Unlock()
	pods, err := m.forwardPods(info.Context)
	if err != nil {
		return PortForwardInfo{}, err
	}
	pod, err := pods.Pods(info.Namespace).Get(info.PodName)
	if err != nil {
		return PortForwardInfo{}, err
	}
	info.WorkloadKind, info.WorkloadName = forwardOwner(pod)
	info.Mode = forwardSingle
	pin, err := m.pf.addPin(pinFrom(info))
	if err != nil {
		return PortForwardInfo{}, err
	}
	m.pf.stop(id)
	// The old listener closes on its own goroutine; the port is free after it.
	select {
	case <-sess.done:
	case <-time.After(pfReadyTimeout):
	}
	m.pf.resume(pin, m.pinSource(pin), info.PodName)
	return m.pf.get(pin.ID)
}

// UnpinPortForward forgets a pinned forward. One that is running keeps running
// until it is stopped or its context disconnects.
func (m *ClientManager) UnpinPortForward(id string) error {
	err := m.pf.editPins(func(pins []pinnedForward) []pinnedForward {
		return slices.DeleteFunc(pins, func(p pinnedForward) bool { return p.ID == id })
	})
	if err != nil {
		return err
	}
	m.pf.notify()
	return nil
}
