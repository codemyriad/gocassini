package operator

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

// A file name of the form <id>.<ext> reads back as the meeting it was
// written from, whatever the id is made of: historical export ids carry dots
// and colons.
func TestMeetingRefFileNameRoundTrips(t *testing.T) {
	for _, ref := range []meetingRef{
		{ID: "01M8PSRZG4SYS2FM9HCKYVZ885", Format: meetingFormatOpus},
		{ID: "01M8PSRZG4SYS2FM9HCKYVZ885", Format: meetingFormatJSON},
		{ID: "2026-03-11T10:00:00.weekly", Format: meetingFormatOpus},
	} {
		got, ok := meetingRefFromFileName(ref.fileName())
		if !ok || got != ref {
			t.Fatalf("meetingRefFromFileName(%q) = %+v, %v; want %+v", ref.fileName(), got, ok, ref)
		}
	}
}

func TestMeetingRefFromFileNameRefusesWhatIsNotAMeetingFile(t *testing.T) {
	for _, name := range []string{"", ".opus", ".json", "a/b.opus", "/a.opus", "notes.txt", "talk.mp3", "a.opus.bak"} {
		if ref, ok := meetingRefFromFileName(name); ok {
			t.Errorf("meetingRefFromFileName(%q) = %+v, want refused", name, ref)
		}
		if id := meetingIDFromFileName(name); id != "" {
			t.Errorf("meetingIDFromFileName(%q) = %q, want empty", name, id)
		}
	}
}

// The lifecycle ledger is keyed by id (migration 0032): one key per meeting,
// whatever its format. Stores still keyed by file name try the recording
// first, then the transcript.
func TestKeysForIDFollowEachStoresKeying(t *testing.T) {
	if got := lifecycleKeysForID("JOB1"); !reflect.DeepEqual(got, []string{"JOB1"}) {
		t.Fatalf("lifecycleKeysForID = %v", got)
	}
	for _, bad := range []string{"", "a/b", ".."} {
		if got := lifecycleKeysForID(bad); got != nil {
			t.Fatalf("lifecycleKeysForID(%q) = %v, want none", bad, got)
		}
	}
	if got := (meetingRef{ID: "JOB1", Format: meetingFormatJSON}).lifecycleKey(); got != "JOB1" {
		t.Fatalf("lifecycleKey = %q", got)
	}
	if got := keysForIDs([]string{"A", "B"}, metadataKeysForID); !reflect.DeepEqual(got, []string{"A.opus", "A.json", "B.opus", "B.json"}) {
		t.Fatalf("keysForIDs = %v", got)
	}
}

func TestMeetingFormatSetsContentType(t *testing.T) {
	if got := meetingContentType("CassiniRecordings/meetings/x.json"); got != "application/json" {
		t.Fatalf("json content type = %q", got)
	}
	if got := meetingContentType("CassiniRecordings/meetings/x.opus"); got != ncRecordingsContentType {
		t.Fatalf("opus content type = %q", got)
	}
}

// Only a recording has speakers to edit. A transcript-only meeting used to
// come back with its whole file name as the job id.
func TestSpeakerJobIDIsARecordingsJob(t *testing.T) {
	if got := speakerJobID("JOB1.opus"); got != "JOB1" {
		t.Fatalf("speakerJobID(JOB1.opus) = %q", got)
	}
	for _, name := range []string{"JOB1.json", "JOB1", "notes.txt"} {
		if got := speakerJobID(name); got != "" {
			t.Fatalf("speakerJobID(%q) = %q, want empty", name, got)
		}
	}
}

func TestIsSealedAssetForMatchesOnlyThatJobsMeetingFile(t *testing.T) {
	for asset, want := range map[string]bool{
		"meetings/JOB1.opus":       true,
		"meetings/JOB1.json":       true,
		"meetings/JOB2.opus":       false,
		"other/JOB1.opus":          false,
		"meetings/sub/JOB1.opus":   false,
		"meetings/JOB1.opus.extra": false,
	} {
		if got := isSealedAssetFor(asset, "JOB1"); got != want {
			t.Errorf("isSealedAssetFor(%q, JOB1) = %v, want %v", asset, got, want)
		}
	}
}

// A meeting is retired by id: its tombstone answers whatever the format, an active row does not, and a malformed id is refused rather than read
// as "not retired".
func TestMeetingNotRetiredByIDReadsEitherFormat(t *testing.T) {
	jobs, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	for name, row := range map[string][3]string{"GONE": {"json", "retired", meetingRetireReasonDeleted}, "LIVE": {"opus", "active", ""}} {
		if _, err := jobs.db.Exec(`INSERT INTO meeting_lifecycle(name,format,file_id,document_path,state,age_anchor,anchor_source,created_at_utc,recorded_at_local,reason)
VALUES(?,?,?,?,?,'2026-01-01T00:00:00Z','test','','',?)`, name, row[0], testMeetingFileID(name), ncRecordingsRoot+"/meetings/"+name+"."+row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	cfg := ExAppConfig{lifecycle: jobs}
	ctx := context.Background()
	if err := cfg.meetingNotRetiredByID(ctx, "GONE"); !errors.Is(err, errMeetingRetired) {
		t.Fatalf("GONE: %v, want errMeetingRetired", err)
	}
	if got := cfg.retiredMeetingReasonByID(ctx, "GONE"); got != meetingRetireReasonDeleted {
		t.Fatalf("GONE reason = %q", got)
	}
	for _, id := range []string{"LIVE", "NEVER"} {
		if err := cfg.meetingNotRetiredByID(ctx, id); err != nil {
			t.Fatalf("%s: %v, want served", id, err)
		}
	}
	for _, id := range []string{"", "a/b"} {
		if err := cfg.meetingNotRetiredByID(ctx, id); err == nil || errors.Is(err, errMeetingRetired) {
			t.Fatalf("%q: %v, want an invalid-name error", id, err)
		}
	}
}
