package manager

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/daeuniverse/outbound/protocol/direct"
)

func TestOutboundDirectDialerInitialized(t *testing.T) {
	if direct.SymmetricDirect == nil {
		t.Fatal("direct.SymmetricDirect is nil")
	}
}

type closeTrackingConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func newCloseTrackingConn(t *testing.T) (*closeTrackingConn, net.Conn) {
	t.Helper()

	client, server := net.Pipe()
	return &closeTrackingConn{
		Conn:   client,
		closed: make(chan struct{}),
	}, server
}

func (c *closeTrackingConn) Close() error {
	c.once.Do(func() {
		close(c.closed)
	})
	return c.Conn.Close()
}

type failingProxyDialer struct {
	err error
}

func (d failingProxyDialer) Dial(network, addr string) (net.Conn, error) {
	return nil, d.err
}

func TestDialContextReturnsUnderlyingDialError(t *testing.T) {
	wantErr := errors.New("proxy refused connection")
	dialer := &DialerConverter{Dialer: failingProxyDialer{err: wantErr}}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	conn, err := dialer.DialContext(ctx, "tcp", "example.org:443")
	if conn != nil {
		t.Fatalf("DialContext returned conn=%v, want nil", conn)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("DialContext error = %v, want %v", err, wantErr)
	}
}

type blockingFallbackProxyDialer struct {
	called  chan struct{}
	release chan struct{}
}

func (d *blockingFallbackProxyDialer) Dial(network, addr string) (net.Conn, error) {
	close(d.called)
	<-d.release
	return nil, errors.New("fallback Dial should not be called")
}

func TestDialContextAlreadyCanceledDoesNotCallFallbackDial(t *testing.T) {
	fallback := &blockingFallbackProxyDialer{
		called:  make(chan struct{}),
		release: make(chan struct{}),
	}
	defer close(fallback.release)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	dialer := &DialerConverter{Dialer: fallback}
	conn, err := dialer.DialContext(ctx, "tcp", "example.org:443")
	if conn != nil {
		conn.Close()
		t.Fatalf("DialContext returned conn=%v, want nil", conn)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DialContext error = %v, want %v", err, context.Canceled)
	}

	select {
	case <-fallback.called:
		t.Fatal("DialContext called fallback Dial for an already-canceled context")
	case <-time.After(50 * time.Millisecond):
	}
}

type blockingSuccessProxyDialer struct {
	started chan struct{}
	release chan struct{}
	conn    net.Conn
}

func (d *blockingSuccessProxyDialer) Dial(network, addr string) (net.Conn, error) {
	close(d.started)
	<-d.release
	return d.conn, nil
}

func TestDialContextClosesLateSuccessfulConnAfterCancellation(t *testing.T) {
	trackedConn, peerConn := newCloseTrackingConn(t)
	defer peerConn.Close()

	dialer := &DialerConverter{Dialer: &blockingSuccessProxyDialer{
		started: make(chan struct{}),
		release: make(chan struct{}),
		conn:    trackedConn,
	}}

	ctx, cancel := context.WithCancel(context.Background())
	resultc := make(chan struct {
		conn net.Conn
		err  error
	}, 1)
	go func() {
		conn, err := dialer.DialContext(ctx, "tcp", "example.org:443")
		if conn != nil {
			resultc <- struct {
				conn net.Conn
				err  error
			}{conn: conn.(net.Conn), err: err}
			return
		}
		resultc <- struct {
			conn net.Conn
			err  error
		}{err: err}
	}()

	select {
	case <-dialer.Dialer.(*blockingSuccessProxyDialer).started:
	case <-time.After(time.Second):
		t.Fatal("underlying Dial was not called")
	}

	cancel()

	select {
	case result := <-resultc:
		if result.conn != nil {
			result.conn.Close()
			t.Fatalf("DialContext returned conn=%v after cancellation, want nil", result.conn)
		}
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("DialContext error = %v, want %v", result.err, context.Canceled)
		}
	case <-time.After(time.Second):
		t.Fatal("DialContext did not return after cancellation")
	}

	close(dialer.Dialer.(*blockingSuccessProxyDialer).release)

	select {
	case <-trackedConn.closed:
	case <-time.After(time.Second):
		t.Fatal("late successful connection was not closed")
	}
}

type contextAwareProxyDialer struct {
	dialCalled        chan struct{}
	dialContextCalled chan struct{}
	releaseDial       chan struct{}
}

func (d *contextAwareProxyDialer) Dial(network, addr string) (net.Conn, error) {
	close(d.dialCalled)
	<-d.releaseDial
	return nil, errors.New("Dial should not be used when DialContext is available")
}

func (d *contextAwareProxyDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	close(d.dialContextCalled)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDialContextUsesUnderlyingContextDialer(t *testing.T) {
	underlying := &contextAwareProxyDialer{
		dialCalled:        make(chan struct{}),
		dialContextCalled: make(chan struct{}),
		releaseDial:       make(chan struct{}),
	}
	defer close(underlying.releaseDial)

	dialer := &DialerConverter{Dialer: underlying}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	conn, err := dialer.DialContext(ctx, "tcp", "example.org:443")
	if conn != nil {
		conn.Close()
		t.Fatalf("DialContext returned conn=%v, want nil", conn)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DialContext error = %v, want %v", err, context.Canceled)
	}

	select {
	case <-underlying.dialContextCalled:
	case <-underlying.dialCalled:
		t.Fatal("DialContext called underlying Dial instead of DialContext")
	case <-time.After(time.Second):
		t.Fatal("DialContext called neither underlying DialContext nor Dial")
	}
}
