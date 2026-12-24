package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoteRetentionUsesPublishedDates(t *testing.T) {
	for _, tc := range []struct {
		name, created, recorded, recordedUTC, want, source string
		unpublished, legacy                                bool
	}{
		{name: "creation fallback", created: "2026-03-05T13:38:29Z", want: "2026-03-05T13:38:29Z", source: "createdAtUtc"},
		{name: "recording preferred", created: "2026-09-29T12:00:00Z", recorded: "2026-03-05T23:38:29", want: "2026-03-05T23:38:29Z", source: "recordedAtLocal"},
		{name: "upgrade existing job age", created: "2026-09-29T12:00:00Z", recorded: "2026-03-05T23:38:29", want: "2026-03-05T23:38:29Z", source: "recordedAtLocal", legacy: true},
		{name: "instant preferred", created: "2026-09-29T12:00:00Z", recorded: "2026-03-05T23:38:29", recordedUTC: "2026-03-05T22:38:29.000Z", want: "2026-03-05T22:38:29Z", source: "recordedAtUtc"},
		{name: "instant without label", created: "2026-09-29T12:00:00Z", recordedUTC: "2026-03-05T22:38:29Z", want: "2026-03-05T22:38:29Z", source: "recordedAtUtc"},
		{name: "upgrade existing job age to instant", created: "2026-09-29T12:00:00Z", recordedUTC: "2026-03-05T22:38:29.000Z", want: "2026-03-05T22:38:29Z", source: "recordedAtUtc", legacy: true},
		{name: "invalid instant", created: "2026-09-29T12:00:00Z", recorded: "2026-03-05T23:38:29", recordedUTC: "2026-03-05T23:38:29+01:00"},
		{name: "invalid recording date", created: "2026-09-29T12:00:00Z", recorded: "invalid"},
		{name: "invalid required creation", created: "invalid", recorded: "2026-03-05T12:00:00"},
		{name: "unpublished", created: "2026-03-05T12:00:00Z", unpublished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, close := newBareSealRuntime(t)
			defer close()
			ctx := context.Background()
			insertJob(t, rt.store.db, "m", "2026-09-29T12:00:00Z")
			state := "succeeded"
			if tc.unpublished {
				state = "failed"
			}
			if _, err := rt.store.db.Exec(`UPDATE job_attempts SET stage='done',state=?,record_finished_at='2026-09-29T12:00:00Z' WHERE job_id='m'`, state); err != nil {
				t.Fatal(err)
			}
			metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer metadata.Close()
			raw, _ := json.Marshal(map[string]string{"audioPath": "./meetings/m.opus", "createdAtUtc": tc.created, "recordedAtLocal": tc.recorded, "recordedAtUtc": tc.recordedUTC})
			if err := metadata.Put(ctx, 42, fileRef("m.opus"), raw); err != nil {
				t.Fatal(err)
			}
			service := &annotationService{rt: rt, exapp: ExAppConfig{meetingMetadata: metadata, sharePaths: &recordingSharePathCache{ownerNames: map[int64]string{42: "m.opus"}, ownerExpires: time.Now().Add(time.Hour)}}}
			if tc.legacy {
				if err := rt.store.adoptMeetingLifecycle(ctx, meetingLifecycle{Name: "m", Format: meetingFormatOpus, FileID: 42, Path: ncRecordingsRoot + "/meetings/m.opus", State: "active", Anchor: "2026-09-29T12:00:00Z", AnchorSource: "recording-completed"}); err != nil {
					t.Fatal(err)
				}
			}
			meetings, skipped, err := service.retentionInventory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(meetings) != 0 || len(skipped) != 1 || skipped[0].Decision != "keep" {
					t.Fatalf("unsafe inventory: %+v %+v", meetings, skipped)
				}
				return
			}
			if len(meetings) != 1 || len(skipped) != 0 || meetings[0].Anchor != tc.want || meetings[0].AnchorSource != tc.source {
				t.Fatalf("wrong published age: %+v %+v", meetings, skipped)
			}
			// Preview inventory is read-only, including legacy migration.
			before, exists, err := rt.store.meetingLifecycle(ctx, "m")
			if err != nil || exists != tc.legacy {
				t.Fatal(before, exists, err)
			}
			if tc.legacy && before.AnchorSource != "recording-completed" {
				t.Fatal("preview migrated lifecycle")
			}
			if _, err := service.reconcileRetentionInventory(ctx); err != nil {
				t.Fatal(err)
			}
			saved, _, err := rt.store.meetingLifecycle(ctx, "m")
			if err != nil || saved.Anchor != tc.want || saved.AnchorSource != tc.source || saved.CreatedAtUTC != tc.created || saved.RecordedAtLocal != tc.recorded || saved.RecordedAtUTC != tc.recordedUTC {
				t.Fatal(saved, err)
			}
			// A republish, or the recordedAtUtc backfill stamping the entry
			// with an instant, never moves an adopted age.
			if err := metadata.Put(ctx, 42, fileRef("m.opus"), json.RawMessage(`{"audioPath":"./meetings/m.opus","createdAtUtc":"2026-10-01T00:00:00Z","recordedAtUtc":"2026-01-01T00:00:00.000Z"}`)); err != nil {
				t.Fatal(err)
			}
			meetings, _, err = service.retentionInventory(ctx)
			if err != nil || len(meetings) != 1 || meetings[0].Anchor != tc.want || meetings[0].AnchorSource != tc.source {
				t.Fatal("republish reset age", meetings, err)
			}
			if _, err := service.reconcileRetentionInventory(ctx); err != nil {
				t.Fatal(err)
			}
			if again, _, err := rt.store.meetingLifecycle(ctx, "m"); err != nil || again != saved {
				t.Fatal("reconcile moved an adopted age", again, err)
			}
		})
	}
}

// A copy of a meeting's file made in Files carries the original's tags, so
// only its tags tie it to the meeting: it does not make the meeting
// ambiguous, and retention keeps managing the original.
func TestRetentionIgnoresACopyOnlyItsTagsTieToTheMeeting(t *testing.T) {
	rt, close := newBareSealRuntime(t)
	defer close()
	ctx := context.Background()
	insertJob(t, rt.store.db, "m", "2026-09-29T12:00:00Z")
	if _, err := rt.store.db.Exec(`UPDATE job_attempts SET stage='done',state='succeeded',record_finished_at='2026-09-29T12:00:00Z' WHERE job_id='m'`); err != nil {
		t.Fatal(err)
	}
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	raw, _ := json.Marshal(map[string]string{"audioPath": "./meetings/m.opus", "createdAtUtc": "2026-03-05T13:38:29Z"})
	if err := metadata.Put(ctx, 42, fileRef("m.opus"), raw); err != nil {
		t.Fatal(err)
	}
	archiveTagReads.Store(int64(43), archiveTagRead{ref: meetingRef{ID: "m", Format: meetingFormatOpus}, at: time.Now()})
	defer archiveTagReads.Delete(int64(43))
	names := map[int64]string{42: "m.opus", 43: "Copy of m.opus"}
	service := &annotationService{rt: rt, exapp: ExAppConfig{meetingMetadata: metadata, sharePaths: &recordingSharePathCache{ownerNames: names, ownerExpires: time.Now().Add(time.Hour)}}}
	meetings, skipped, err := service.retentionInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(meetings) != 1 || meetings[0].FileID != 42 || len(skipped) != 0 {
		t.Fatalf("inventory = %+v, skipped %+v", meetings, skipped)
	}
}

// Retention reads the ledger after listing the archive, so a meeting whose
// file was renamed in Files is managed at its current path, not failed as
// "identity changed" until the next sweep.
func TestRetentionSeesTheCurrentPathOfARenamedFile(t *testing.T) {
	rt, close := newBareSealRuntime(t)
	defer close()
	ctx := context.Background()
	if err := rt.store.adoptMeetingLifecycle(ctx, meetingLifecycle{Name: "m", Format: meetingFormatOpus, FileID: 42, Path: ncRecordingsRoot + "/meetings/m.opus", State: "active", Anchor: "2026-09-29T12:00:00Z", AnchorSource: "recording-completed"}); err != nil {
		t.Fatal(err)
	}
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	raw, _ := json.Marshal(map[string]string{"audioPath": "./meetings/m.opus", "createdAtUtc": "2026-09-29T12:00:00Z"})
	if err := metadata.Put(ctx, 42, fileRef("m.opus"), raw); err != nil {
		t.Fatal(err)
	}
	names := map[int64]string{42: "Renamed in Files.opus"}
	exapp := ExAppConfig{lifecycle: rt.store, meetingMetadata: metadata, sharePaths: &recordingSharePathCache{ownerNames: names, ownerExpires: time.Now().Add(time.Hour)}}
	service := &annotationService{rt: rt, exapp: exapp}
	meetings, _, err := service.retentionInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(meetings) != 1 || meetings[0].Path != ncRecordingsRoot+"/meetings/Renamed in Files.opus" {
		t.Fatalf("inventory = %+v", meetings)
	}
}

// The listing retention reads can be minutes old: a file renamed in Files
// since is looked up again by id before it is retired, not failed as
// missing at the path the ledger still has.
func TestRetentionRetiresAFileRenamedSinceItsListing(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"Renamed in Files.opus": 42}}
	rt, close := newBareSealRuntime(t)
	defer close()
	ctx := context.Background()
	rt.retention = newRetentionConfig(filepath.Join(t.TempDir(), "settings.json"))
	annotations, err := openAnnotationStore(filepath.Join(t.TempDir(), "annotations.db"), rt.logger)
	if err != nil {
		t.Fatal(err)
	}
	defer annotations.Close()
	rt.annotations = annotations
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), rt.logger)
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	rt.meetingMetadata = metadata
	search, err := openSearchStore(filepath.Join(t.TempDir(), "search.db"), rt.logger)
	if err != nil {
		t.Fatal(err)
	}
	defer search.Close()
	rt.searchStore = search
	insertJob(t, rt.store.db, "m", nowUTCString())
	if _, err := rt.store.db.Exec(`UPDATE jobs SET stage='done',state='succeeded' WHERE id='m'`); err != nil {
		t.Fatal(err)
	}
	m := meetingLifecycle{Name: "m", Format: meetingFormatOpus, FileID: 42, Path: ncRecordingsRoot + "/meetings/m.opus", State: "active", Anchor: "2020-01-01T00:00:00Z", CreatedAtUTC: "2020-01-01T00:00:00Z", AnchorSource: "createdAtUtc"}
	if err := rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	srv := archive.server(t)
	cfg := testExAppConfig(srv.URL)
	cfg.lifecycle = rt.store
	cfg.sharePaths.ownerNames = map[int64]string{42: "m.opus"}
	cfg.sharePaths.ownerExpires = time.Now().Add(time.Hour)
	service := &annotationService{rt: rt, exapp: cfg, client: srv.Client()}
	if err := service.prepareRemoteRetention(ctx, m, "retire", rt.retention.settings.Revision); err != nil {
		t.Fatal(err)
	}
	got, _, err := rt.store.meetingLifecycle(ctx, "m")
	if err != nil || got.State != "retired" {
		t.Fatalf("lifecycle = %+v, %v", got, err)
	}
	if fmt.Sprint(archive.deleted) != "[Renamed in Files.opus]" {
		t.Fatalf("deleted = %v", archive.deleted)
	}
}
