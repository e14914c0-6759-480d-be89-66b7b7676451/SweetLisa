package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/daeuniverse/outbound/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
)

func TestRegisterProtocolValidAcceptsAnyTLS(t *testing.T) {
	if !registerProtocolValid(protocol.Protocol("anytls")) {
		t.Fatal("registerProtocolValid rejected anytls")
	}
}

func TestRegistrationTLSNameUsesAnyTLSExplicitSNI(t *testing.T) {
	name, err := registrationTLSName(model.Argument{
		Protocol: model.ProtocolAnyTLS,
		Method:   "sni=edge.example.com",
	}, "2001:db8::1")
	if err != nil {
		t.Fatalf("registrationTLSName: %v", err)
	}
	if got, want := name, "edge.example.com"; got != want {
		t.Fatalf("registrationTLSName = %q, want %q", got, want)
	}
}

func TestRegistrationTLSNameRejectsAnyTLSIPv6WithoutExplicitSNI(t *testing.T) {
	_, err := registrationTLSName(model.Argument{
		Protocol: model.ProtocolAnyTLS,
	}, "2001:db8::1")
	if err == nil {
		t.Fatal("registrationTLSName succeeded for IPv6 anytls host without explicit sni")
	}
}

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
