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
	if contextDialer, ok := d.Dialer.(proxy.ContextDialer); ok {
		return contextDialer.DialContext(ctx, network, addr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	type dialResult struct {
		conn netproxy.Conn
		err  error
	}
	done := make(chan dialResult, 1)
	go func() {
		conn, err := d.Dialer.Dial(network, addr)
		done <- dialResult{conn: conn, err: err}
	}()
	select {
	case <-ctx.Done():
		select {
		case result := <-done:
			if result.conn != nil {
				_ = result.conn.Close()
				return nil, ctx.Err()
			}
			if result.err != nil {
				return nil, result.err
			}
			return nil, ctx.Err()
		default:
			go func() {
				result := <-done
				if result.conn != nil {
					_ = result.conn.Close()
				}
			}()
			return nil, ctx.Err()
		}
	case result := <-done:
		return result.conn, result.err
	}
}

func (d *DialerConverter) Dial(network, addr string) (c netproxy.Conn, err error) {
	return d.Dialer.Dial(network, addr)
}
