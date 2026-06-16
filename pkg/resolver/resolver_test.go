package resolver

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestLookupHostContextUsesContextForFallbackResolver(t *testing.T) {
	original := DefaultResolver
	originalSystemLookupHost := systemLookupHost
	defer func() {
		DefaultResolver = original
		systemLookupHost = originalSystemLookupHost
	}()

	systemLookupHost = func(context.Context, string) ([]string, error) {
		return nil, errors.New("system resolver failed")
	}
	DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
				return nil, errors.New("fallback resolver did not receive canceled context")
			}
		},
	}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Nanosecond))
	defer cancel()

	_, err := LookupHostContext(ctx, "example.com")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LookupHostContext error = %v, want %v", err, context.DeadlineExceeded)
	}
}
