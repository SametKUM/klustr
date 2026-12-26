package kube

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pfconstants "k8s.io/apimachinery/pkg/util/portforward"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	clientspdy "k8s.io/client-go/transport/spdy"
	clientwebsocket "k8s.io/client-go/transport/websocket"
	"k8s.io/streaming/pkg/httpstream"
	httpstreamspdy "k8s.io/streaming/pkg/httpstream/spdy"
)

const pfReadyTimeout = 10 * time.Second

type PortForwardInfo struct {
	ID          string `json:"id"`
	Context     string `json:"context"`
	Namespace   string `json:"namespace"`
	PodName     string `json:"podName"`
	LocalPort   uint16 `json:"localPort"`
	RemotePort  uint16 `json:"remotePort"`
	Status      string `json:"status"`
	Error       string `json:"error"`
	ServiceName string `json:"serviceName"`
	// WorkloadKind and WorkloadName are what a pinned Pod forward follows.
	WorkloadKind string              `json:"workloadKind"`
	WorkloadName string              `json:"workloadName"`
	Mode         string              `json:"mode"`
	Protocol     string              `json:"protocol"`
	ReadyPods    int                 `json:"readyPods"`
	NextPod      string              `json:"nextPod"`
	TargetPort   uint16              `json:"targetPort"`
	Targets      []ForwardTargetInfo `json:"targets"`
	Pinned       bool                `json:"pinned"`
}

type pfChangeFunc func()

type pfSession struct {
	info    PortForwardInfo
	cancel  context.CancelFunc
	service *serviceForward
	// done closes once a direct Pod forward has released its local port.
	done chan struct{}
	// listener is a route's local port, written under pfManager.mu while the
	// session is registered.
	listener net.Listener
}

// close also releases a route's port right away, so the forward can start
// again on it without racing the cancellation.
func (s *pfSession) close() {
	s.cancel()
	if s.listener != nil {
		_ = s.listener.Close()
	}
}

type portForwarder interface {
	ForwardPorts() error
	GetPorts() ([]portforward.ForwardedPort, error)
}

type pfDialer func(...string) (httpstream.Connection, string, error)

func (d pfDialer) Dial(protocols ...string) (httpstream.Connection, string, error) {
	return d(protocols...)
}

type pfManager struct {
	mu       sync.Mutex
	sessions map[string]*pfSession
	counter  uint64
	onChange pfChangeFunc
	pins     []pinnedForward
	pinPath  string
	// pinMu serializes edits of the pin file; mu only guards the fields.
	pinMu sync.Mutex
}

func newPFManager() *pfManager {
	return &pfManager{sessions: make(map[string]*pfSession)}
}

func (mgr *pfManager) setOnChange(cb pfChangeFunc) {
	mgr.mu.Lock()
	mgr.onChange = cb
	mgr.mu.Unlock()
}

func (mgr *pfManager) notify() {
	mgr.mu.Lock()
	cb := mgr.onChange
	mgr.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func newPortForwarder(
	ctx context.Context,
	cs *kubernetes.Clientset,
	restCfg *rest.Config,
	namespace, podName string,
	localPort, remotePort uint16,
	readyCh chan struct{},
) (portForwarder, error) {
	dialer, err := newPortForwardDialer(ctx, cs, restCfg, namespace, podName)
	if err != nil {
		return nil, err
	}
	ports := []string{fmt.Sprintf("%d:%d", localPort, remotePort)}
	return portforward.NewOnAddressesForStreamingWithContext(ctx, dialer, []string{"localhost"}, ports, readyCh, io.Discard, io.Discard)
}

func newPortForwardDialer(ctx context.Context, cs *kubernetes.Clientset, restCfg *rest.Config, namespace, podName string) (httpstream.Dialer, error) {
	transport, upgrader, err := newStreamingSPDYTransport(ctx, restCfg)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: transport}
	url := cs.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(namespace).
		Name(podName).
		SubResource("portforward").
		URL()
	spdyDialer := pfDialer(func(protocols ...string) (httpstream.Connection, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url.String(), nil)
		if err != nil {
			return nil, "", err
		}
		return clientspdy.NegotiateStreaming(upgrader, client, req, protocols...)
	})
	websocketDialer, err := newPFWebSocketDialer(ctx, restCfg, url)
	if err != nil {
		return nil, err
	}
	return portforward.NewFallbackDialerForStreaming(websocketDialer, spdyDialer, func(err error) bool {
		return ctx.Err() == nil && shouldFallbackStreaming(err)
	}), nil
}

func newPFWebSocketDialer(ctx context.Context, cfg *rest.Config, endpoint *url.URL) (httpstream.Dialer, error) {
	transport, holder, err := clientwebsocket.RoundTripperFor(streamingWebSocketConfig(ctx, cfg))
	if err != nil {
		return nil, err
	}
	return pfDialer(func(protocols ...string) (httpstream.Connection, string, error) {
		// The upstream tunneling dialer creates a background-context request.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, "", err
		}
		tunneled := make([]string, len(protocols))
		for i, protocol := range protocols {
			tunneled[i] = pfconstants.WebsocketsSPDYTunnelingPrefix + protocol
		}
		conn, err := clientwebsocket.Negotiate(transport, holder, req, tunneled...)
		if err != nil {
			return nil, "", err
		}
		stream, err := httpstreamspdy.NewClientConnectionWithPings(portforward.NewTunnelingConnection("client", conn), portforward.PingPeriod)
		if err != nil {
			_ = conn.Close()
			return nil, "", err
		}
		return stream, strings.TrimPrefix(conn.Subprotocol(), pfconstants.WebsocketsSPDYTunnelingPrefix), nil
	}), nil
}

func (mgr *pfManager) start(
	contextName, namespace, podName string,
	build func(context.Context, chan struct{}) (portForwarder, error),
) (PortForwardInfo, error) {
	ctx, cancel := context.WithCancel(context.Background())
	id := fmt.Sprintf("pf-%d", atomic.AddUint64(&mgr.counter, 1))
	sess := &pfSession{
		info:   PortForwardInfo{ID: id, Context: contextName, Namespace: namespace, PodName: podName, Status: "starting", Targets: []ForwardTargetInfo{}},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	mgr.mu.Lock()
	mgr.sessions[id] = sess
	mgr.mu.Unlock()
	started := false
	defer func() {
		if !started {
			mgr.stop(id)
		}
	}()

	port, resultCh, err := runPortForward(ctx, build)
	if err != nil {
		return PortForwardInfo{}, err
	}
	info := PortForwardInfo{
		ID:         id,
		Context:    contextName,
		Namespace:  namespace,
		PodName:    podName,
		LocalPort:  port.Local,
		RemotePort: port.Remote,
		Status:     "ready",
		Targets:    []ForwardTargetInfo{},
	}
	mgr.mu.Lock()
	if mgr.sessions[id] != sess {
		mgr.mu.Unlock()
		return PortForwardInfo{}, context.Canceled
	}
	sess.info = info
	mgr.mu.Unlock()
	started = true
	mgr.notify()

	go func() {
		defer cancel()
		err := <-resultCh
		close(sess.done)
		mgr.mu.Lock()
		s, ok := mgr.sessions[id]
		if ok {
			if err != nil {
				// Keep the errored session listed until the user dismisses
				// it via stop() — deleting here would make the forward
				// vanish with no explanation of why it died.
				s.info.Status = "error"
				s.info.Error = err.Error()
			} else {
				s.info.Status = "closed"
				delete(mgr.sessions, id)
			}
		}
		mgr.mu.Unlock()
		mgr.notify()
	}()

	return info, nil
}

type buildForwarder func(context.Context, chan struct{}) (portForwarder, error)

func runPortForward(ctx context.Context, build buildForwarder) (portforward.ForwardedPort, <-chan error, error) {
	readyCh := make(chan struct{})
	forwarder, err := build(ctx, readyCh)
	if err != nil {
		return portforward.ForwardedPort{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return portforward.ForwardedPort{}, nil, err
	}
	resultCh := make(chan error, 1)

	go func() {
		resultCh <- forwarder.ForwardPorts()
	}()

	select {
	case <-ctx.Done():
		return portforward.ForwardedPort{}, nil, ctx.Err()
	case <-readyCh:
	case err := <-resultCh:
		if err == nil {
			err = errors.New("port-forward terminated before ready")
		}
		return portforward.ForwardedPort{}, nil, err
	case <-time.After(pfReadyTimeout):
		return portforward.ForwardedPort{}, nil, fmt.Errorf("timed out waiting for port-forward to become ready")
	}

	actualPorts, err := forwarder.GetPorts()
	if err != nil || len(actualPorts) == 0 {
		if err == nil {
			err = errors.New("no ports reported by forwarder")
		}
		return portforward.ForwardedPort{}, nil, err
	}

	return actualPorts[0], resultCh, nil
}

func (mgr *pfManager) stop(id string) {
	mgr.mu.Lock()
	sess, ok := mgr.sessions[id]
	// Remove and notify synchronously for every stop, not just dismissing an
	// errored one. Otherwise a healthy stop only updated the UI when the monitor
	// goroutine woke as ForwardPorts returned, which can lag on a wedged SPDY
	// connection. The monitor's ok-check no-ops on the already-removed id, and
	// an errored session's monitor has already exited.
	if ok {
		delete(mgr.sessions, id)
	}
	mgr.mu.Unlock()
	if !ok {
		return
	}
	sess.close()
	mgr.notify()
}

func (mgr *pfManager) list() []PortForwardInfo {
	mgr.mu.Lock()
	out := make([]PortForwardInfo, 0, len(mgr.sessions)+len(mgr.pins))
	pinned := make(map[string]bool, len(mgr.pins))
	for _, pin := range mgr.pins {
		pinned[pin.ID] = true
		if mgr.sessions[pin.ID] == nil {
			info := pin.info()
			info.Pinned = true
			out = append(out, info)
		}
	}
	for id, s := range mgr.sessions {
		if s.info.Status == "starting" && !pinned[id] {
			continue
		}
		info := s.info
		if s.service != nil {
			info = s.service.snapshot(info)
		}
		info.Pinned = pinned[id]
		out = append(out, info)
	}
	mgr.mu.Unlock()
	// Pinning a forward changes its ID, so order by what the user sees.
	slices.SortFunc(out, func(a, b PortForwardInfo) int {
		return cmp.Or(cmp.Compare(a.LocalPort, b.LocalPort), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func (mgr *pfManager) get(id string) (PortForwardInfo, error) {
	for _, info := range mgr.list() {
		if info.ID != id {
			continue
		}
		if info.Status == "error" {
			return PortForwardInfo{}, errors.New(info.Error)
		}
		return info, nil
	}
	return PortForwardInfo{}, context.Canceled
}

// stopForContext closes every port-forward of the given context, so a
// disconnect releases its local listeners, and notifies the frontend. Each
// session's monitor goroutine then finds its id gone and does nothing.
func (mgr *pfManager) stopForContext(contextName string) {
	mgr.mu.Lock()
	closing := make([]*pfSession, 0)
	for id, s := range mgr.sessions {
		if s.info.Context == contextName {
			closing = append(closing, s)
			delete(mgr.sessions, id)
		}
	}
	mgr.mu.Unlock()
	if len(closing) == 0 {
		return
	}
	for _, s := range closing {
		s.close()
	}
	mgr.notify()
}

// stopAll closes every active port-forward. Called from
// ClientManager.Shutdown so the local listeners are released cleanly on
// app quit instead of being killed mid-connection.
func (mgr *pfManager) stopAll() {
	mgr.mu.Lock()
	sessions := make([]*pfSession, 0, len(mgr.sessions))
	for _, s := range mgr.sessions {
		sessions = append(sessions, s)
	}
	mgr.sessions = make(map[string]*pfSession)
	mgr.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}
