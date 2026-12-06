package service

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daeuniverse/outbound/netproxy"
	"github.com/daeuniverse/outbound/protocol"
	"github.com/daeuniverse/outbound/protocol/direct"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/manager"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	bolt "go.etcd.io/bbolt"
)

func TestChooseDialer(t *testing.T) {
	for _, hosts := range []string{"", "127.0.0.1", ", 127.0.0.1 , , 127.0.0.1"} {
		if got := ChooseDialer(model.Server{Hosts: hosts}); got != direct.SymmetricDirect {
			t.Errorf("ChooseDialer(%q) = %T, want the direct dialer", hosts, got)
		}
	}
	dialer := ChooseDialer(model.Server{Hosts: "127.0.0.1, ::1, 127.0.0.1"})
	d, ok := dialer.(*multiHostDialer)
	if !ok {
		t.Fatalf("ChooseDialer = %T, want *multiHostDialer", dialer)
	}
	if !slices.Equal(d.hosts, []string{"127.0.0.1", "::1"}) {
		t.Fatalf("hosts = %q, want 127.0.0.1 followed by ::1", d.hosts)
	}

	t.Run("CN proxy selection", func(t *testing.T) {
		const china, overseas = "1.0.1.1", "2405:84c0:8012:c00::"
		proxyErr := errors.New("CN proxy dialed")
		cnDialer := failingCNProxy{err: proxyErr}
		chosen := chooseDialerForHost(t.Context(), china, cnDialer)
		if got, ok := chosen.(*manager.DialerConverter); !ok || got.Dialer != cnDialer {
			t.Errorf("dialer for %s = %T, want CN proxy", china, chosen)
		}
		if got := chooseDialerForHost(t.Context(), overseas, cnDialer); got != direct.SymmetricDirect {
			t.Errorf("dialer for %s = %T, want direct", overseas, got)
		}

		d := multiHostDialer{hosts: []string{china, overseas}, cnDialer: cnDialer}
		tcpNetwork := (netproxy.MagicNetwork{Network: "tcp"}).Encode()
		if conn, err := d.DialContext(t.Context(), tcpNetwork, "1.0.1.1:65536"); conn != nil || !errors.Is(err, proxyErr) {
			t.Errorf("TCP dial = (%v, %v), want CN proxy error", conn, err)
		}
		if conn, err := d.DialContext(t.Context(), "udp", "1.0.1.1:65536"); conn != nil || err == nil || errors.Is(err, proxyErr) {
			t.Errorf("UDP dial = (%v, %v), want direct invalid-port error", conn, err)
		}
	})
}

type failingCNProxy struct{ err error }

func (p failingCNProxy) Dial(string, string) (net.Conn, error) { return nil, p.err }

func TestMultiHostDialerConcurrentDirectDials(t *testing.T) {
	d := ChooseDialer(model.Server{Hosts: "127.0.0.1, ::1"})
	var dials sync.WaitGroup
	for range 8 {
		dials.Go(func() {
			// An out-of-range port exercises TCP dial setup without opening sockets.
			conn, err := d.DialContext(t.Context(), "tcp", "127.0.0.1:65536")
			if err == nil || conn != nil {
				t.Errorf("dial with invalid port = (%v, %v)", conn, err)
			}
		})
	}
	dials.Wait()
}

type trackedHostConn struct {
	netproxy.Conn
	closed bool
}

func (c *trackedHostConn) Close() error {
	c.closed = true
	return nil
}

func TestMultiHostDialerFallback(t *testing.T) {
	type attempt struct {
		outcome string
		startAt time.Duration
	}
	for _, tt := range []struct {
		name     string
		attempts []attempt
	}{
		{name: "primary wins", attempts: []attempt{{"success", 0}}},
		{name: "immediate failure", attempts: []attempt{{"failure", 0}, {"success", 0}}},
		{name: "blackhole", attempts: []attempt{{"blocked", 0}, {"success", multiHostFallbackDelay}}},
		{name: "failure then blackhole", attempts: []attempt{{"failure", 0}, {"blocked", 0}, {"success", multiHostFallbackDelay}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hosts := []string{"152.175.38.13", "2405:84c0:8012:c00::", "backup.example"}
				addrs := []string{"152.175.38.13:443", "[2405:84c0:8012:c00::]:443", "backup.example:443"}
				want := &trackedHostConn{}
				completed := make([]bool, len(tt.attempts))
				start := time.Now()
				d := multiHostDialer{
					hosts: hosts[:max(2, len(tt.attempts))],
					dial: func(ctx context.Context, host, network, addr string) (netproxy.Conn, error) {
						i := slices.Index(hosts, host)
						if i < 0 || i >= len(tt.attempts) {
							t.Errorf("unexpected dial to %q", host)
							return nil, errors.New("unexpected dial")
						}
						attempt := tt.attempts[i]
						if elapsed := time.Since(start); network != "tcp" || addr != addrs[i] || elapsed != attempt.startAt {
							t.Errorf("dial = (%q, %q) at %v, want (tcp, %q) at %v", network, addr, elapsed, addrs[i], attempt.startAt)
						}
						defer func() { completed[i] = true }()
						switch attempt.outcome {
						case "success":
							return want, nil
						case "blocked":
							<-ctx.Done()
							return nil, ctx.Err()
						default:
							return nil, errors.New("host unreachable")
						}
					},
				}
				conn, err := d.DialContext(t.Context(), "tcp", addrs[0])
				synctest.Wait()
				if conn != want || err != nil || want.closed {
					t.Errorf("dial = (%p, %v), want open connection %p", conn, err, want)
				}
				for i, done := range completed {
					if !done {
						t.Errorf("dial to %s did not complete", hosts[i])
					}
				}
			})
		})
	}
}

func TestMultiHostDialerClosesLosingConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conns := []*trackedHostConn{{}, {}}
		hosts := []string{"primary", "secondary"}
		var ready sync.WaitGroup
		ready.Add(len(conns))
		d := multiHostDialer{
			hosts: hosts,
			dial: func(_ context.Context, host, _, _ string) (netproxy.Conn, error) {
				ready.Done()
				ready.Wait()
				return conns[slices.Index(hosts, host)], nil
			},
		}
		start := time.Now()
		conn, err := d.DialContext(t.Context(), "tcp", "primary:443")
		if err != nil || (conn != conns[0] && conn != conns[1]) || time.Since(start) != multiHostFallbackDelay {
			t.Fatalf("dial = (%v, %v) after %v, want a winner after %v", conn, err, time.Since(start), multiHostFallbackDelay)
		}
		synctest.Wait()
		for _, c := range conns {
			if c.closed != (c != conn) {
				t.Errorf("connection %p closed = %v, winner = %p", c, c.closed, conn)
			}
		}
	})
}

func TestMultiHostDialerCancellation(t *testing.T) {
	t.Run("pre-canceled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			d := multiHostDialer{
				hosts: []string{"primary", "secondary"},
				dial: func(_ context.Context, host, _, _ string) (netproxy.Conn, error) {
					t.Errorf("unexpected dial to %s", host)
					return nil, errors.New("unexpected dial")
				},
			}
			if conn, err := d.DialContext(ctx, "tcp", "primary:443"); conn != nil || err != context.Canceled {
				t.Errorf("dial = (%v, %v), want context.Canceled", conn, err)
			}
		})
	})

	t.Run("racing connection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn := &trackedHostConn{}
			d := multiHostDialer{
				hosts: []string{"primary", "secondary"},
				dial: func(_ context.Context, host, _, _ string) (netproxy.Conn, error) {
					if host != "primary" {
						t.Errorf("unexpected dial to %s", host)
						return nil, errors.New("unexpected dial")
					}
					cancel()
					return conn, nil
				},
			}
			if got, err := d.DialContext(ctx, "tcp", "primary:443"); got != nil || err != context.Canceled {
				t.Errorf("dial = (%v, %v), want context.Canceled", got, err)
			}
			synctest.Wait()
			if !conn.closed {
				t.Error("connection returned during cancellation remained open")
			}
		})
	})

	t.Run("deadline at fallback", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), multiHostFallbackDelay)
			defer cancel()
			d := multiHostDialer{
				hosts: []string{"primary", "secondary"},
				dial: func(ctx context.Context, host, _, _ string) (netproxy.Conn, error) {
					if host != "primary" {
						t.Errorf("unexpected dial to %s after deadline", host)
					}
					<-ctx.Done()
					return nil, ctx.Err()
				},
			}
			if conn, err := d.DialContext(ctx, "tcp", "primary:443"); conn != nil || err != context.DeadlineExceeded {
				t.Errorf("dial = (%v, %v), want context.DeadlineExceeded", conn, err)
			}
		})
	})
}

func TestMultiHostDialerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*multiHostFallbackDelay)
		defer cancel()
		var canceled [2]bool
		hosts := []string{"primary", "secondary"}
		d := multiHostDialer{
			hosts: hosts,
			dial: func(ctx context.Context, host, _, _ string) (netproxy.Conn, error) {
				<-ctx.Done()
				canceled[slices.Index(hosts, host)] = true
				return nil, ctx.Err()
			},
		}
		if conn, err := d.DialContext(ctx, "tcp", "primary:443"); conn != nil || err != context.DeadlineExceeded {
			t.Errorf("dial = (%v, %v), want context.DeadlineExceeded", conn, err)
		}
		synctest.Wait()
		if !canceled[0] || !canceled[1] {
			t.Errorf("canceled attempts = %v, want both canceled", canceled)
		}
	})
}

func TestMultiHostDialerJoinsErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failures := []error{errors.New("primary"), errors.New("secondary"), errors.New("third")}
		hosts := []string{"primary", "secondary", "third"}
		starts := []time.Duration{0, multiHostFallbackDelay / 2, 3 * multiHostFallbackDelay / 2}
		durations := []time.Duration{multiHostFallbackDelay / 2, 4 * multiHostFallbackDelay, multiHostFallbackDelay}
		start := time.Now()
		d := multiHostDialer{
			hosts: hosts,
			dial: func(_ context.Context, host, _, _ string) (netproxy.Conn, error) {
				i := slices.Index(hosts, host)
				if elapsed := time.Since(start); elapsed != starts[i] {
					t.Errorf("%s started after %v, want %v", host, elapsed, starts[i])
				}
				time.Sleep(durations[i])
				return nil, failures[i]
			},
		}
		conn, err := d.DialContext(t.Context(), "tcp", "primary:443")
		if conn != nil || err == nil || err.Error() != "primary\nsecondary\nthird" {
			t.Fatalf("dial = (%v, %v), want all errors in host order", conn, err)
		}
		for _, failure := range failures {
			if !errors.Is(err, failure) {
				t.Errorf("joined error is missing %v", failure)
			}
		}
	})
}

func TestServerSyncBoxCloseStopsBackgrounds(t *testing.T) {
	box := NewServerSyncBox()

	syncDone := make(chan struct{})
	go func() {
		box.SyncBackground()
		close(syncDone)
	}()

	cleanDone := make(chan struct{})
	go func() {
		box.CleanBackground()
		close(cleanDone)
	}()

	if err := box.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := box.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	select {
	case <-syncDone:
	case <-time.After(time.Second):
		t.Fatal("SyncBackground did not stop after Close")
	}

	select {
	case <-cleanDone:
	case <-time.After(time.Second):
		t.Fatal("CleanBackground did not stop after Close")
	}
}

func TestServerSyncBoxCloseDoesNotStartQueuedSync(t *testing.T) {
	const (
		queuedTicket   = "sync-close-queued"
		existingTicket = "sync-close-existing"
		testProtocol   = protocol.Protocol("sync-close-test")
	)

	syncStarted := make(chan struct{}, 1)

	box := NewServerSyncBox()
	box.getServerByTicket = func(_ *bolt.Tx, ticket string) (model.Server, error) {
		return model.Server{
			Ticket: ticket,
			Name:   "sync close test",
			Hosts:  "127.0.0.1",
			Port:   443,
			Argument: model.Argument{
				Protocol: testProtocol,
			},
		}, nil
	}
	box.getPassagesByServer = func(_ *bolt.Tx, _ string) []model.Passage {
		return nil
	}
	box.newManager = func(manager.Dialer, manager.ManageArgument) (manager.Manager, error) {
		return blockingSyncManager{started: syncStarted}, nil
	}
	queued := make(chan struct{}, 1)
	queued <- struct{}{}
	box.box[queuedTicket] = queued
	box.waitingSync <- struct{}{}

	closeInCancel := make(chan struct{})
	releaseCancel := make(chan struct{})
	box.syncCancel[existingTicket] = func() {
		close(closeInCancel)
		<-releaseCancel
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- box.Close()
	}()

	select {
	case <-closeInCancel:
	case <-time.After(time.Second):
		t.Fatal("Close did not start canceling existing sync")
	}

	syncDone := make(chan struct{})
	go func() {
		box.SyncBackground()
		close(syncDone)
	}()

	if !serverSyncBoxClosed(box.closed) {
		waitForCondition(t, time.Second, "SyncBackground did not consume queued request", func() bool {
			return len(box.waitingSync) == 0
		})
	}

	close(releaseCancel)
	if err := waitForClose(t, closeDone); err != nil {
		t.Fatalf("Close: %v", err)
	}

	select {
	case <-syncStarted:
		cancelSyncForTicket(box, queuedTicket)
		waitForSyncBackground(t, syncDone)
		t.Fatal("SyncBackground started a queued sync after Close began")
	case <-syncDone:
	case <-time.After(time.Second):
		cancelSyncForTicket(box, queuedTicket)
		t.Fatal("SyncBackground did not stop after Close")
	}
}

type blockingSyncManager struct {
	started chan<- struct{}
}

func (m blockingSyncManager) Ping(context.Context) (*model.PingResp, error) {
	return nil, nil
}

func (m blockingSyncManager) SyncPassages(ctx context.Context, _ []model.Passage) error {
	select {
	case m.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func serverSyncBoxClosed(closed <-chan struct{}) bool {
	select {
	case <-closed:
		return true
	default:
		return false
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, failure string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(failure)
}

func waitForClose(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Close did not return")
		return nil
	}
}

func cancelSyncForTicket(box *ServerSyncBox, ticket string) {
	box.mu.Lock()
	cancel := box.syncCancel[ticket]
	box.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func waitForSyncBackground(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SyncBackground did not stop after canceling queued sync")
	}
}
