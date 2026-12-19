package kube

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ForwardTargetInfo struct {
	Name  string `json:"name"`
	Port  uint16 `json:"port"`
	Count int    `json:"count"`
	Error string `json:"error"`
}

const (
	forwardSingle     = "single"
	forwardConnection = "connection"
	forwardPage       = "page"
)

type serviceForward struct {
	ctx     context.Context
	mode    string
	resolve func() ([]forwardTarget, error)
	build   func(forwardTarget) tunnelBuilder
	notify  func()

	refreshMu     sync.Mutex
	mu            sync.Mutex
	targets       []forwardTarget
	tunnels       map[forwardTarget]*podTunnel
	stats         map[forwardTarget]ForwardTargetInfo
	current       forwardTarget
	visitID       uint64
	redirect      string
	redirectUntil time.Time
	advance       bool
	problem       string
	syncing       bool
	notifyPending bool
	// A manual switch closes existing sockets without releasing the listening port.
	clients    context.Context
	disconnect context.CancelFunc
}

func (m *ClientManager) StartServicePortForward(contextName, namespace, name string, localPort, servicePort uint16, mode, protocol string) (PortForwardInfo, error) {
	if mode != forwardSingle && mode != forwardConnection && mode != forwardPage {
		return PortForwardInfo{}, errors.New("unknown routing mode")
	}
	if protocol != "tcp" && protocol != "http" && protocol != "https" {
		return PortForwardInfo{}, errors.New("unknown application protocol")
	}
	if mode == forwardPage && protocol != "http" {
		return PortForwardInfo{}, errors.New("page rotation requires plain HTTP")
	}
	resolve := func() ([]forwardTarget, error) {
		ports, err := m.forwardPorts(contextName, namespace, name)
		if err != nil {
			return nil, err
		}
		for _, p := range ports {
			if p.Port != int32(servicePort) {
				continue
			}
			if p.TLSRequired && protocol != "https" {
				return nil, errors.New("this Service declares TLS and requires HTTPS")
			}
			if len(p.targets) == 0 {
				return nil, fmt.Errorf("no ready Pod matches target port %s", p.Target)
			}
			return p.targets, nil
		}
		return nil, fmt.Errorf("Service does not expose TCP port %d", servicePort)
	}
	build := func(target forwardTarget) tunnelBuilder {
		return func(ctx context.Context, ready chan struct{}, fail context.CancelCauseFunc) (portForwarder, error) {
			cs, err := m.Clientset(contextName)
			if err != nil {
				return nil, err
			}
			cfg, err := m.restConfig(contextName)
			if err != nil {
				return nil, err
			}
			dialer, err := newPortForwardDialer(ctx, cs, cfg, namespace, target.name)
			if err != nil {
				return nil, err
			}
			return newTunnelForwarder(ctx, dialer, target.port, ready, fail)
		}
	}
	info := PortForwardInfo{Context: contextName, Namespace: namespace, ServiceName: name, LocalPort: localPort, RemotePort: servicePort, Mode: mode, Protocol: protocol}
	return m.pf.startService(info, resolve, build)
}

func (mgr *pfManager) startService(info PortForwardInfo, resolve func() ([]forwardTarget, error), build func(forwardTarget) tunnelBuilder) (PortForwardInfo, error) {
	ctx, cancel := context.WithCancel(context.Background())
	clients, disconnect := context.WithCancel(ctx)
	route := &serviceForward{
		ctx: ctx, mode: info.Mode, resolve: resolve, build: build, notify: mgr.notify,
		tunnels: make(map[forwardTarget]*podTunnel), stats: make(map[forwardTarget]ForwardTargetInfo),
		clients: clients, disconnect: disconnect,
	}
	info.ID = fmt.Sprintf("pf-%d", atomic.AddUint64(&mgr.counter, 1))
	context.AfterFunc(ctx, func() {
		route.mu.Lock()
		defer route.mu.Unlock()
		for target := range route.tunnels {
			route.removeLocked(target)
		}
	})
	info.Status = "starting"
	sess := &pfSession{info: info, service: route, cancel: cancel}
	mgr.mu.Lock()
	mgr.sessions[info.ID] = sess
	mgr.mu.Unlock()
	started := false
	defer func() {
		if !started {
			mgr.stop(info.ID)
		}
	}()

	route.refresh()
	// Verify RBAC and the transport before reporting success. Other tunnels open on demand.
	first, err := route.pick(clients, false, "")
	if err != nil {
		return PortForwardInfo{}, err
	}
	defer first.release()
	if _, _, err = first.tunnel.address(); err != nil {
		return PortForwardInfo{}, err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", info.LocalPort))
	if err != nil {
		return PortForwardInfo{}, err
	}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	info.LocalPort = uint16(listener.Addr().(*net.TCPAddr).Port)
	info.Status = "ready"
	mgr.mu.Lock()
	if mgr.sessions[info.ID] != sess {
		mgr.mu.Unlock()
		return PortForwardInfo{}, context.Canceled
	}
	sess.info = info
	mgr.mu.Unlock()
	started = true
	go func() {
		err := route.serve(listener)
		if ctx.Err() != nil {
			return
		}
		cancel()
		mgr.mu.Lock()
		sess.info.Status = "error"
		sess.info.Error = fmt.Sprintf("local listener stopped: %v", err)
		mgr.mu.Unlock()
		mgr.notify()
	}()
	mgr.notify()
	return route.snapshot(info), nil
}

// Pod projections omit labels, so a namespace is the narrowest safe filter
// for a selector change. A Service change can be matched by name as well.
func (info PortForwardInfo) affectedBy(kind string, delta *KindDelta) bool {
	if delta == nil || delta.Reset {
		return true
	}
	for _, obj := range delta.Upserts {
		switch row := obj.(type) {
		case PodInfo:
			if row.Namespace == info.Namespace {
				return true
			}
		case ServiceInfo:
			if row.Namespace == info.Namespace && row.Name == info.ServiceName {
				return true
			}
		default:
			return true
		}
	}
	for _, key := range delta.Removed {
		ns, name, _ := strings.Cut(key, "/")
		if ns == info.Namespace && (kind == "Pod" || name == info.ServiceName) {
			return true
		}
	}
	return false
}

func (mgr *pfManager) refreshServices(contextName, kind string, delta *KindDelta) {
	mgr.mu.Lock()
	var routes []*serviceForward
	for _, s := range mgr.sessions {
		if s.service != nil && s.info.Context == contextName && s.info.affectedBy(kind, delta) {
			routes = append(routes, s.service)
		}
	}
	mgr.mu.Unlock()
	for _, r := range routes {
		if r.refresh() {
			mgr.notify()
		}
	}
}

// Informer updates can race credential refreshes. Never publish an older snapshot last.
func (r *serviceForward) refresh() bool {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	targets, err := r.resolve()
	problem := ""
	if err != nil {
		problem = err.Error()
		targets = nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.syncing = errors.Is(err, errForwardSync)
	if r.syncing {
		// Keep established connections alive while the replacement cache fills.
		targets = r.targets
	}
	if err == nil && r.mode == forwardSingle && len(targets) > 0 && r.current.name != "" && !slices.Contains(targets, r.current) {
		problem = "Selected Pod is unavailable. Switch to the next ready Pod."
	}
	if slices.Equal(r.targets, targets) && r.problem == problem {
		return false
	}
	r.targets = targets
	r.problem = problem
	for target := range r.stats {
		if !slices.Contains(targets, target) {
			delete(r.stats, target)
		}
	}
	for target, t := range r.tunnels {
		if !slices.Contains(targets, target) && t.users == 0 {
			r.removeLocked(target)
		}
	}
	if len(targets) > 0 {
		if r.current.name == "" {
			r.current = targets[0]
		}
		if r.mode != forwardSingle && !slices.Contains(targets, r.current) {
			r.selectLocked(r.nextLocked())
		}
	}
	return true
}

func (r *serviceForward) nextLocked() forwardTarget {
	for _, target := range r.targets {
		if target.name > r.current.name {
			return target
		}
	}
	if len(r.targets) > 0 {
		return r.targets[0]
	}
	return forwardTarget{}
}

func (r *serviceForward) snapshot(info PortForwardInfo) PortForwardInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	info.ReadyPods = len(r.targets)
	info.Targets = make([]ForwardTargetInfo, 0, len(r.targets))
	for _, target := range r.targets {
		row := r.stats[target]
		row.Name, row.Port = target.name, target.port
		if row.Error != "" && info.Status == "ready" {
			info.Status = "degraded"
			info.Error = fmt.Sprintf("Could not connect to %s. The next attempt will retry.", target.name)
		}
		info.Targets = append(info.Targets, row)
	}
	info.PodName = r.current.name
	info.TargetPort = r.current.port
	if next := r.nextLocked(); next != r.current && !r.syncing {
		info.NextPod = next.name
	}
	if r.problem != "" && info.Status != "error" {
		info.Status = "waiting"
		info.Error = r.problem
	}
	return info
}

func (r *serviceForward) selectLocked(next forwardTarget) {
	r.current = next
	r.advance = false
	r.redirect = ""
	r.visitID++
}

func (r *serviceForward) removeLocked(target forwardTarget) {
	if t := r.tunnels[target]; t != nil {
		if t.idle != nil {
			t.idle.Stop()
		}
		t.cancel()
		delete(r.tunnels, target)
	}
}

type forwardVisit struct {
	route   *serviceForward
	tunnel  *podTunnel
	target  forwardTarget
	clients context.Context
	id      uint64
	count   bool
}

// A socket accepted before a manual switch must never advance the new rotation.
func (r *serviceForward) pick(clients context.Context, visit bool, document string) (*forwardVisit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if clients.Err() != nil || clients != r.clients {
		return nil, context.Canceled
	}
	if r.problem != "" {
		return nil, errors.New(r.problem)
	}
	if len(r.targets) == 0 {
		return nil, errors.New("no eligible Pod")
	}
	if document != "" {
		// A redirect is another document request in the same navigation.
		visit = document != r.redirect || time.Now().After(r.redirectUntil)
		r.redirect = ""
	}
	if visit {
		r.visitID++
		if r.mode != forwardSingle && r.advance {
			r.current = r.nextLocked()
		}
		r.advance = true
	}
	target := r.current
	t := r.tunnels[target]
	if t == nil {
		ctx, cancel := context.WithCancel(r.ctx)
		t = &podTunnel{ctx: ctx, cancel: cancel, build: r.build(target)}
		r.tunnels[target] = t
	}
	if t.idle != nil {
		t.idle.Stop()
		t.idle = nil
	}
	t.users++
	return &forwardVisit{route: r, tunnel: t, target: target, clients: clients, id: r.visitID, count: visit || document != ""}, nil
}

const tunnelIdleTimeout = time.Minute

func (v *forwardVisit) release() {
	r, t := v.route, v.tunnel
	r.mu.Lock()
	defer r.mu.Unlock()
	t.users--
	if t.users > 0 || r.tunnels[v.target] != t {
		return
	}
	if r.ctx.Err() != nil || !slices.Contains(r.targets, v.target) {
		r.removeLocked(v.target)
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(tunnelIdleTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if t.idle == timer && r.tunnels[v.target] == t {
			r.removeLocked(v.target)
		}
	})
	t.idle = timer
}

// Only count established TCP connections or HTTP responses from the Pod.
// Browser assets share a tunnel but must not mask a failed navigation.
func (v *forwardVisit) report(failed bool) {
	r := v.route
	r.mu.Lock()
	defer r.mu.Unlock()
	if v.clients.Err() != nil || !slices.Contains(r.targets, v.target) {
		return
	}
	row := r.stats[v.target]
	if failed {
		row.Error = "Connection failed"
	} else {
		if v.count {
			row.Count++
		}
		if v.count || v.id == 0 {
			row.Error = ""
		}
	}
	if row == r.stats[v.target] {
		return
	}
	r.stats[v.target] = row
	if !r.notifyPending {
		r.notifyPending = true
		time.AfterFunc(100*time.Millisecond, func() {
			r.mu.Lock()
			r.notifyPending = false
			r.mu.Unlock()
			if r.ctx.Err() == nil {
				r.notify()
			}
		})
	}
}

func (m *ClientManager) NextPortForwardPod(id string) error {
	m.pf.mu.Lock()
	sess := m.pf.sessions[id]
	m.pf.mu.Unlock()
	if sess == nil || sess.service == nil {
		return errors.New("service forward is no longer active")
	}
	r := sess.service
	r.mu.Lock()
	next := r.nextLocked()
	if next.name == "" || next == r.current || r.ctx.Err() != nil || r.syncing {
		r.mu.Unlock()
		return errors.New("no other ready Pod")
	}
	if r.mode == forwardSingle {
		r.removeLocked(r.current)
		if row, ok := r.stats[r.current]; ok {
			row.Error = ""
			r.stats[r.current] = row
		}
	}
	r.selectLocked(next)
	r.problem = ""
	r.disconnect()
	r.clients, r.disconnect = context.WithCancel(r.ctx)
	r.mu.Unlock()
	r.notify()
	return nil
}
