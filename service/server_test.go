package service

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/boltdb/bolt"
	"github.com/daeuniverse/softwind/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/nameserver"
	jsoniter "github.com/json-iterator/go"
)

const testNameserver = "service-test-nameserver"

var serviceTestDNS *recordingNameserver

type recordingNameserver struct {
	calls           atomic.Int32
	sawDeadline     atomic.Bool
	sawUpdatedState atomic.Bool
	ticket          string
	wantHost        string
	t               *testing.T
}

func (r *recordingNameserver) Assign(context.Context, string, string) error {
	return nil
}

func (r *recordingNameserver) RemoveRecords(ctx context.Context, domain string) error {
	r.calls.Add(1)
	if _, ok := ctx.Deadline(); ok {
		r.sawDeadline.Store(true)
	}

	var gotHost string
	if err := db.DB().View(func(tx *bolt.Tx) error {
		bkt := tx.Bucket([]byte(model.BucketServer))
		if bkt == nil {
			return nil
		}
		var server model.Server
		if b := bkt.Get([]byte(r.ticket)); b != nil {
			if err := jsoniter.Unmarshal(b, &server); err != nil {
				return err
			}
			gotHost = server.Hosts
		}
		return nil
	}); err != nil {
		r.t.Errorf("read server during RemoveRecords: %v", err)
	}
	if gotHost == r.wantHost {
		r.sawUpdatedState.Store(true)
	}
	return nil
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sweetlisa-service-test-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	_ = os.Setenv("LISA_CONFIG", dir)
	_ = os.Setenv("LISA_HOST", "example.org")
	_ = os.Setenv("LISA_NAMESERVER_NAME", testNameserver)
	_ = os.Setenv("LISA_NAMESERVER_TOKEN", "token")

	nameserver.Register(testNameserver, func(token string) (nameserver.Nameserver, error) {
		return serviceTestDNS, nil
	})
	conf := config.GetConfig()
	conf.Host = "example.org"
	conf.NameserverName = testNameserver
	conf.NameserverToken = "token"
	_ = db.DB().Close()
	db.InitDB(dir)

	code := m.Run()
	_ = db.DB().Close()
	os.Exit(code)
}

func TestRegisterServerRemovesDNSAfterCommitWithDeadline(t *testing.T) {
	if raceEnabled {
		t.Skip("bolt v1.3.1 trips checkptr under -race on this toolchain")
	}
	const ticket = "server-ticket"

	if err := db.DB().Update(func(tx *bolt.Tx) error {
		if _, err := SaveTicket(tx, ticket, model.TicketTypeServer, "chat-a"); err != nil {
			return err
		}
		bkt, err := tx.CreateBucketIfNotExists([]byte(model.BucketServer))
		if err != nil {
			return err
		}
		b, err := jsoniter.Marshal(model.Server{
			Ticket: ticket,
			Name:   "old",
			Hosts:  "198.51.100.1",
			Port:   443,
			Argument: model.Argument{
				Protocol: protocol.ProtocolShadowsocks,
				Method:   "old-method",
			},
		})
		if err != nil {
			return err
		}
		return bkt.Put([]byte(ticket), b)
	}); err != nil {
		t.Fatalf("seed server: %v", err)
	}

	serviceTestDNS = &recordingNameserver{
		ticket:   ticket,
		wantHost: "198.51.100.2",
		t:        t,
	}
	t.Cleanup(func() { serviceTestDNS = nil })

	if err := RegisterServer(nil, model.Server{
		Ticket: ticket,
		Name:   "new",
		Hosts:  "198.51.100.2",
		Port:   443,
		Argument: model.Argument{
			Protocol: protocol.ProtocolShadowsocks,
			Method:   "new-method",
		},
	}); err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}

	if got := serviceTestDNS.calls.Load(); got != 1 {
		t.Fatalf("RemoveRecords calls = %d, want 1", got)
	}
	if !serviceTestDNS.sawDeadline.Load() {
		t.Fatal("RemoveRecords context had no deadline")
	}
	if !serviceTestDNS.sawUpdatedState.Load() {
		t.Fatal("RemoveRecords ran before the updated server was committed")
	}
}
