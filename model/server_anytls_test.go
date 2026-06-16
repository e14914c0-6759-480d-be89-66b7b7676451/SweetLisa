package model

import (
	"testing"

	"github.com/daeuniverse/outbound/protocol"
)

func TestGetUserArgumentPreservesAnyTLS(t *testing.T) {
	arg := GetUserArgument("server-ticket", "user-ticket", Argument{
		Protocol: protocol.Protocol("anytls"),
	})

	if got, want := arg.Protocol, protocol.Protocol("anytls"); got != want {
		t.Fatalf("Protocol = %q, want %q", got, want)
	}
	if arg.Password == "" {
		t.Fatal("Password is empty")
	}
	if arg.Method != "" {
		t.Fatalf("Method = %q, want empty", arg.Method)
	}
}

func TestGetRelayUserArgumentPreservesAnyTLS(t *testing.T) {
	arg := GetRelayUserArgument("server-ticket", "relay-ticket", "user-ticket", Argument{
		Protocol: protocol.Protocol("anytls"),
	})

	if got, want := arg.Protocol, protocol.Protocol("anytls"); got != want {
		t.Fatalf("Protocol = %q, want %q", got, want)
	}
	if arg.Password == "" {
		t.Fatal("Password is empty")
	}
	if arg.Method != "" {
		t.Fatalf("Method = %q, want empty", arg.Method)
	}
}
