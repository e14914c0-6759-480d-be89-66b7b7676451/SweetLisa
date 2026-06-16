package manager

import (
	"context"

	"github.com/daeuniverse/softwind/netproxy"
	"golang.org/x/net/proxy"
)

// Dialer is used to create connection.
type Dialer interface {
	// DialContext connects to the given address
	Dial(network, addr string) (c netproxy.Conn, err error)
	DialContext(ctx context.Context, network, addr string) (c netproxy.Conn, err error)
}

type DialerConverter struct {
	Dialer proxy.Dialer
}

func (d *DialerConverter) DialContext(ctx context.Context, network, addr string) (c netproxy.Conn, err error) {
	type dialResult struct {
		conn netproxy.Conn
		err  error
	}
	done := make(chan dialResult, 1)
	go func() {
		conn, err := d.Dialer.Dial(network, addr)
		select {
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
		default:
			done <- dialResult{conn: conn, err: err}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		return result.conn, result.err
	}
}

func (d *DialerConverter) Dial(network, addr string) (c netproxy.Conn, err error) {
	return d.Dialer.Dial(network, addr)
}
