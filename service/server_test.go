package service

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daeuniverse/outbound/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/pkg/nameserver"
	jsoniter "github.com/json-iterator/go"
	bolt "go.etcd.io/bbolt"
)

const testNameserver = "service-test-nameserver"

var serviceTestDNS atomic.Pointer[recordingNameserver]

type recordingNameserver struct {
	mu      sync.Mutex
	domains []string
	assign  func(context.Context, string, string) error
	check   func(*bolt.Tx)
	t       *testing.T
}

func (r *recordingNameserver) Assign(ctx context.Context, domain string, ip string) error {
	if r.assign != nil {
		return r.assign(ctx, domain, ip)
	}
	return nil
}

func (r *recordingNameserver) RemoveRecords(ctx context.Context, domain string) error {
	r.mu.Lock()
	r.domains = append(r.domains, domain)
	r.mu.Unlock()
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > removeRecordsTimeout {
		r.t.Errorf("RemoveRecords(%q) context has no bounded deadline", domain)
	}
	if r.check != nil {
		if err := db.DB().Update(func(*bolt.Tx) error { return nil }); err != nil {
			r.t.Errorf("write during RemoveRecords: %v", err)
		}
		if err := db.DB().View(func(tx *bolt.Tx) error {
			r.check(tx)
			return nil
		}); err != nil {
			r.t.Errorf("read committed state during RemoveRecords: %v", err)
		}
	}
	return nil
}

func recordDNS(t *testing.T, check func(*bolt.Tx)) *recordingNameserver {
	t.Helper()
	recorder := &recordingNameserver{t: t, check: check}
	serviceTestDNS.Store(recorder)
	t.Cleanup(func() { serviceTestDNS.Store(nil) })
	return recorder
}

func (r *recordingNameserver) assertDomains(want ...string) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.domains, want) {
		r.t.Errorf("removed DNS domains = %q, want %q", r.domains, want)
	}
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sweetlisa-service-test-*")
	if err != nil {
		panic(err)
	}

	_ = os.Setenv("LISA_CONFIG", dir)
	_ = os.Setenv("LISA_HOST", "example.org")
	_ = os.Setenv("LISA_NAMESERVER_NAME", testNameserver)
	_ = os.Setenv("LISA_NAMESERVER_TOKEN", "token")

	nameserver.Register(testNameserver, func(token string) (nameserver.Nameserver, error) {
		r := serviceTestDNS.Load()
		if r == nil {
			return nil, errors.New("test nameserver not configured")
		}
		return r, nil
	})
	conf := config.GetConfig()
	conf.Host = "example.org"
	conf.NameserverName = testNameserver
	conf.NameserverToken = "token"
	_ = db.DB().Close()
	db.InitDB(dir)

	code := m.Run()
	_ = db.DB().Close()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func resetServerBuckets(t *testing.T) {
	t.Helper()
	clear := func() {
		if err := db.DB().Update(func(tx *bolt.Tx) error {
			for _, name := range []string{model.BucketServer, model.BucketTicket} {
				if tx.Bucket([]byte(name)) != nil {
					if err := tx.DeleteBucket([]byte(name)); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("clear server and ticket buckets: %v", err)
		}
	}
	clear()
	t.Cleanup(clear)
}

func putTestServer(tx *bolt.Tx, server model.Server) error {
	bkt, err := tx.CreateBucketIfNotExists([]byte(model.BucketServer))
	if err != nil {
		return err
	}
	b, err := jsoniter.Marshal(server)
	if err != nil {
		return err
	}
	return bkt.Put([]byte(server.Ticket), b)
}

func seedTestServer(t *testing.T, server model.Server) {
	t.Helper()
	if err := db.DB().Update(func(tx *bolt.Tx) error {
		if _, err := SaveTicket(tx, server.Ticket, model.TicketTypeServer, "chat-a"); err != nil {
			return err
		}
		return putTestServer(tx, server)
	}); err != nil {
		t.Fatalf("seed server: %v", err)
	}
}

func TestRegisterServerRemovesDNSAfterCommitWithDeadline(t *testing.T) {
	resetServerBuckets(t)
	const ticket = "server-ticket"

	server := model.Server{
		Ticket: ticket,
		Name:   "old",
		Hosts:  "198.51.100.1",
		Port:   443,
		Argument: model.Argument{
			Protocol: model.ProtocolAnyTLS,
			Method:   "old-method",
		},
	}
	seedTestServer(t, server)

	server.Name = "new"
	server.Hosts = "198.51.100.2"
	server.Argument.Method = "new-method"
	dns := recordDNS(t, func(tx *bolt.Tx) {
		got, err := GetServerByTicket(tx, ticket)
		if err != nil || got.Hosts != server.Hosts {
			t.Errorf("server during RemoveRecords has hosts %q, error %v, want %q", got.Hosts, err, server.Hosts)
		}
	})
	if err := RegisterServer(nil, server); err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}
	dns.assertDomains("198-51-100-1.example.org")
}

func TestRegisterServerManagedDNS(t *testing.T) {
	const ip = "198.51.100.1"
	tls := model.Argument{Protocol: model.ProtocolAnyTLS}
	explicitSNI := model.Argument{Protocol: model.ProtocolAnyTLS, Method: "sni=custom.example.net"}
	nonTLS := model.Argument{Protocol: protocol.ProtocolShadowsocks, Method: "aes-128-gcm"}
	for _, tt := range []struct {
		name       string
		oldHost    string
		newHost    string
		oldArg     model.Argument
		newArg     model.Argument
		sharedHost string
		wantDNS    []string
	}{
		{name: "same TLS IPv4", oldHost: ip, newHost: ip, oldArg: tls, newArg: model.Argument{Protocol: model.ProtocolAnyTLS, Method: "changed"}},
		{name: "changed TLS IPv4 only", oldHost: ip, newHost: "198.51.100.2", oldArg: tls, newArg: tls, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "TLS to non-TLS", oldHost: ip, newHost: ip, oldArg: tls, newArg: nonTLS, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "TLS to explicit SNI", oldHost: ip, newHost: ip, oldArg: tls, newArg: explicitSNI, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "non-TLS host and method change", oldHost: ip, newHost: "198.51.100.2", oldArg: nonTLS, newArg: model.Argument{Protocol: protocol.ProtocolShadowsocks, Method: "aes-256-gcm"}},
		{name: "shared IPv4", oldHost: ip, newHost: "198.51.100.2", oldArg: tls, newArg: nonTLS, sharedHost: ip},
		{name: "shared hostname", oldHost: ip, newHost: "198.51.100.2", oldArg: tls, newArg: nonTLS, sharedHost: "198.51.100.3,198-51-100-1.EXAMPLE.ORG."},
		{name: "custom host", oldHost: "ax.example.org", newHost: ip, oldArg: tls, newArg: nonTLS},
		{name: "uppercase absolute custom host", oldHost: "AX.EXAMPLE.ORG.", newHost: ip, oldArg: tls, newArg: nonTLS},
		{name: "apex", oldHost: "example.org", newHost: ip, oldArg: tls, newArg: nonTLS},
		{name: "IPv4-mapped IPv6", oldHost: "::ffff:198.51.100.1", newHost: ip, oldArg: tls, newArg: nonTLS},
		{name: "explicit SNI", oldHost: ip, newHost: "198.51.100.2", oldArg: explicitSNI, newArg: nonTLS},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetServerBuckets(t)
			server := model.Server{Ticket: "server", Hosts: tt.oldHost, Argument: tt.oldArg}
			seedTestServer(t, server)
			if tt.sharedHost != "" {
				seedTestServer(t, model.Server{Ticket: "shared", Hosts: tt.sharedHost, Argument: tls})
			}
			dns := recordDNS(t, nil)
			server.Hosts = tt.newHost
			server.Argument = tt.newArg
			if err := RegisterServer(nil, server); err != nil {
				t.Fatalf("RegisterServer: %v", err)
			}
			dns.assertDomains(tt.wantDNS...)
		})
	}
}

func TestRegisterServerRejectsInvalidTicket(t *testing.T) {
	const key = "server"
	server := model.Server{Ticket: key, Hosts: "198.51.100.1"}
	for _, name := range []string{"missing", "revoked", "user ticket"} {
		t.Run(name, func(t *testing.T) {
			resetServerBuckets(t)
			var wantTickets []string
			switch name {
			case "revoked":
				seedTestServer(t, server)
				if err := RevokeTicket(nil, key, "chat-a"); err != nil {
					t.Fatalf("RevokeTicket: %v", err)
				}
			case "user ticket":
				if _, err := SaveTicket(nil, key, model.TicketTypeUser, "chat-a"); err != nil {
					t.Fatalf("SaveTicket: %v", err)
				}
				wantTickets = []string{key}
			}
			if err := RegisterServer(nil, server); err == nil {
				t.Error("RegisterServer accepted an invalid server ticket")
			}
			if err := db.DB().View(func(tx *bolt.Tx) error {
				assertServerAndTicketKeys(t, tx, nil, wantTickets)
				return nil
			}); err != nil {
				t.Fatalf("read committed state: %v", err)
			}
		})
	}
}

func assertServerAndTicketKeys(t *testing.T, tx *bolt.Tx, servers, tickets []string) {
	t.Helper()
	for _, bucket := range []struct {
		name string
		want []string
	}{
		{model.BucketServer, servers},
		{model.BucketTicket, tickets},
	} {
		var got []string
		if bkt := tx.Bucket([]byte(bucket.name)); bkt != nil {
			if err := bkt.ForEach(func(k, _ []byte) error {
				got = append(got, string(k))
				return nil
			}); err != nil {
				t.Errorf("read %s keys: %v", bucket.name, err)
			}
		}
		if !slices.Equal(got, bucket.want) {
			t.Errorf("%s keys = %q, want %q", bucket.name, got, bucket.want)
		}
	}
}

func TestCleanInactiveServers(t *testing.T) {
	resetServerBuckets(t)
	conf := config.GetConfig()
	oldHost := conf.Host
	conf.Host = "example.org."
	t.Cleanup(func() { conf.Host = oldHost })
	const (
		ttl  = 35 * 24 * time.Hour
		chat = "chat-a"
	)
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	tls := model.Argument{Protocol: model.ProtocolAnyTLS}
	explicitSNI := model.Argument{Protocol: model.ProtocolAnyTLS, Method: "sni=custom.example.net"}
	nonTLS := model.Argument{Protocol: protocol.ProtocolShadowsocks}

	if err := db.DB().Update(func(tx *bolt.Tx) error {
		for _, fixture := range []struct {
			key, hosts string
			age        time.Duration
			arg        model.Argument
			ticketType model.TicketType
		}{
			{"inactive-server", "198.51.100.1", ttl, tls, model.TicketTypeServer},
			{"inactive-relay", "198.51.100.1", ttl + time.Hour, tls, model.TicketTypeRelay},
			{"inactive-shared", "198.51.100.2", ttl, tls, model.TicketTypeServer},
			{"fresh", "198.51.100.2", ttl - time.Nanosecond, tls, model.TicketTypeServer},
			{"orphan", "198.51.100.3", time.Hour, tls, model.TicketTypeINVALID},
			{"custom", "ax.example.org", ttl, tls, model.TicketTypeServer},
			{"ipv6-first", "2001:db8::1,198.51.100.4", ttl, tls, model.TicketTypeServer},
			{"non-tls", "198.51.100.5", ttl, nonTLS, model.TicketTypeServer},
			{"explicit-sni", "198.51.100.6", ttl, explicitSNI, model.TicketTypeServer},
		} {
			if fixture.ticketType != model.TicketTypeINVALID {
				if _, err := SaveTicket(tx, fixture.key, fixture.ticketType, chat); err != nil {
					return err
				}
			}
			if err := putTestServer(tx, model.Server{
				Ticket:   fixture.key,
				Name:     fixture.key,
				Hosts:    fixture.hosts,
				Argument: fixture.arg,
				LastSeen: now.Add(-fixture.age),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed servers and tickets: %v", err)
	}

	check := func(tx *bolt.Tx) {
		assertServerAndTicketKeys(t, tx, []string{"fresh"}, []string{"fresh"})
	}
	dns := recordDNS(t, check)
	chats, err := CleanInactiveServers(now, ttl)
	if err != nil {
		t.Fatalf("CleanInactiveServers: %v", err)
	}
	if !slices.Equal(chats, []string{chat}) {
		t.Errorf("chats to sync = %q, want [%q]", chats, chat)
	}
	dns.assertDomains("198-51-100-1.example.org", "198-51-100-3.example.org")
}

func TestCleanInactiveServersMissingBucketsAndCorruptRow(t *testing.T) {
	const ttl = 35 * 24 * time.Hour
	now := time.Now()
	for _, tt := range []struct {
		name        string
		orphan      bool
		corrupt     bool
		wantDNS     []string
		wantServers []string
	}{
		{name: "empty database"},
		{name: "missing ticket bucket", orphan: true, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "corrupt surviving server", corrupt: true, wantServers: []string{"corrupt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetServerBuckets(t)
			server := model.Server{
				Ticket:   "server",
				Hosts:    "198.51.100.1",
				Argument: model.Argument{Protocol: model.ProtocolAnyTLS},
				LastSeen: now,
			}
			if tt.corrupt {
				server.LastSeen = now.Add(-ttl)
				seedTestServer(t, server)
				if err := db.DB().Update(func(tx *bolt.Tx) error {
					return tx.Bucket([]byte(model.BucketServer)).Put([]byte("corrupt"), []byte("{broken"))
				}); err != nil {
					t.Fatalf("seed corrupt server: %v", err)
				}
			}
			if tt.orphan {
				if err := db.DB().Update(func(tx *bolt.Tx) error { return putTestServer(tx, server) }); err != nil {
					t.Fatalf("seed orphan: %v", err)
				}
			}
			dns := recordDNS(t, nil)
			chats, err := CleanInactiveServers(now, ttl)
			if err != nil {
				t.Fatalf("CleanInactiveServers: %v", err)
			}
			if !tt.corrupt && len(chats) != 0 {
				t.Errorf("chats to sync = %q, want none", chats)
			}
			dns.assertDomains(tt.wantDNS...)
			if err := db.DB().View(func(tx *bolt.Tx) error {
				assertServerAndTicketKeys(t, tx, tt.wantServers, nil)
				return nil
			}); err != nil {
				t.Fatalf("read committed state: %v", err)
			}
		})
	}
}

func TestRevokeTicketManagedDNS(t *testing.T) {
	const (
		key  = "revoked"
		ip   = "198.51.100.1"
		chat = "chat-a"
	)
	tls := model.Argument{Protocol: model.ProtocolAnyTLS}
	nonTLS := model.Argument{Protocol: protocol.ProtocolShadowsocks}
	for _, tt := range []struct {
		name        string
		ticketType  model.TicketType
		hosts       string
		arg         model.Argument
		sharedIP    bool
		wantServers []string
		wantTickets []string
		wantDNS     []string
	}{
		{name: "unused server IPv4", ticketType: model.TicketTypeServer, hosts: ip, arg: tls, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "unused relay IPv4", ticketType: model.TicketTypeRelay, hosts: ip, arg: tls, wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "shared IPv4", ticketType: model.TicketTypeServer, hosts: ip, arg: tls, sharedIP: true, wantServers: []string{"shared"}, wantTickets: []string{"shared"}},
		{name: "user ticket", ticketType: model.TicketTypeUser, hosts: ip, arg: tls, wantServers: []string{key}},
		{name: "unregistered server ticket", ticketType: model.TicketTypeServer},
		{name: "non-TLS", ticketType: model.TicketTypeServer, hosts: ip, arg: nonTLS},
		{name: "custom host", ticketType: model.TicketTypeServer, hosts: "ax.example.org", arg: tls},
		{name: "explicit SNI", ticketType: model.TicketTypeServer, hosts: ip, arg: model.Argument{Protocol: model.ProtocolAnyTLS, Method: "sni=custom.example.net"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetServerBuckets(t)
			if err := db.DB().Update(func(tx *bolt.Tx) error {
				if _, err := SaveTicket(tx, key, tt.ticketType, chat); err != nil {
					return err
				}
				if tt.hosts != "" {
					return putTestServer(tx, model.Server{Ticket: key, Hosts: tt.hosts, Argument: tt.arg})
				}
				return nil
			}); err != nil {
				t.Fatalf("seed server and ticket: %v", err)
			}
			if tt.sharedIP {
				seedTestServer(t, model.Server{Ticket: "shared", Hosts: ip, Argument: tls})
			}
			check := func(tx *bolt.Tx) {
				assertServerAndTicketKeys(t, tx, tt.wantServers, tt.wantTickets)
			}
			dns := recordDNS(t, check)
			if err := RevokeTicket(nil, key, chat); err != nil {
				t.Fatalf("RevokeTicket: %v", err)
			}
			dns.assertDomains(tt.wantDNS...)
			if err := db.DB().View(func(tx *bolt.Tx) error {
				check(tx)
				return nil
			}); err != nil {
				t.Fatalf("read committed state: %v", err)
			}
		})
	}
}

func TestRevokeTicketDNSFollowsTransactionCommit(t *testing.T) {
	const key = "revoked"
	rollback := errors.New("rollback revoke")
	for _, tt := range []struct {
		name     string
		abort    error
		wantKeys []string
		wantDNS  []string
	}{
		{name: "commit", wantDNS: []string{"198-51-100-1.example.org"}},
		{name: "rollback", abort: rollback, wantKeys: []string{key}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetServerBuckets(t)
			seedTestServer(t, model.Server{Ticket: key, Hosts: "198.51.100.1", Argument: model.Argument{Protocol: model.ProtocolAnyTLS}})
			dns := recordDNS(t, func(tx *bolt.Tx) {
				assertServerAndTicketKeys(t, tx, nil, nil)
			})
			if err := db.DB().Update(func(tx *bolt.Tx) error {
				if err := RevokeTicket(tx, key, "chat-a"); err != nil {
					return err
				}
				dns.assertDomains()
				return tt.abort
			}); !errors.Is(err, tt.abort) {
				t.Fatalf("update error = %v, want %v", err, tt.abort)
			}
			dns.assertDomains(tt.wantDNS...)
			if err := db.DB().View(func(tx *bolt.Tx) error {
				assertServerAndTicketKeys(t, tx, tt.wantKeys, tt.wantKeys)
				return nil
			}); err != nil {
				t.Fatalf("read committed state: %v", err)
			}
		})
	}
}

func TestRemoveUnusedRecordsRechecksAfterAssignment(t *testing.T) {
	resetServerBuckets(t)
	conf := config.GetConfig()
	oldHost := conf.Host
	conf.Host = "example.org."
	t.Cleanup(func() { conf.Host = oldHost })
	const (
		ip     = "198.51.100.1"
		domain = "198-51-100-1.example.org"
		key    = "new-server"
	)
	if _, err := SaveTicket(nil, key, model.TicketTypeServer, "chat-a"); err != nil {
		t.Fatalf("SaveTicket: %v", err)
	}
	assignStarted := make(chan struct{})
	releaseAssign := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseAssign) })
	defer release()
	dns := recordDNS(t, nil)
	dns.assign = func(ctx context.Context, gotDomain, gotIP string) error {
		if gotDomain != domain || gotIP != ip {
			t.Errorf("Assign(%q, %q), want (%q, %q)", gotDomain, gotIP, domain, ip)
		}
		close(assignStarted)
		select {
		case <-releaseAssign:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	assignDone := make(chan error, 1)
	go func() { assignDone <- AssignSubDomain(netip.MustParseAddr(ip)) }()
	select {
	case <-assignStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assignment")
	}

	cleanupStarted := make(chan struct{})
	cleanupDone := make(chan struct{})
	go func() {
		close(cleanupStarted)
		removeUnusedRecords([]string{domain})
		close(cleanupDone)
	}()
	<-cleanupStarted
	select {
	case <-cleanupDone:
		t.Error("DNS cleanup completed while assignment was still in progress")
	case <-time.After(20 * time.Millisecond):
	}
	if err := RegisterServer(nil, model.Server{Ticket: key, Hosts: ip, Argument: model.Argument{Protocol: model.ProtocolAnyTLS}}); err != nil {
		t.Errorf("RegisterServer: %v", err)
	}
	release()
	if err := <-assignDone; err != nil {
		t.Errorf("AssignSubDomain: %v", err)
	}
	select {
	case <-cleanupDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DNS cleanup")
	}
	dns.assertDomains()
}
