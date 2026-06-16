package manager

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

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
