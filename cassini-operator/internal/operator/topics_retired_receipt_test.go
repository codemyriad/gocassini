package operator

import (
	"context"
	"fmt"
	"testing"
)

// A single receipt that only says why its meeting went away names a meeting
// that is gone: the vanished pass does not count it. Any other single
// receipt still counts.
func TestTopicsStoredMeetingNamesSkipRetiredReceipts(t *testing.T) {
	s, _ := newTopicsTestService(t)
	for i, response := range [][]byte{
		retiredReceipt(meetingRetireReasonDeleted),
		retiredReceipt(meetingRetireReasonExpired),
		[]byte(`{"verdict":"rejected"}`),
	} {
		if _, err := s.store.db.Exec(`INSERT INTO topic_receipt(caller,request_id,request_hash,opus_name,response,created_at) VALUES('alice',?,'h',?,?,1)`,
			fmt.Sprintf("r%d", i), fmt.Sprintf("m%d.opus", i), response); err != nil {
			t.Fatal(err)
		}
	}
	names, err := s.storedMeetingNames(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(names) != "[m2.opus]" {
		t.Fatalf("stored meeting names: %v", names)
	}
}

func TestRetiredReceiptNamesTheReason(t *testing.T) {
	for reason, want := range map[string]string{
		meetingRetireReasonDeleted: `{"deleted":true}`,
		meetingRetireReasonExpired: `{"expired":true}`,
	} {
		if got := string(retiredReceipt(reason)); got != want {
			t.Errorf("retiredReceipt(%q) = %s, want %s", reason, got, want)
		}
	}
}
