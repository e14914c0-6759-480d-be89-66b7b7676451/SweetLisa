package cloudflare

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	cloudflarego "github.com/cloudflare/cloudflare-go"
)

type fakeCloudflareAPI struct {
	records          []cloudflarego.DNSRecord
	deleteErr        error
	deleteWait       time.Duration
	deleteBlock      <-chan struct{}
	deleteEnter      chan<- struct{}
	mu               sync.Mutex
	deletedIDs       []string
	activeDeletes    int
	maxActiveDeletes int
}

func (api *fakeCloudflareAPI) ZoneIDByName(zoneName string) (string, error) {
	return "zone-id", nil
}

func (api *fakeCloudflareAPI) DNSRecords(ctx context.Context, zoneID string, rr cloudflarego.DNSRecord) ([]cloudflarego.DNSRecord, error) {
	return api.records, nil
}

func (api *fakeCloudflareAPI) DeleteDNSRecord(ctx context.Context, zoneID, recordID string) error {
	api.mu.Lock()
	api.activeDeletes++
	if api.activeDeletes > api.maxActiveDeletes {
		api.maxActiveDeletes = api.activeDeletes
	}
	api.mu.Unlock()

	if api.deleteEnter != nil {
		api.deleteEnter <- struct{}{}
	}
	if api.deleteWait > 0 {
		time.Sleep(api.deleteWait)
	}
	if api.deleteBlock != nil {
		select {
		case <-api.deleteBlock:
		case <-ctx.Done():
			api.mu.Lock()
			api.activeDeletes--
			api.mu.Unlock()
			return ctx.Err()
		}
	}

	api.mu.Lock()
	defer api.mu.Unlock()
	api.activeDeletes--
	api.deletedIDs = append(api.deletedIDs, recordID)
	return api.deleteErr
}

func (api *fakeCloudflareAPI) UpdateDNSRecord(ctx context.Context, zoneID, recordID string, rr cloudflarego.DNSRecord) error {
	return nil
}

func (api *fakeCloudflareAPI) CreateDNSRecord(ctx context.Context, zoneID string, rr cloudflarego.DNSRecord) (*cloudflarego.DNSRecordResponse, error) {
	return &cloudflarego.DNSRecordResponse{}, nil
}

func TestRemoveRecordsWaitsForDeletesAndReturnsDeleteError(t *testing.T) {
	wantErr := errors.New("delete failed")
	api := &fakeCloudflareAPI{
		records: []cloudflarego.DNSRecord{
			{ID: "record-a"},
			{ID: "record-b"},
		},
		deleteErr:  wantErr,
		deleteWait: 10 * time.Millisecond,
	}
	cf := &Cloudflare{api: api}

	err := cf.RemoveRecords(context.Background(), "node.example.org")
	if !errors.Is(err, wantErr) {
		t.Fatalf("RemoveRecords error = %v, want %v", err, wantErr)
	}

	wantDeleted := []string{"record-a", "record-b"}
	sort.Strings(api.deletedIDs)
	if !reflect.DeepEqual(api.deletedIDs, wantDeleted) {
		t.Fatalf("deleted IDs = %v, want %v", api.deletedIDs, wantDeleted)
	}
}

func TestRemoveRecordsLimitsConcurrentDeletes(t *testing.T) {
	const deleteLimit = 8

	records := make([]cloudflarego.DNSRecord, 24)
	for i := range records {
		records[i] = cloudflarego.DNSRecord{ID: string(rune('a' + i))}
	}

	deleteBlock := make(chan struct{})
	deleteEnter := make(chan struct{}, len(records))
	api := &fakeCloudflareAPI{
		records:     records,
		deleteBlock: deleteBlock,
		deleteEnter: deleteEnter,
	}
	cf := &Cloudflare{api: api}

	done := make(chan error, 1)
	go func() {
		done <- cf.RemoveRecords(context.Background(), "node.example.org")
	}()

	for i := 0; i < deleteLimit; i++ {
		select {
		case <-deleteEnter:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for delete %d to start", i+1)
		}
	}
	time.Sleep(20 * time.Millisecond)
	close(deleteBlock)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RemoveRecords error = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for RemoveRecords")
	}

	api.mu.Lock()
	maxActiveDeletes := api.maxActiveDeletes
	api.mu.Unlock()
	if maxActiveDeletes > deleteLimit {
		t.Fatalf("max active deletes = %d, want <= %d", maxActiveDeletes, deleteLimit)
	}

	api.mu.Lock()
	deletedCount := len(api.deletedIDs)
	api.mu.Unlock()
	if deletedCount != len(records) {
		t.Fatalf("deleted record count = %d, want %d", deletedCount, len(records))
	}
}
