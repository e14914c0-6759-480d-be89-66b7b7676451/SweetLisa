package anytls

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daeuniverse/outbound/netproxy"
	"github.com/daeuniverse/outbound/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/manager"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
)

func TestNewCreatesManager(t *testing.T) {
	mng, err := New(nil, manager.ManageArgument{
		Host:       "edge.example.com",
		Port:       "443",
		RootDomain: "sweet.example.com",
		Argument: model.Argument{
			Protocol: protocol.Protocol("anytls"),
			Password: "secret-password",
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if mng == nil {
		t.Fatal("manager is nil")
	}
}

func TestGetTurnUsesContextAwareDialerAndClosesSession(t *testing.T) {
	ctx := context.WithValue(context.Background(), contextKey("test"), "value")
	dialer := newRecordingCommandDialer([]byte("OK"))
	mng := &AnyTLS{dialer: dialer}

	resp, err := mng.GetTurn(ctx, protocol.MetadataCmdSyncPassages, []byte("payload"))
	if err != nil {
		t.Fatalf("GetTurn: %v", err)
	}
	body, err := io.ReadAll(resp.Reader)
	if err != nil {
		t.Fatalf("ReadAll response: %v", err)
	}
	if string(body) != "OK" {
		t.Fatalf("response body = %q, want OK", string(body))
	}
	if err := resp.Closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if dialer.ctx != ctx {
		t.Fatal("GetTurn did not pass caller context to the command dialer")
	}
	if got, want := dialer.cmd, protocol.MetadataCmdSyncPassages; got != want {
		t.Fatalf("command = %v, want %v", got, want)
	}
	if got := dialer.conn.closed.Load(); got != 1 {
		t.Fatalf("stream close count = %d, want 1", got)
	}
	if got := dialer.closed.Load(); got != 1 {
		t.Fatalf("dialer close count = %d, want 1", got)
	}
}

type contextKey string

type recordingCommandDialer struct {
	ctx    context.Context
	cmd    protocol.MetadataCmd
	conn   *recordingConn
	closed atomic.Int32
}

func newRecordingCommandDialer(response []byte) *recordingCommandDialer {
	var framed bytes.Buffer
	_ = binary.Write(&framed, binary.BigEndian, uint32(len(response)))
	_, _ = framed.Write(response)
	return &recordingCommandDialer{
		conn: &recordingConn{read: bytes.NewReader(framed.Bytes())},
	}
}

func (d *recordingCommandDialer) DialCmdMsg(protocol.MetadataCmd) (netproxy.Conn, error) {
	return nil, fmt.Errorf("DialCmdMsg without context should not be used")
}

func (d *recordingCommandDialer) DialCmdMsgContext(ctx context.Context, cmd protocol.MetadataCmd) (netproxy.Conn, error) {
	d.ctx = ctx
	d.cmd = cmd
	return d.conn, nil
}

func (d *recordingCommandDialer) Close() error {
	d.closed.Add(1)
	return nil
}

type recordingConn struct {
	read   *bytes.Reader
	wrote  bytes.Buffer
	closed atomic.Int32
}

func (c *recordingConn) Read(b []byte) (int, error) {
	return c.read.Read(b)
}

func (c *recordingConn) Write(b []byte) (int, error) {
	return c.wrote.Write(b)
}

func (c *recordingConn) Close() error {
	c.closed.Add(1)
	return nil
}

func (c *recordingConn) SetDeadline(time.Time) error {
	return nil
}

func (c *recordingConn) SetReadDeadline(time.Time) error {
	return nil
}

func (c *recordingConn) SetWriteDeadline(time.Time) error {
	return nil
}
