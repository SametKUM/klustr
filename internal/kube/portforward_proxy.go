package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Concurrent requests for a page share the same client-go tunnel. A dropped
// tunnel is reopened on the next request, without replaying any application data.
type podTunnel struct {
	// users and idle are guarded by serviceForward.mu.
	users   int
	idle    *time.Timer
	ctx     context.Context
	cancel  context.CancelFunc
	build   buildForwarder
	mu      sync.Mutex
	addr    string
	session context.Context
	stop    context.CancelCauseFunc
}

func (t *podTunnel) address() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ctx.Err(); err != nil {
		return "", err
	}
	if t.session != nil && t.session.Err() == nil {
		return t.addr, nil
	}
	ctx, cancel := context.WithCancelCause(t.ctx)
	port, done, err := runPortForward(ctx, t.build)
	if err != nil {
		cancel(err)
		return "", err
	}
	t.addr = fmt.Sprintf("127.0.0.1:%d", port.Local)
	t.session, t.stop = ctx, cancel
	go func() {
		cancel(<-done)
	}()
	return t.addr, nil
}

// Reopen a stale listener once, only before any application bytes are sent.
func (t *podTunnel) dial(ctx context.Context) (net.Conn, error) {
	dialer := net.Dialer{Timeout: pfReadyTimeout}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		addr, err := t.address()
		if err != nil {
			return nil, err
		}
		conn, err := dialer.DialContext(ctx, "tcp4", addr)
		if err == nil || ctx.Err() != nil || !errors.Is(err, syscall.ECONNREFUSED) {
			return conn, err
		}
		t.mu.Lock()
		if addr == t.addr {
			t.stop(err)
		}
		t.mu.Unlock()
		if attempt > 0 {
			return nil, err
		}
	}
}

type serviceListener struct {
	net.Listener
	route *serviceForward
}

type serviceConn struct {
	net.Conn
	clients context.Context
	stop    func() bool
}

func (c *serviceConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

func (l serviceListener) Accept() (net.Conn, error) {
	var c net.Conn
	var err error
	for delay := 5 * time.Millisecond; ; delay = min(delay*2, time.Second) {
		c, err = l.Listener.Accept()
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EMFILE) && !errors.Is(err, syscall.ENFILE) && !errors.Is(err, syscall.ECONNABORTED) && !errors.Is(err, syscall.EINTR) {
			return nil, err
		}
		select {
		case <-l.route.ctx.Done():
			return nil, l.route.ctx.Err()
		case <-time.After(delay):
		}
	}
	l.route.mu.Lock()
	ctx := l.route.clients
	l.route.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	return &serviceConn{Conn: c, clients: ctx, stop: stop}, nil
}

type clientsKey struct{}

func (r *serviceForward) serve(listener net.Listener) error {
	l := serviceListener{listener, r}
	if r.mode == forwardPage {
		server := &http.Server{
			Handler: r, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
			BaseContext: func(net.Listener) context.Context { return r.ctx },
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				return context.WithValue(ctx, clientsKey{}, c.(*serviceConn).clients)
			},
			ErrorLog: log.New(io.Discard, "", 0),
		}
		return server.Serve(l)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		visit, err := r.pick(c.(*serviceConn).clients, true, "")
		if err != nil {
			_ = c.Close()
			continue
		}
		go visit.relay(c)
	}
}

func (v *forwardVisit) relay(client net.Conn) {
	defer v.release()
	defer func() { _ = client.Close() }()
	upstream, err := v.tunnel.dial(v.clients)
	if err != nil {
		v.report(true)
		return
	}
	defer func() { _ = upstream.Close() }()
	stop := context.AfterFunc(v.clients, func() { _ = upstream.Close() })
	defer stop()
	v.report(false)
	go func() {
		_, err := io.Copy(upstream, client)
		if err == nil {
			if tcp, ok := upstream.(*net.TCPConn); ok {
				_ = tcp.CloseWrite()
				return
			}
		}
		_ = upstream.Close()
	}()
	_, _ = io.Copy(client, upstream)
}

// Fetch metadata distinguishes top-level navigations from the page's assets,
// fetches and iframes. The selected target is shared by all tabs on the port.
func (r *serviceForward) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodConnect || req.URL.IsAbs() {
		http.Error(w, "Expected a local HTTP request", http.StatusBadRequest)
		return
	}
	clients := req.Context().Value(clientsKey{}).(context.Context)
	var document string
	if req.Header.Get("Sec-Fetch-Dest") == "document" && req.Header.Get("Sec-Fetch-Mode") == "navigate" {
		document = req.Host + req.URL.RequestURI()
	}
	visit, err := r.pick(clients, false, document)
	if err != nil {
		http.Error(w, "No ready Pod for this Service port", http.StatusServiceUnavailable)
		return
	}
	defer visit.release()
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "http"
			p.Out.URL.Host = p.In.Host
			p.Out.Host = p.In.Host
		},
		// Only dial the selected tunnel, never the incoming Host or an environment proxy.
		Transport: &http.Transport{
			DisableKeepAlives: true, DisableCompression: true,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return visit.tunnel.dial(req.Context())
			},
		},
		ModifyResponse: func(resp *http.Response) error {
			if document != "" && visit.trackRedirect(req, resp) {
				return nil
			}
			visit.report(false)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, request *http.Request, _ error) {
			if request.Context().Err() == nil {
				visit.report(true)
				http.Error(w, "Could not connect to the selected Pod", http.StatusBadGateway)
			}
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	proxy.ServeHTTP(w, req)
}

// A browser follows Location with another document request, even on a fresh
// socket. Consume only the next matching same-origin hop of this navigation.
func (v *forwardVisit) trackRedirect(req *http.Request, resp *http.Response) bool {
	switch resp.StatusCode {
	case 301, 302, 303, 307, 308:
	default:
		return false
	}
	location := resp.Header.Get("Location")
	if location == "" {
		return false
	}
	base := *req.URL
	base.Scheme, base.Host = "http", req.Host
	dest, err := base.Parse(location)
	if err != nil || dest.Scheme != "http" || !strings.EqualFold(dest.Host, req.Host) {
		return false
	}
	r := v.route
	r.mu.Lock()
	defer r.mu.Unlock()
	if v.id == r.visitID && v.clients.Err() == nil {
		r.redirect = req.Host + dest.RequestURI()
		r.redirectUntil = time.Now().Add(10 * time.Second)
	}
	return true
}
