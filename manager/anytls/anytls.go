package anytls

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/daeuniverse/outbound/netproxy"
	"github.com/daeuniverse/outbound/protocol"
	"github.com/daeuniverse/outbound/protocol/direct"
	bjconfig "github.com/e14914c0-6759-480d-be89-66b7b7676451/BitterJohn/config"
	bjserver "github.com/e14914c0-6759-480d-be89-66b7b7676451/BitterJohn/server"
	bjanytls "github.com/e14914c0-6759-480d-be89-66b7b7676451/BitterJohn/server/anytls"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/manager"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/log"
	jsoniter "github.com/json-iterator/go"
)

type cmdDialer interface {
	DialCmdMsgContext(context.Context, protocol.MetadataCmd) (netproxy.Conn, error)
}

func init() {
	manager.Register(string(model.ProtocolAnyTLS), New)
}

type AnyTLS struct {
	dialer cmdDialer
	closer io.Closer
	arg    *manager.ManageArgument
}

func New(dialer manager.Dialer, arg manager.ManageArgument) (manager.Manager, error) {
	var d netproxy.Dialer
	if dialer == nil {
		d = direct.SymmetricDirect
	} else {
		d = dialer
	}
	header, err := bjserver.GetHeader(model.Out{
		Host:     arg.Host,
		Port:     arg.Port,
		Argument: arg.Argument,
	}, &bjconfig.Lisa{Host: arg.RootDomain})
	if err != nil {
		return nil, err
	}
	rawDialer, err := bjanytls.NewDialer(d, *header)
	if err != nil {
		return nil, err
	}
	cmd, ok := rawDialer.(cmdDialer)
	if !ok {
		return nil, fmt.Errorf("BitterJohn anytls dialer does not support management commands")
	}
	closer, _ := rawDialer.(io.Closer)
	return &AnyTLS{
		dialer: cmd,
		closer: closer,
		arg:    &arg,
	}, nil
}

func (s *AnyTLS) GetTurn(ctx context.Context, cmd protocol.MetadataCmd, body []byte) (respBody *manager.ReaderCloser, err error) {
	if len(body) >= 1<<17 {
		log.Trace("GetTurn(anytls): len(body): %v", len(body))
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	conn, err := s.dialer.DialCmdMsgContext(ctx, cmd)
	if err != nil {
		return nil, err
	}
	closer := s.commandDialerCloser()
	go func() {
		<-ctx.Done()
		conn.SetDeadline(time.Now())
	}()

	req := make([]byte, len(body)+4)
	binary.BigEndian.PutUint32(req, uint32(len(body)))
	copy(req[4:], body)
	if _, err = conn.Write(req); err != nil {
		closeCommandConn(conn, closer)
		return nil, err
	}
	if _, err = io.ReadFull(conn, req[:4]); err != nil {
		closeCommandConn(conn, closer)
		return nil, err
	}
	return &manager.ReaderCloser{
		Reader: io.LimitReader(conn, int64(binary.BigEndian.Uint32(req[:4]))),
		Closer: commandCloser{
			stream: conn,
			dialer: closer,
		},
	}, nil
}

func (s *AnyTLS) commandDialerCloser() io.Closer {
	if s.closer != nil {
		return s.closer
	}
	closer, _ := s.dialer.(io.Closer)
	return closer
}

type commandCloser struct {
	stream io.Closer
	dialer io.Closer
}

func (c commandCloser) Close() error {
	return closeCommandConn(c.stream, c.dialer)
}

func closeCommandConn(stream io.Closer, dialer io.Closer) error {
	var errs []error
	if stream != nil {
		errs = append(errs, stream.Close())
	}
	if dialer != nil {
		errs = append(errs, dialer.Close())
	}
	return errors.Join(errs...)
}

func (s *AnyTLS) Ping(ctx context.Context) (resp *model.PingResp, err error) {
	respBody, err := s.GetTurn(ctx, protocol.MetadataCmdPing, []byte("ping"))
	if err != nil {
		return nil, err
	}
	defer respBody.Closer.Close()
	var r model.PingResp
	if err = jsoniter.NewDecoder(respBody.Reader).Decode(&r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *AnyTLS) SyncPassages(ctx context.Context, passages []model.Passage) (err error) {
	body, err := jsoniter.Marshal(passages)
	if err != nil {
		return err
	}
	respBody, err := s.GetTurn(ctx, protocol.MetadataCmdSyncPassages, body)
	if err != nil {
		return err
	}
	defer respBody.Closer.Close()
	var buf = make([]byte, 2)
	if _, err = io.ReadFull(respBody.Reader, buf); err != nil {
		return err
	}
	if !bytes.Equal(buf, []byte("OK")) {
		return fmt.Errorf("unexpected SyncPassages response from server: %v", string(buf))
	}
	return nil
}
