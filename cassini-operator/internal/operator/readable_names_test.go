package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// A meeting's file is called after its day, its title and the end of its id;
// a title is made safe for any file system Nextcloud syncs to.
func TestReadableMeetingNames(t *testing.T) {
	ref := meetingRef{ID: "01KX0MDJGYJ3F18818ZMYDHBCM", Format: meetingFormatOpus}
	for _, tc := range []struct {
		entry string
		short int
		want  string
	}{
		{`{"title":"Weekly standup","recordedAtLocal":"2026-11-29T19:23:00","recordedAtUtc":"2026-11-30T03:23:00Z"}`, 6, "2026-11-29 Weekly standup (YDHBCM).opus"},
		{`{"title":"Retro","dateLabel":"2026-10-01 09:00","createdAtUtc":"2026-10-02T00:00:00Z"}`, 8, "2026-10-01 Retro (ZMYDHBCM).opus"},
		{`{"title":"Q4: plan / budget?  <draft>","recordedAtUtc":"2026-12-01T10:00:00Z"}`, 6, "2026-12-01 Q4 plan budget draft (YDHBCM).opus"},
		{`{"title":"tabs\tand\nnewlines...  ","createdAtUtc":"2026-12-02T10:00:00Z"}`, 6, "2026-12-02 tabs and newlines (YDHBCM).opus"},
		{`{"title":"   ","createdAtUtc":"2026-12-03T10:00:00Z"}`, 0, "2026-12-03 Meeting (01KX0MDJGYJ3F18818ZMYDHBCM).opus"},
	} {
		if got := readableMeetingName(json.RawMessage(tc.entry), ref, tc.short); got != tc.want {
			t.Errorf("%s -> %q, want %q", tc.entry, got, tc.want)
		}
	}
	long := readableMeetingName(json.RawMessage(`{"title":"`+strings.Repeat("é", 200)+`","createdAtUtc":"2026-12-03T10:00:00Z"}`), meetingRef{ID: "JOB", Format: meetingFormatJSON}, 6)
	if want := "2026-12-03 " + strings.Repeat("é", readableTitleMax) + " (JOB).json"; long != want {
		t.Errorf("long title -> %q", long)
	}
	// Nextcloud refuses a name over 255 bytes: 80 characters of three bytes
	// each would pass it with the id end, so the title is cut by bytes too,
	// on a character. Emoji are dropped (MySQL without utf8mb4 refuses them).
	cjk := readableMeetingName(json.RawMessage(`{"title":"`+strings.Repeat("会議", 50)+`🎉","createdAtUtc":"2026-12-03T10:00:00Z"}`), ref, 0)
	if title := fileNameTitle(strings.Repeat("会議", 50) + "🎉"); len(title) > readableTitleMaxBytes || !utf8.ValidString(title) || strings.Contains(title, "🎉") {
		t.Errorf("CJK title -> %q (%d bytes)", title, len(title))
	}
	if len(cjk) > 255 {
		t.Errorf("CJK name is %d bytes: %q", len(cjk), cjk)
	}
	if got := fileNameTitle("Launch 🎉 party"); got != "Launch party" {
		t.Errorf("emoji title -> %q", got)
	}
	if got := readableMeetingName(json.RawMessage(`{"title":"x","createdAtUtc":"2026-12-03T10:00:00Z","cassiniNameDay":"2025-01-02"}`), ref, 6); got != "2025-01-02 x (YDHBCM).opus" {
		t.Errorf("fixed day -> %q", got)
	}
	if got := readableMeetingName(json.RawMessage(`{"title":"x"}`), ref, 6); !isoDatePrefix.MatchString(got) {
		t.Errorf("no date -> %q, want today's", got)
	}
}

// A first delivery takes the first free readable name. Someone else's file
// under it makes the id end longer; the meeting's own file from a run that
// stopped is reused; a file from before readable names is kept.
func TestFirstDeliveryChoosesAFreeName(t *testing.T) {
	files := newFakeNCFiles()
	srv := files.server(t)
	defer srv.Close()
	cfg := testExAppConfig(srv.URL)
	ctx := context.Background()
	ref := meetingRef{ID: "01KX0MDJGYJ3F18818ZMYDHBCM", Format: meetingFormatOpus}
	entry := json.RawMessage(`{"title":"Standup","createdAtUtc":"2026-12-01T10:00:00Z"}`)
	dir := ncRecordingsRoot + "/meetings/"
	head := []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	recording := func(jobID string) []byte {
		return oggStream(1, 255, head, opusTagsPacket("CASSINI_JOB_ID="+jobID), bytes.Repeat([]byte{1}, 100))
	}
	ours := func(_, jobID string) bool { return jobID == ref.ID }

	if got, err := cfg.firstDeliveryRemote(ctx, srv.Client(), entry, ref, ours); err != nil || got != dir+"2026-12-01 Standup (YDHBCM).opus" {
		t.Fatalf("free name: %q, %v", got, err)
	}
	files.files[dir+"2026-12-01 Standup (YDHBCM).opus"] = recording("SOMEONE")
	files.files[dir+"2026-12-01 Standup (ZMYDHBCM).opus"] = []byte("not a recording")
	twelve := dir + "2026-12-01 Standup (" + ref.ID[len(ref.ID)-12:] + ").opus"
	if got, err := cfg.firstDeliveryRemote(ctx, srv.Client(), entry, ref, ours); err != nil || got != twelve {
		t.Fatalf("taken names: %q, %v; want %q", got, err, twelve)
	}
	files.files[twelve] = recording(ref.ID)
	if got, err := cfg.firstDeliveryRemote(ctx, srv.Client(), entry, ref, ours); err != nil || got != twelve {
		t.Fatalf("its own file: %q, %v", got, err)
	}
	files.files[ref.legacyArchivePath()] = recording(ref.ID)
	if got, err := cfg.firstDeliveryRemote(ctx, srv.Client(), entry, ref, ours); err != nil || got != ref.legacyArchivePath() {
		t.Fatalf("a file from before readable names: %q, %v", got, err)
	}
}
