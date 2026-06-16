package controller

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitForDNSRecordReturnsContextErrorOnTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()

	err := waitForDNSRecord(ctx, "node.example.org", func(context.Context, string) ([]string, error) {
		return nil, nil
	}, time.Millisecond)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForDNSRecord error = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestWaitForDNSRecordReturnsWhenRecordExists(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	err := waitForDNSRecord(ctx, "node.example.org", func(context.Context, string) ([]string, error) {
		return []string{"192.0.2.1"}, nil
	}, time.Millisecond)

	if err != nil {
		t.Fatalf("waitForDNSRecord error = %v, want nil", err)
	}
}

func TestWaitForDNSRecordPassesContextToLookup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()

	err := waitForDNSRecord(ctx, "node.example.org", func(lookupCtx context.Context, _ string) ([]string, error) {
		<-lookupCtx.Done()
		return nil, lookupCtx.Err()
	}, time.Hour)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForDNSRecord error = %v, want %v", err, context.DeadlineExceeded)
	}
}
