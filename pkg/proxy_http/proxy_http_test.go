package proxy_http

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/proxy"
)

type blockingDeadlineConn struct {
	net.Conn

	mu               sync.Mutex
	deadline         time.Time
	poisonStarted    chan struct{}
	poisonCanFinish  chan struct{}
	poisonStartedOne sync.Once
}

func newBlockingDeadlineConn(t *testing.T) (*blockingDeadlineConn, net.Conn) {
	t.Helper()

	client, server := net.Pipe()
	return &blockingDeadlineConn{
		Conn:            client,
		poisonStarted:   make(chan struct{}),
		poisonCanFinish: make(chan struct{}),
	}, server
}

func (c *blockingDeadlineConn) SetDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		c.poisonStartedOne.Do(func() {
			close(c.poisonStarted)
		})
		<-c.poisonCanFinish
	}

	c.mu.Lock()
	c.deadline = deadline
	c.mu.Unlock()
	return nil
}

func (c *blockingDeadlineConn) currentDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline
}

func TestBindConnToContextClearWaitsForWatcherBeforeClearingDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn, peerConn := newBlockingDeadlineConn(t)
	defer conn.Close()
	defer peerConn.Close()

	clearDeadline, err := bindConnToContext(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}

	cancel()
	select {
	case <-conn.poisonStarted:
	case <-time.After(time.Second):
		t.Fatal("context watcher did not try to set a cancellation deadline")
	}

	cleared := make(chan struct{})
	go func() {
		clearDeadline()
		close(cleared)
	}()

	select {
	case <-cleared:
		t.Fatal("clearDeadline returned before context watcher exited")
	case <-time.After(50 * time.Millisecond):
	}

	close(conn.poisonCanFinish)

	select {
	case <-cleared:
	case <-time.After(time.Second):
		t.Fatal("clearDeadline did not return after context watcher exited")
	}

	if deadline := conn.currentDeadline(); !deadline.IsZero() {
		t.Fatalf("returned connection deadline = %v, want cleared deadline", deadline)
	}
}

type blockingFallbackDialer struct {
	called  chan struct{}
	release chan struct{}
}

func (d *blockingFallbackDialer) Dial(network, addr string) (net.Conn, error) {
	close(d.called)
	<-d.release
	return nil, errors.New("fallback Dial should not be called")
}

func TestDialContextAlreadyCanceledDoesNotCallFallbackDial(t *testing.T) {
	fallback := &blockingFallbackDialer{
		called:  make(chan struct{}),
		release: make(chan struct{}),
	}
	defer close(fallback.release)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	conn, err := dialContext(ctx, fallback, "tcp", "example.org:443")
	if conn != nil {
		conn.Close()
		t.Fatalf("dialContext returned conn=%v, want nil", conn)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("dialContext error = %v, want %v", err, context.Canceled)
	}

	select {
	case <-fallback.called:
		t.Fatal("dialContext called fallback Dial for an already-canceled context")
	case <-time.After(50 * time.Millisecond):
	}
}

func newStalledHTTPProxyDialer(t *testing.T) (proxy.Dialer, <-chan net.Conn) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()

	t.Cleanup(func() {
		ln.Close()
		select {
		case conn := <-accepted:
			conn.Close()
		default:
		}
	})

	dialer, err := newHTTPProxy(&url.URL{Scheme: "http", Host: ln.Addr().String()}, proxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	return dialer, accepted
}

func TestHTTPProxyDialContextCancellationInterruptsConnectRead(t *testing.T) {
	dialer, accepted := newStalledHTTPProxyDialer(t)

	contextDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		t.Fatal("HTTP proxy dialer does not implement proxy.ContextDialer")
	}

	ctx, cancel := context.WithCancel(context.Background())
	resultc := make(chan struct {
		conn net.Conn
		err  error
	}, 1)
	go func() {
		conn, err := contextDialer.DialContext(ctx, "tcp", "example.org:443")
		resultc <- struct {
			conn net.Conn
			err  error
		}{conn: conn, err: err}
	}()

	var proxyConn net.Conn
	select {
	case proxyConn = <-accepted:
		defer proxyConn.Close()
	case <-time.After(time.Second):
		t.Fatal("stalled proxy did not accept CONNECT connection")
	}

	cancel()

	select {
	case result := <-resultc:
		if result.conn != nil {
			result.conn.Close()
			t.Fatalf("DialContext returned conn=%v, want nil", result.conn)
		}
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("DialContext error = %v, want %v", result.err, context.Canceled)
		}
	case <-time.After(time.Second):
		t.Fatal("DialContext did not return after context cancellation")
	}
}

func TestHTTPProxyDialContextDeadlineExceededWaitingForConnectResponse(t *testing.T) {
	stalledDialer, _ := newStalledHTTPProxyDialer(t)
	contextDialer, ok := stalledDialer.(proxy.ContextDialer)
	if !ok {
		t.Fatal("HTTP proxy dialer does not implement proxy.ContextDialer")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	conn, err := contextDialer.DialContext(ctx, "tcp", "example.org:443")
	if conn != nil {
		conn.Close()
		t.Fatalf("DialContext returned conn=%v, want nil", conn)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("DialContext error = %v, want %v", err, context.DeadlineExceeded)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("DialContext returned after %v, want within context deadline", elapsed)
	}
}
