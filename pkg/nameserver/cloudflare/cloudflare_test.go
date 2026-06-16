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
	records    []cloudflarego.DNSRecord
	deleteErr  error
	deleteWait time.Duration
	mu         sync.Mutex
	deletedIDs []string
}

func (api *fakeCloudflareAPI) ZoneIDByName(zoneName string) (string, error) {
	return "zone-id", nil
}

func (api *fakeCloudflareAPI) DNSRecords(ctx context.Context, zoneID string, rr cloudflarego.DNSRecord) ([]cloudflarego.DNSRecord, error) {
	return api.records, nil
}

func (api *fakeCloudflareAPI) DeleteDNSRecord(ctx context.Context, zoneID, recordID string) error {
	time.Sleep(api.deleteWait)
	api.mu.Lock()
	defer api.mu.Unlock()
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
