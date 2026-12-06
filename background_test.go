package main

import (
	"bytes"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/config"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/service"
	jsoniter "github.com/json-iterator/go"
	bolt "go.etcd.io/bbolt"
)

func setupBackgroundTestDB(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LISA_CONFIG", dir)
	config.GetConfig()
	_ = db.DB().Close()
	db.InitDB(dir)
	t.Cleanup(func() {
		_ = db.DB().Close()
	})
}

func TestExpireCleanOnceSyncsAfterCommit(t *testing.T) {
	setupBackgroundTestDB(t)

	const (
		bucket   = "expire-clean-test"
		chat     = "chat-a"
		keyCount = 256
	)
	expired := bytes.Repeat([]byte{'e'}, 256)
	retained := bytes.Repeat([]byte{'r'}, 256)

	if err := db.DB().Update(func(tx *bolt.Tx) error {
		bkt, err := tx.CreateBucketIfNotExists([]byte(bucket))
		if err != nil {
			return err
		}
		for i := range keyCount {
			value := retained
			if i%2 == 0 {
				value = expired
			}
			if err := bkt.Put([]byte(fmt.Sprintf("key-%03d", i)), value); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}
	if err := db.DB().View(func(tx *bolt.Tx) error {
		if pages := tx.Bucket([]byte(bucket)).Stats().LeafPageN; pages < 2 {
			t.Errorf("seeded bucket uses %d leaf pages, want at least 2", pages)
		}
		return nil
	}); err != nil {
		t.Fatalf("check seed pages: %v", err)
	}

	var syncCalls atomic.Int32
	reqSyncPassagesByChatIdentifier = func(tx *bolt.Tx, chatIdentifier string, includeRelay bool) error {
		syncCalls.Add(1)
		if chatIdentifier != chat {
			t.Fatalf("chatIdentifier = %q, want %q", chatIdentifier, chat)
		}
		if !includeRelay {
			t.Fatal("includeRelay = false, want true")
		}
		return db.DB().View(func(tx *bolt.Tx) error {
			bkt := tx.Bucket([]byte(bucket))
			for i := range keyCount {
				key := fmt.Sprintf("key-%03d", i)
				present := bkt.Get([]byte(key)) != nil
				if want := i%2 != 0; present != want {
					t.Errorf("key %q present during sync = %t, want %t", key, present, want)
				}
			}
			return nil
		})
	}
	t.Cleanup(func() { reqSyncPassagesByChatIdentifier = serviceReqSyncPassagesByChatIdentifier })

	err := expireCleanOnce(bucket, time.Now(), func(tx *bolt.Tx, b []byte, now time.Time) (bool, []string) {
		if bytes.Equal(b, expired) {
			return true, []string{chat}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("expireCleanOnce: %v", err)
	}

	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1", got)
	}
}

func TestExpireCleanOncePreservesNonUserAndNonExpiringTickets(t *testing.T) {
	setupBackgroundTestDB(t)
	now := time.Now()
	expired := now.Add(-8 * 24 * time.Hour)
	const expiredUser = "expired-user"
	tickets := []model.Ticket{
		{Ticket: "expired-server", Type: model.TicketTypeServer, ExpireAt: expired},
		{Ticket: "legacy-server", Type: model.TicketTypeServer},
		{Ticket: "zero-expiry-user", Type: model.TicketTypeUser},
		{Ticket: expiredUser, Type: model.TicketTypeUser, ExpireAt: expired, ChatIdentifier: "chat-a"},
	}
	if err := db.DB().Update(func(tx *bolt.Tx) error {
		bkt, err := tx.CreateBucketIfNotExists([]byte(model.BucketTicket))
		if err != nil {
			return err
		}
		for _, ticket := range tickets {
			b, err := jsoniter.Marshal(ticket)
			if err != nil {
				return err
			}
			if err := bkt.Put([]byte(ticket.Ticket), b); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed tickets: %v", err)
	}
	var synced []string
	reqSyncPassagesByChatIdentifier = func(_ *bolt.Tx, chat string, _ bool) error {
		synced = append(synced, chat)
		return nil
	}
	t.Cleanup(func() { reqSyncPassagesByChatIdentifier = serviceReqSyncPassagesByChatIdentifier })
	if err := expireCleanOnce(model.BucketTicket, now, cleanExpiredUserTicket); err != nil {
		t.Fatalf("expireCleanOnce: %v", err)
	}
	if len(synced) != 1 || synced[0] != "chat-a" {
		t.Errorf("synced chats = %q, want [chat-a]", synced)
	}
	if err := db.DB().View(func(tx *bolt.Tx) error {
		bkt := tx.Bucket([]byte(model.BucketTicket))
		for _, ticket := range tickets {
			present := bkt.Get([]byte(ticket.Ticket)) != nil
			if want := ticket.Ticket != expiredUser; present != want {
				t.Errorf("ticket %q present = %t, want %t", ticket.Ticket, present, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read tickets: %v", err)
	}
}

func TestCleanInactiveServersOnceDeletesAtomicallyAndSyncsAfterCommit(t *testing.T) {
	setupBackgroundTestDB(t)

	const chat = "chat-a"
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	servers := []struct {
		key        string
		lastSeen   time.Time
		hasTicket  bool
		wantExists bool
	}{
		{key: "inactive", lastSeen: now.Add(-35 * 24 * time.Hour), hasTicket: true},
		{key: "fresh", lastSeen: now.Add(-34 * 24 * time.Hour), hasTicket: true, wantExists: true},
		{key: "orphan", lastSeen: now},
	}
	if err := db.DB().Update(func(tx *bolt.Tx) error {
		bkt, err := tx.CreateBucketIfNotExists([]byte(model.BucketServer))
		if err != nil {
			return err
		}
		for _, fixture := range servers {
			b, err := jsoniter.Marshal(model.Server{Ticket: fixture.key, LastSeen: fixture.lastSeen})
			if err != nil {
				return err
			}
			if err := bkt.Put([]byte(fixture.key), b); err != nil {
				return err
			}
			if fixture.hasTicket {
				if _, err := service.SaveTicket(tx, fixture.key, model.TicketTypeServer, chat); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed servers and tickets: %v", err)
	}

	var syncCalls int
	reqSyncPassagesByChatIdentifier = func(tx *bolt.Tx, chatIdentifier string, includeRelay bool) error {
		syncCalls++
		if tx != nil || chatIdentifier != chat || !includeRelay {
			t.Errorf("sync called with tx=%v, chat=%q, includeRelay=%t", tx, chatIdentifier, includeRelay)
		}
		return db.DB().View(func(tx *bolt.Tx) error {
			for _, bucket := range []string{model.BucketServer, model.BucketTicket} {
				for _, fixture := range servers {
					got := tx.Bucket([]byte(bucket)).Get([]byte(fixture.key)) != nil
					if got != fixture.wantExists {
						t.Errorf("%s key %q present during sync = %t, want %t", bucket, fixture.key, got, fixture.wantExists)
					}
				}
			}
			return nil
		})
	}
	t.Cleanup(func() { reqSyncPassagesByChatIdentifier = serviceReqSyncPassagesByChatIdentifier })

	if err := cleanInactiveServersOnce(now); err != nil {
		t.Fatalf("cleanInactiveServersOnce: %v", err)
	}
	if syncCalls != 1 {
		t.Fatalf("sync calls = %d, want 1", syncCalls)
	}
}

func TestTickUpdateOnceLimitsWorkers(t *testing.T) {
	setupBackgroundTestDB(t)

	const bucket = "tick-update-test"
	if err := db.DB().Update(func(tx *bolt.Tx) error {
		bkt, err := tx.CreateBucketIfNotExists([]byte(bucket))
		if err != nil {
			return err
		}
		for i := byte(0); i < 12; i++ {
			if err := bkt.Put([]byte{i}, []byte("value")); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	oldLimit := tickUpdateWorkerLimit
	tickUpdateWorkerLimit = 2
	t.Cleanup(func() { tickUpdateWorkerLimit = oldLimit })

	var current atomic.Int32
	var maxSeen atomic.Int32
	var calls atomic.Int32

	err := tickUpdateOnce(bucket, time.Now(), func(b []byte, now time.Time) func(*bolt.Tx, []byte) []byte {
		calls.Add(1)
		nowRunning := current.Add(1)
		for {
			maxRunning := maxSeen.Load()
			if nowRunning <= maxRunning || maxSeen.CompareAndSwap(maxRunning, nowRunning) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		current.Add(-1)
		return nil
	})
	if err != nil {
		t.Fatalf("tickUpdateOnce: %v", err)
	}

	if got := calls.Load(); got != 12 {
		t.Fatalf("worker calls = %d, want 12", got)
	}
	if got := maxSeen.Load(); got > 2 {
		t.Fatalf("max concurrent workers = %d, want <= 2", got)
	}
}
