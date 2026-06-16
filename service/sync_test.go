package service

import (
	"context"
	"testing"
	"time"

	"github.com/boltdb/bolt"
	"github.com/daeuniverse/softwind/protocol"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/manager"
	"github.com/e14914c0-6759-480d-be89-66b7b7676451/SweetLisa/model"
)

func TestServerSyncBoxCloseStopsBackgrounds(t *testing.T) {
	box := NewServerSyncBox()

	syncDone := make(chan struct{})
	go func() {
		box.SyncBackground()
		close(syncDone)
	}()

	cleanDone := make(chan struct{})
	go func() {
		box.CleanBackground()
		close(cleanDone)
	}()

	if err := box.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := box.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	select {
	case <-syncDone:
	case <-time.After(time.Second):
		t.Fatal("SyncBackground did not stop after Close")
	}

	select {
	case <-cleanDone:
	case <-time.After(time.Second):
		t.Fatal("CleanBackground did not stop after Close")
	}
}

func TestServerSyncBoxCloseDoesNotStartQueuedSync(t *testing.T) {
	const (
		queuedTicket   = "sync-close-queued"
		existingTicket = "sync-close-existing"
		testProtocol   = protocol.Protocol("sync-close-test")
	)

	syncStarted := make(chan struct{}, 1)

	box := NewServerSyncBox()
	box.getServerByTicket = func(_ *bolt.Tx, ticket string) (model.Server, error) {
		return model.Server{
			Ticket: ticket,
			Name:   "sync close test",
			Hosts:  "127.0.0.1",
			Port:   443,
			Argument: model.Argument{
				Protocol: testProtocol,
			},
		}, nil
	}
	box.getPassagesByServer = func(_ *bolt.Tx, _ string) []model.Passage {
		return nil
	}
	box.newManager = func(manager.Dialer, manager.ManageArgument) (manager.Manager, error) {
		return blockingSyncManager{started: syncStarted}, nil
	}
	queued := make(chan struct{}, 1)
	queued <- struct{}{}
	box.box[queuedTicket] = queued
	box.waitingSync <- struct{}{}

	closeInCancel := make(chan struct{})
	releaseCancel := make(chan struct{})
	box.syncCancel[existingTicket] = func() {
		close(closeInCancel)
		<-releaseCancel
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- box.Close()
	}()

	select {
	case <-closeInCancel:
	case <-time.After(time.Second):
		t.Fatal("Close did not start canceling existing sync")
	}

	syncDone := make(chan struct{})
	go func() {
		box.SyncBackground()
		close(syncDone)
	}()

	if !serverSyncBoxClosed(box.closed) {
		waitForCondition(t, time.Second, "SyncBackground did not consume queued request", func() bool {
			return len(box.waitingSync) == 0
		})
	}

	close(releaseCancel)
	if err := waitForClose(t, closeDone); err != nil {
		t.Fatalf("Close: %v", err)
	}

	select {
	case <-syncStarted:
		cancelSyncForTicket(box, queuedTicket)
		waitForSyncBackground(t, syncDone)
		t.Fatal("SyncBackground started a queued sync after Close began")
	case <-syncDone:
	case <-time.After(time.Second):
		cancelSyncForTicket(box, queuedTicket)
		t.Fatal("SyncBackground did not stop after Close")
	}
}

type blockingSyncManager struct {
	started chan<- struct{}
}

func (m blockingSyncManager) Ping(context.Context) (*model.PingResp, error) {
	return nil, nil
}

func (m blockingSyncManager) SyncPassages(ctx context.Context, _ []model.Passage) error {
	select {
	case m.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func serverSyncBoxClosed(closed <-chan struct{}) bool {
	select {
	case <-closed:
		return true
	default:
		return false
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, failure string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(failure)
}

func waitForClose(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Close did not return")
		return nil
	}
}

func cancelSyncForTicket(box *ServerSyncBox, ticket string) {
	box.mu.Lock()
	cancel := box.syncCancel[ticket]
	box.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func waitForSyncBackground(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SyncBackground did not stop after canceling queued sync")
	}
}
