package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/boltdb/bolt"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/db"
)

func setupBackgroundTestDB(t *testing.T) {
	t.Helper()
	db.InitDB(t.TempDir())
	t.Cleanup(func() {
		_ = db.DB().Close()
	})
}

func TestExpireCleanOnceSyncsAfterCommit(t *testing.T) {
	if raceEnabled {
		t.Skip("bolt v1.3.1 trips checkptr under -race on this toolchain")
	}
	setupBackgroundTestDB(t)

	const (
		bucket = "expire-clean-test"
		key    = "expired-key"
		chat   = "chat-a"
	)

	if err := db.DB().Update(func(tx *bolt.Tx) error {
		bkt, err := tx.CreateBucketIfNotExists([]byte(bucket))
		if err != nil {
			return err
		}
		return bkt.Put([]byte(key), []byte("expired"))
	}); err != nil {
		t.Fatalf("seed bucket: %v", err)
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
			if b := tx.Bucket([]byte(bucket)).Get([]byte(key)); b != nil {
				t.Fatal("sync ran before expired key deletion committed")
			}
			return nil
		})
	}
	t.Cleanup(func() { reqSyncPassagesByChatIdentifier = serviceReqSyncPassagesByChatIdentifier })

	err := expireCleanOnce(bucket, time.Now(), func(tx *bolt.Tx, b []byte, now time.Time) (bool, []string) {
		return true, []string{chat}
	})
	if err != nil {
		t.Fatalf("expireCleanOnce: %v", err)
	}

	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1", got)
	}
}

func TestTickUpdateOnceLimitsWorkers(t *testing.T) {
	if raceEnabled {
		t.Skip("bolt v1.3.1 trips checkptr under -race on this toolchain")
	}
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
