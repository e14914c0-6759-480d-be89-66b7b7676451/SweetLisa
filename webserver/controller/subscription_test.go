package controller

import (
	"context"
	"errors"
	"testing"
)

func TestServerNetTypeContextPassesContextToDNSLookup(t *testing.T) {
	original := lookupSubscriptionHost
	defer func() {
		lookupSubscriptionHost = original
	}()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	lookupSubscriptionHost = func(lookupCtx context.Context, host string) ([]string, error) {
		if host != "node.example.org" {
			t.Fatalf("lookup host = %q, want node.example.org", host)
		}
		if !errors.Is(lookupCtx.Err(), context.Canceled) {
			t.Fatalf("lookup context error = %v, want %v", lookupCtx.Err(), context.Canceled)
		}
		return nil, lookupCtx.Err()
	}

	if got := ServerNetTypeContext(ctx, "node.example.org"); got != 1|2 {
		t.Fatalf("ServerNetTypeContext returned %b, want both IPv4 and IPv6 on DNS failure", got)
	}
}
