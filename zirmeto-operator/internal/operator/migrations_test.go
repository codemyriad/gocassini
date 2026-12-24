package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestMigrationsRunContiguouslyThroughSpeakerEdits: loadMigrations refuses a
// gap or a reused version, and the speaker edits come after the media
// cleanup, whatever numbers the two end up with.
func TestMigrationsRunContiguouslyThroughSpeakerEdits(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "speaker_edits")
	if at < 1 || migrations[at-1].Name != "media_cleanup" {
		t.Fatalf("speaker_edits is at %d, want it right after media_cleanup", at)
	}
}

// migrationIndex finds a migration by name, so a test about one migration does
// not break each time another is added after it. -1 when there is none.
func migrationIndex(migrations []migration, name string) int {
	for i, m := range migrations {
		if m.Name == name {
			return i
		}
	}
	return -1
}

// TestLatestNamesTheNewestMigration: two branches that each add a migration
// take the same number without touching the same file, so git merges them
// cleanly and only startup fails. migrations/LATEST names the newest one, so
// both branches edit its one line and the clash is a merge conflict instead.
func TestLatestNamesTheNewestMigration(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	latest, err := os.ReadFile(filepath.Join("migrations", "LATEST"))
	if err != nil {
		t.Fatalf("read migrations/LATEST: %v", err)
	}
	newest := migrations[len(migrations)-1]
	if got, want := strings.TrimSpace(string(latest)), fmt.Sprintf("%04d_%s", newest.Version, newest.Name); got != want {
		t.Fatalf("migrations/LATEST = %q, want %q; after a conflict here, number your migrations after main's and write the newest one here", got, want)
	}
}

// TestEnsureSchemaRejectsAMigrationAppliedUnderAnotherName: a database that ran
// a branch's migration under a number main later gave to another migration
// must not take main's migration as applied and skip it.
func TestEnsureSchemaRejectsAMigrationAppliedUnderAnotherName(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "import_jobs")
	if at < 0 {
		t.Fatal("no import_jobs migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	if _, err := store.db.Exec(`UPDATE schema_migrations SET name = 'attempt_models' WHERE version = ?`, migrations[at].Version); err != nil {
		t.Fatalf("rename applied migration: %v", err)
	}

	want := fmt.Sprintf(`migration %04d was applied as "attempt_models" but this build names it "import_jobs"`, migrations[at].Version)
	if err := store.ensureSchema(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ensureSchema() error = %v, want %q", err, want)
	}
	if err := store.migrateDownTo(0); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("migrateDownTo(0) error = %v, want %q", err, want)
	}
}

// TestMigrateDownRemovesSpeakerEditsAndUpRestoresThem: a rollback to the last
// release must leave job_attempts as that release reads it, and the speaker
// edits must come back on re-upgrade.
func TestMigrateDownRemovesSpeakerEditsAndUpRestoresThem(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "speaker_edits")
	if at < 0 {
		t.Fatal("no speaker_edits migration")
	}
	speakerEdits := migrations[at]
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	seedJobRow(t, store.db, seededJobRow{ID: "kept", Stage: "done", State: "succeeded", CreatedAt: "2026-10-01T10:00:00Z"})

	if err := store.migrateDownTo(speakerEdits.Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", speakerEdits.Version-1, err)
	}
	for _, table := range []string{"speaker_edits", "speaker_split_turns"} {
		if sqliteTableExists(t, store.db, table) {
			t.Fatalf("%s survived the down migration", table)
		}
	}
	if _, err := store.db.Exec(`SELECT speaker_edits_json FROM job_attempts`); err == nil {
		t.Fatal("job_attempts.speaker_edits_json survived the down migration")
	}
	var kept string
	if err := store.db.QueryRow(`SELECT id FROM jobs WHERE id = 'kept'`).Scan(&kept); err != nil || kept != "kept" {
		t.Fatalf("the down migration lost a job: id=%q err=%v", kept, err)
	}

	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if _, err := store.GetSpeakerEdits(context.Background(), "kept"); err != nil {
		t.Fatalf("speaker edits did not come back on re-upgrade: %v", err)
	}
	if _, _, err := store.AttemptSpeakerEdits(context.Background(), "kept", 1); err != nil {
		t.Fatalf("attempt speaker edits did not come back on re-upgrade: %v", err)
	}
}

// TestMigrateDownRemovesTheInsightTablesAndUpRestoresThem exercises 0009 the way
// an installation upgrading from the last release does, and the way a rollback
// does: the down migration must leave the job tables — which are the operator's
// only other state — exactly where it found them.
func TestMigrateDownRemovesTheInsightTablesAndUpRestoresThem(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	for _, table := range []string{"insight_runs", "insight_run_attempts"} {
		if !sqliteTableExists(t, store.db, table) {
			t.Fatalf("%s is missing after ensureSchema()", table)
		}
	}

	if err := store.migrateDownTo(7); err != nil {
		t.Fatalf("migrateDownTo(7) error = %v", err)
	}
	for _, table := range []string{"insight_runs", "insight_run_attempts"} {
		if sqliteTableExists(t, store.db, table) {
			t.Fatalf("%s survived the down migration", table)
		}
	}
	for _, table := range []string{"jobs", "job_attempts"} {
		if !sqliteTableExists(t, store.db, table) {
			t.Fatalf("the insight down migration removed %s", table)
		}
	}
	if versions := migrationVersions(t, store.db); len(versions) != 7 || versions[len(versions)-1] != 7 {
		t.Fatalf("applied versions after down = %v, want 1..7", versions)
	}

	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	for _, table := range []string{"insight_runs", "insight_run_attempts"} {
		if !sqliteTableExists(t, store.db, table) {
			t.Fatalf("%s did not come back on re-upgrade", table)
		}
	}
}

// TestInsightRunListUsesItsIndex keeps the list query off a full scan and, more
// to the point, off a sort: the browse surface asks for one caller's runs newest
// first on every mount.
func TestInsightRunListUsesItsIndex(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()

	rows, err := store.db.Query(`
EXPLAIN QUERY PLAN`+insightRunSelect+`
WHERE created_by = ?
ORDER BY created_at DESC, id DESC`, "alice")
	if err != nil {
		t.Fatalf("explain insight run list: %v", err)
	}
	defer rows.Close()

	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	planText := strings.Join(plan, "\n")
	if !strings.Contains(planText, "insight_runs_created_by_created_desc") || strings.Contains(planText, "TEMP B-TREE") {
		t.Fatalf("insight run list does not read its index in order:\n%s", planText)
	}
}

// A rollback past 0017 drops the name and keeps the run; the re-upgrade brings
// the column back empty, which reads as "no name".
func TestMigrateDownRemovesTheInsightNameAndKeepsTheRun(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "insight_name")
	if at < 0 {
		t.Fatal("no insight_name migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	runs := newInsightStore(store)
	ctx := context.Background()
	if err := runs.CreateRun(ctx, InsightRun{
		ID: "ins_0123456789abcdef", CreatedBy: "alice", WorkflowID: "summarise",
		MeetingIDs: []string{"mtg_1111111111111111"}, Name: "Design sync",
	}); err != nil {
		t.Fatalf("CreateRun() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT name FROM insight_runs`); err == nil {
		t.Fatal("insight_runs.name survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	run, err := runs.GetRun(ctx, "ins_0123456789abcdef")
	if err != nil || run.Name != "" {
		t.Fatalf("GetRun() after re-upgrade = %+v, %v; want the run back with no name", run, err)
	}
}

// A rollback past 0018 drops the document's file id and keeps the run; the
// re-upgrade brings the column back empty, which opens the folder rather than
// the file.
func TestMigrateDownRemovesTheInsightDocumentFileIDAndKeepsTheRun(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "insight_document_file_id")
	if at < 0 {
		t.Fatal("no insight_document_file_id migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	runs := newInsightStore(store)
	ctx := context.Background()
	if err := runs.CreateRun(ctx, InsightRun{
		ID: "ins_0123456789abcdef", CreatedBy: "alice", WorkflowID: "summarise",
		MeetingIDs: []string{"mtg_1111111111111111"}, Name: "Design sync",
	}); err != nil {
		t.Fatalf("CreateRun() error = %v", err)
	}
	if _, err := runs.BeginAttempt(ctx, "ins_0123456789abcdef"); err != nil {
		t.Fatalf("BeginAttempt() error = %v", err)
	}
	if err := runs.FinishAttempt(ctx, "ins_0123456789abcdef", InsightOutcome{
		Status: insightStatusSucceeded, DocumentPath: ncInsightsRoot + "/Design sync.md", DocumentFileID: "4242",
	}); err != nil {
		t.Fatalf("FinishAttempt() error = %v", err)
	}
	if run, err := runs.GetRun(ctx, "ins_0123456789abcdef"); err != nil || run.DocumentFileID != "4242" {
		t.Fatalf("GetRun() = %+v, %v; want the file id kept", run, err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT document_file_id FROM insight_runs`); err == nil {
		t.Fatal("insight_runs.document_file_id survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	run, err := runs.GetRun(ctx, "ins_0123456789abcdef")
	if err != nil || run.DocumentFileID != "" || run.DocumentPath != ncInsightsRoot+"/Design sync.md" {
		t.Fatalf("GetRun() after re-upgrade = %+v, %v; want the run back with its path and no file id", run, err)
	}
}

func TestMigrateDownRemovesTheAttemptStepOutcomesAndKeepsTheAttempt(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "attempt_step_outcomes")
	if at < 0 {
		t.Fatal("no attempt_step_outcomes migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "job-outcomes", nowUTCString())
	if err := store.MarkBuildQueued(ctx, "job-outcomes", "/runs/job-outcomes.run", "/runs/job-outcomes.run", nowUTCString()); err != nil {
		t.Fatalf("MarkBuildQueued() error = %v", err)
	}
	if err := store.RecordAttemptStepOutcomes(ctx, "job-outcomes", 1, stepOutcomes{TranscriptionStatus: "failed", TranscriptionReason: "transcription_failed"}); err != nil {
		t.Fatalf("RecordAttemptStepOutcomes() error = %v", err)
	}
	if err := store.SetAttemptTranscriptionDetail(ctx, "job-outcomes", 1, "CUDA error: out of memory"); err != nil {
		t.Fatalf("SetAttemptTranscriptionDetail() error = %v", err)
	}
	if attempt, err := store.GetJobAttempt(ctx, "job-outcomes", 1); err != nil || attempt.TranscriptionDetail != "CUDA error: out of memory" {
		t.Fatalf("GetJobAttempt() = %+v, %v; want the outcome kept", attempt, err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT transcription_status FROM job_attempts`); err == nil {
		t.Fatal("job_attempts.transcription_status survived the down migration")
	}
	var stage string
	if err := store.db.QueryRow(`SELECT stage FROM job_attempts WHERE job_id = ?`, "job-outcomes").Scan(&stage); err != nil {
		t.Fatalf("the attempt did not survive the down migration: %v", err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	attempt, err := store.GetJobAttempt(ctx, "job-outcomes", 1)
	if err != nil || attempt.TranscriptionStatus != "" || attempt.TranscriptionDetail != "" || attempt.Stage != stage {
		t.Fatalf("GetJobAttempt() after re-upgrade = %+v, %v; want the attempt back with no outcomes", attempt, err)
	}
}

func TestMigrateDownRemovesTheAttemptSummaryModeAndKeepsTheAttempt(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "attempt_summary_mode")
	if at < 0 {
		t.Fatal("no attempt_summary_mode migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "job-summary-mode", nowUTCString())
	if err := store.MarkBuildQueued(ctx, "job-summary-mode", "/runs/job.run", "/runs/job.run", nowUTCString()); err != nil {
		t.Fatalf("MarkBuildQueued() error = %v", err)
	}
	if _, err := store.db.Exec(`UPDATE job_attempts SET summary_mode = ? WHERE job_id = ?`, speakerSummaryRewrite, "job-summary-mode"); err != nil {
		t.Fatal(err)
	}
	if rewrite, err := store.AttemptRewritesSummary(ctx, "job-summary-mode", 1); err != nil || !rewrite {
		t.Fatalf("AttemptRewritesSummary() = %v, %v; want the rewrite kept", rewrite, err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT summary_mode FROM job_attempts`); err == nil {
		t.Fatal("job_attempts.summary_mode survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	// Back up, the attempt is there and keeps the summary: the default.
	if rewrite, err := store.AttemptRewritesSummary(ctx, "job-summary-mode", 1); err != nil || rewrite {
		t.Fatalf("AttemptRewritesSummary() after re-upgrade = %v, %v; want keep", rewrite, err)
	}
}

func TestMigrateDownRemovesTheAttemptModelsAndKeepsTheAttempt(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "attempt_models")
	if at < 0 {
		t.Fatal("no attempt_models migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "job-models", nowUTCString())
	if err := store.MarkBuildQueued(ctx, "job-models", "/runs/job.run", "/runs/job.run", nowUTCString()); err != nil {
		t.Fatalf("MarkBuildQueued() error = %v", err)
	}
	outcomes := stepOutcomes{TranscriptionStatus: "completed", TranscriptionModel: "parakeet-tdt-0.6b-v3", TranscriptionDevice: "cuda"}
	if err := store.RecordAttemptStepOutcomes(ctx, "job-models", 1, outcomes); err != nil {
		t.Fatalf("RecordAttemptStepOutcomes() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT transcription_model FROM job_attempts`); err == nil {
		t.Fatal("job_attempts.transcription_model survived the down migration")
	}
	var status string
	if err := store.db.QueryRow(`SELECT transcription_status FROM job_attempts WHERE job_id = ?`, "job-models").Scan(&status); err != nil || status != "completed" {
		t.Fatalf("attempt after the down migration = %q, %v; want its outcome kept", status, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	// Back up, the attempt is there and names no models until it is rebuilt.
	attempt, err := store.GetJobAttempt(ctx, "job-models", 1)
	if err != nil || attempt.TranscriptionModel != "" || attempt.TranscriptionStatus != "completed" {
		t.Fatalf("GetJobAttempt() after re-upgrade = %+v, %v; want the attempt back without models", attempt, err)
	}
}

func TestMigrateDownRemovesTheAttemptSummaryTimesAndKeepsTheAttempt(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "attempt_summary_times")
	if at < 0 {
		t.Fatal("no attempt_summary_times migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "job-times", nowUTCString())
	if err := store.MarkBuildQueued(ctx, "job-times", "/runs/job.run", "/runs/job.run", nowUTCString()); err != nil {
		t.Fatalf("MarkBuildQueued() error = %v", err)
	}
	outcomes := stepOutcomes{SummaryStatus: "completed", SummaryModel: "gpt-4.1-mini", SummaryStartedAt: "2026-11-02T10:00:00.000Z", SummaryFinishedAt: "2026-11-02T10:00:20.000Z"}
	if err := store.RecordAttemptStepOutcomes(ctx, "job-times", 1, outcomes); err != nil {
		t.Fatalf("RecordAttemptStepOutcomes() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT summary_started_at FROM job_attempts`); err == nil {
		t.Fatal("job_attempts.summary_started_at survived the down migration")
	}
	var model string
	if err := store.db.QueryRow(`SELECT summary_model FROM job_attempts WHERE job_id = ?`, "job-times").Scan(&model); err != nil || model != "gpt-4.1-mini" {
		t.Fatalf("attempt after the down migration = %q, %v; want its model kept", model, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	// Back up, the attempt is there and has no summary times until rebuilt.
	attempt, err := store.GetJobAttempt(ctx, "job-times", 1)
	if err != nil || attempt.SummaryStartedAt != "" || attempt.SummaryModel != "gpt-4.1-mini" {
		t.Fatalf("GetJobAttempt() after re-upgrade = %+v, %v; want the attempt back without times", attempt, err)
	}
}

// TestNewestMigrationHasARollbackTest is the tripwire: a rollback to the last
// release is only known to work for a migration that has a down-and-up test in
// this file. Adding a migration means adding its test and naming it here, or
// this fails.
func TestNewestMigrationHasARollbackTest(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	covered := map[string]bool{
		"transcript_style":         true,
		"speaker_edits":            true,
		"insight_name":             true,
		"insight_document_file_id": true,
		"attempt_step_outcomes":    true,
		"attempt_summary_mode":     true,
		"import_jobs":              true,
		"import_staging":           true,
		"attempt_models":           true,
		"attempt_summary_times":    true,
		"job_share_outcomes":       true,
		"share_notice_dismissals":  true,
		"job_audience_mode":        true,
		"event_outbox":             true,
		"import_audio":             true,
		"event_outbox_receiver":    true,
		"summary_webhook_notice":   true,
		"meeting_lifecycle_ids":    true,
		"meeting_content":          true,
		"access_requests":          true,
	}
	newest := migrations[len(migrations)-1].Name
	if !covered[newest] {
		t.Fatalf("the newest migration %q has no rollback test in migrations_test.go; add one and list it here", newest)
	}
}

// A rollback past 0021 drops the import records entirely — with them goes the
// retention provenance for imported meetings, which the gate then simply stops
// adopting (a keep, never a delete). The re-upgrade brings the table back
// empty; done imports must then be re-recorded by re-importing, so this test
// pins that the rows really are gone rather than mangled.
func TestMigrateDownDropsImportJobs(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "import_jobs")
	if at < 0 {
		t.Fatal("no import_jobs migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	job := ImportJob{ID: "01MIGRATIONTEST00000000000", BatchID: "b", CreatedBy: "alice", SourceName: "a.opus", StagedPath: "p"}
	if err := store.CreateImportJobs(ctx, []ImportJob{job}); err != nil {
		t.Fatalf("CreateImportJobs() error = %v", err)
	}
	if err := store.SetImportJobOutcome(ctx, job.ID, job.ID+".opus", 7, "2026-10-15T10:00:00Z"); err != nil {
		t.Fatalf("SetImportJobOutcome() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT id FROM import_jobs`); err == nil {
		t.Fatal("import_jobs survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if names, err := store.doneImportDeliveries(ctx); err != nil || len(names) != 0 {
		t.Fatalf("doneImportDeliveries() after re-upgrade = %v, %v; want an empty, working table", names, err)
	}
}

// Rollback preserves imported-meeting provenance and never lets the old worker
// automatically enqueue a partial upload. Re-upgrade restores usable defaults.
func TestMigrateDownImportStagingPreservesHistory(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := migrationIndex(migrations, "import_staging")
	if at < 0 {
		t.Fatal("no import_staging migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	jobs := []ImportJob{
		{ID: "upload", BatchID: "b", CreatedBy: "alice", SourceName: "a.opus", StagedPath: ".CassiniImports/a.opus", State: importStateUploading, ExpectedBytes: 10, StagingState: "pending"},
		{ID: "success", BatchID: "b", CreatedBy: "alice", SourceName: "b.opus", StagedPath: ".CassiniImports/b.opus"},
	}
	if err := store.CreateImportJobs(ctx, jobs); err != nil {
		t.Fatal(err)
	}
	if err := store.SetImportJobOutcome(ctx, "success", "success.opus", 7, nowUTCString()); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`SELECT staging_state FROM import_jobs`); err == nil {
		t.Fatal("staging column survived rollback")
	}
	var state string
	if err := store.db.QueryRow(`SELECT state FROM import_jobs WHERE id='upload'`).Scan(&state); err != nil || state != "failed" {
		t.Fatal(state, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatal(err)
	}
	done, ok, err := store.ImportJob(ctx, "success")
	if err != nil || !ok || done.State != importStateDone || done.DeliveredName != "success.opus" {
		t.Fatal(done, err)
	}
	upload, ok, err := store.ImportJob(ctx, "upload")
	if err != nil || !ok || upload.State != importStateFailed || upload.ExpectedBytes != 0 || upload.StagingState != "" {
		t.Fatal(upload, err)
	}
}

// A rollback past 0025 forgets who published meetings could not be shared
// with: the runs stop saying so, and nothing else changes — the shares
// themselves live in Nextcloud. The re-upgrade brings the table back empty,
// and the next publish or re-share fills it again.
func TestMigrateDownDropsJobShareOutcomesAndKeepsTheJob(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "job_share_outcomes")
	if at < 0 {
		t.Fatal("no job_share_outcomes migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "SHARED1", nowUTCString())
	if err := store.RecordJobShareOutcome(ctx, "SHARED1", shareOutcomePartial, []skippedShare{{Type: "user", ID: "bob"}}); err != nil {
		t.Fatalf("RecordJobShareOutcome() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT job_id FROM job_share_outcomes`); err == nil {
		t.Fatal("job_share_outcomes survived the down migration")
	}
	var sharedSurvivor string
	if err := store.db.QueryRow(`SELECT id FROM jobs WHERE id = 'SHARED1'`).Scan(&sharedSurvivor); err != nil || sharedSurvivor != "SHARED1" {
		t.Fatalf("the job did not survive the down migration: id=%q err=%v", sharedSurvivor, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if outcome, err := store.JobShareOutcome(ctx, "SHARED1"); err != nil || outcome != nil {
		t.Fatalf("JobShareOutcome() after re-upgrade = %+v, %v; want an empty, working table", outcome, err)
	}
}

// A rollback past 0026 forgets which Browse notices people dismissed: they
// come back once, and nothing else changes. The re-upgrade brings the table
// back empty.
func TestMigrateDownDropsShareNoticeDismissalsAndKeepsTheJob(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "share_notice_dismissals")
	if at < 0 {
		t.Fatal("no share_notice_dismissals migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "DISMISSED1", nowUTCString())
	if err := store.DismissShareNotices(ctx, "alice", []string{"DISMISSED1"}); err != nil {
		t.Fatalf("DismissShareNotices() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT job_id FROM share_notice_dismissals`); err == nil {
		t.Fatal("share_notice_dismissals survived the down migration")
	}
	var dismissedSurvivor string
	if err := store.db.QueryRow(`SELECT id FROM jobs WHERE id = 'DISMISSED1'`).Scan(&dismissedSurvivor); err != nil || dismissedSurvivor != "DISMISSED1" {
		t.Fatalf("the job did not survive the down migration: id=%q err=%v", dismissedSurvivor, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if dismissed, err := store.dismissedShareNotices(ctx, "alice"); err != nil || len(dismissed) != 0 {
		t.Fatalf("dismissedShareNotices() after re-upgrade = %v, %v; want an empty, working table", dismissed, err)
	}
}

// A rollback past 0027 forgets the per-job audience mode and its warning: the
// recordings fall back to the historical room audience, and the jobs themselves
// survive. The re-upgrade restores the columns with the default.
func TestMigrateDownDropsJobAudienceMode(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "job_audience_mode")
	if at < 0 {
		t.Fatal("no job_audience_mode migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "AUDIENCE1", nowUTCString())
	if _, err := store.db.Exec(`UPDATE jobs SET audience_mode = 'attendees', audience_notice = 'test notice' WHERE id = 'AUDIENCE1'`); err != nil {
		t.Fatalf("set audience: %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT audience_mode FROM jobs`); err == nil {
		t.Fatal("audience_mode survived the down migration")
	}
	var survivor string
	if err := store.db.QueryRow(`SELECT id FROM jobs WHERE id = 'AUDIENCE1'`).Scan(&survivor); err != nil || survivor != "AUDIENCE1" {
		t.Fatalf("the job did not survive the down migration: id=%q err=%v", survivor, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	job, err := store.GetJob(ctx, "AUDIENCE1")
	if err != nil {
		t.Fatalf("GetJob() after re-upgrade error = %v", err)
	}
	if job.AudienceMode != shareAudienceRoom || job.AudienceNotice != "" {
		t.Fatalf("audience after re-upgrade = %q/%q, want room and no notice", job.AudienceMode, job.AudienceNotice)
	}
}

// A rollback past 0028 drops queued and delivered webhook events: they are
// delivery history, not recording state, and the recording pipeline does not
// depend on them. The re-upgrade brings an empty, working outbox back, so a
// fresh event can still be queued and delivered after a downgrade/upgrade.
func TestMigrateDownDropsEventOutbox(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "event_outbox")
	if at < 0 {
		t.Fatal("no event_outbox migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.insertEvent(ctx, "evt_before_rollback", "rcv_test", eventSummaryCompleted, `{"type":"summary.completed"}`, nowUTCString()); err != nil {
		t.Fatalf("insertEvent() error = %v", err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT id FROM event_outbox`); err == nil {
		t.Fatal("event_outbox survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if _, ok, err := store.nextDueEvent(ctx, nowUTCString(), "rcv_test", eventCatalog); err != nil || ok {
		t.Fatalf("nextDueEvent() after re-upgrade ok=%v, err=%v; want an empty, working outbox", ok, err)
	}
	if err := store.insertEvent(ctx, "evt_after_upgrade", "rcv_test", eventRecordingStarted, `{"type":"recording.started"}`, nowUTCString()); err != nil {
		t.Fatalf("insertEvent() after re-upgrade error = %v", err)
	}
	if event, ok, err := store.nextDueEvent(ctx, nowUTCString(), "rcv_test", eventCatalog); err != nil || !ok || event.ID != "evt_after_upgrade" {
		t.Fatalf("nextDueEvent() after re-upgrade = %+v, %v, %v", event, ok, err)
	}
}

// A rollback past 0029 forgets which imports were audio: their rows stay, and
// the re-upgrade reads them as portable meetings. An audio row still queued
// then fails as not a valid meeting file, which says what happened; nothing
// already delivered changes.
func TestMigrateDownForgetsImportKinds(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "import_audio")
	if at < 0 {
		t.Fatal("no import_audio migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	job := ImportJob{ID: "AUDIO1", BatchID: "B", CreatedBy: "alice", SourceName: "call.mp3", StagedPath: ".CassiniImports/call.mp3", Kind: importKindAudio, AudioTitle: "Board call", AudioRecordedAtUTC: "2026-03-11T09:30:00Z"}
	if err := store.CreateImportJobs(ctx, []ImportJob{job}); err != nil {
		t.Fatalf("CreateImportJobs() error = %v", err)
	}
	if got, ok, err := store.ImportJob(ctx, "AUDIO1"); err != nil || !ok || got.Kind != importKindAudio || got.AudioTitle != "Board call" || got.AudioRecordedAtUTC != "2026-03-11T09:30:00Z" {
		t.Fatalf("ImportJob() = %+v, %v, %v", got, ok, err)
	}
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if _, err := store.db.Exec(`SELECT kind FROM import_jobs`); err == nil {
		t.Fatal("import_jobs.kind survived the down migration")
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	got, ok, err := store.ImportJob(ctx, "AUDIO1")
	if err != nil || !ok || got.Kind != importKindMeeting || got.AudioTitle != "" || got.SourceName != "call.mp3" {
		t.Fatalf("ImportJob() after re-upgrade = %+v, %v, %v", got, ok, err)
	}
}

// A rollback past 0030 drops the receiver tag and the error time and puts
// 0028's index back; the rows survive. The re-upgrade cleans up what 0.4.0
// left (a row both delivered and given up, a finished row with a payload) and
// owes the untagged rows to nobody until a start adopts them.
func TestMigrateDownDropsEventOutboxReceiver(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	at := migrationIndex(migrations, "event_outbox_receiver")
	if at < 0 {
		t.Fatal("no event_outbox_receiver migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	settings := EventWebhookSettings{URL: "https://hooks.example/a", Events: []string{eventSummaryCompleted}}
	key := eventReceiverKey(settings.URL)
	indexes := func() string {
		t.Helper()
		var names sql.NullString
		if err := store.db.QueryRow(`SELECT group_concat(name) FROM (SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'event_outbox' AND name LIKE 'event_outbox_%' ORDER BY name)`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names.String
	}
	if err := store.insertEvent(ctx, "evt_1", key, eventSummaryCompleted, `{}`, nowUTCString()); err != nil {
		t.Fatal(err)
	}
	if err := store.rescheduleEvent(ctx, "evt_1", 1, nowUTCString(), "2026-11-18T10:00:00.000000000Z", "receiver returned HTTP 500"); err != nil {
		t.Fatal(err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	if got := indexes(); got != "event_outbox_due" {
		t.Fatalf("indexes after down = %q, want event_outbox_due back", got)
	}
	for _, column := range []string{"receiver_id", "last_error_at"} {
		if _, err := store.db.Exec(`SELECT ` + column + ` FROM event_outbox`); err == nil {
			t.Fatalf("%s survived the down migration", column)
		}
	}
	var lastError string
	if err := store.db.QueryRow(`SELECT last_error FROM event_outbox WHERE id = 'evt_1'`).Scan(&lastError); err != nil || lastError != "receiver returned HTTP 500" {
		t.Fatalf("the row did not survive the down migration: last_error=%q err=%v", lastError, err)
	}
	// What 0.4.0 could leave behind.
	if _, err := store.db.Exec(`INSERT INTO event_outbox (id, type, payload, created_at, next_attempt_at, delivered_at, failed_at) VALUES ('evt_old', 'summary.completed', '{"title":"x"}', ?, ?, ?, ?)`, nowUTCString(), nowUTCString(), nowUTCString(), nowUTCString()); err != nil {
		t.Fatal(err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	if got := indexes(); got != "event_outbox_owed,event_outbox_receiver" {
		t.Fatalf("indexes after re-upgrade = %q, want event_outbox_owed and event_outbox_receiver", got)
	}
	var failed sql.NullString
	var payload string
	if err := store.db.QueryRow(`SELECT failed_at, payload FROM event_outbox WHERE id = 'evt_old'`).Scan(&failed, &payload); err != nil || failed.Valid || payload != "" {
		t.Fatalf("0.4.0 row after re-upgrade: failed_at=%v payload=%q err=%v; want delivered only, no payload", failed, payload, err)
	}
	if _, ok, err := store.nextDueEvent(ctx, nowUTCString(), key, settings.Events); err != nil || ok {
		t.Fatalf("nextDueEvent() after re-upgrade ok=%v err=%v; want the row owed to nobody", ok, err)
	}
	if err := store.adoptEventsWithoutReceiver(ctx, key); err != nil {
		t.Fatal(err)
	}
	summary, err := store.eventDeliverySummary(ctx, settings)
	if err != nil || summary.LastError != "receiver returned HTTP 500" || summary.LastErrorAt != "" || summary.Waiting != 1 || summary.Delivered != 1 || summary.Failed != 0 {
		t.Fatalf("summary after adopting = %+v, %v; want one waiting with an untimed error, one delivered", summary, err)
	}
}

// A rollback past 0031 forgets where summaries were sent and which rooms were
// told; the jobs and the outbox rows survive, and the re-upgrade brings the
// columns back empty.
func TestMigrateDownDropsSummaryWebhookNotice(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := migrationIndex(migrations, "summary_webhook_notice")
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	insertJob(t, store.db, "NOTICE1", nowUTCString())
	if err := store.insertEventFor(ctx, "evt_1", "rcv_test", eventSummaryCompleted, `{}`, nowUTCString(), eventOutboxLink{JobID: "NOTICE1", NoticeHost: "flows.example.org"}); err != nil {
		t.Fatal(err)
	}
	if err := store.markEventDelivered(ctx, "evt_1", nowUTCString()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE jobs SET summary_notice_posted_at = ?`, nowUTCString()); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`SELECT summary_sent_host FROM jobs`, `SELECT summary_notice_posted_at FROM jobs`, `SELECT job_id FROM event_outbox`} {
		if _, err := store.db.Exec(query); err == nil {
			t.Fatalf("%q worked after the down migration", query)
		}
	}
	var rows int
	if err := store.db.QueryRow(`SELECT (SELECT COUNT(*) FROM jobs) + (SELECT COUNT(*) FROM event_outbox)`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("rows after the down migration = %d, %v; want the job and the event", rows, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatal(err)
	}
	projected, err := store.projectSummaryNotices(ctx, []json.RawMessage{json.RawMessage(`{"id":"NOTICE1"}`)})
	if err != nil || strings.Contains(string(projected[0]), "summarySentTo") {
		t.Fatalf("after re-upgrade = %s, %v; want no notice", projected, err)
	}
	var posted sql.NullString
	if err := store.db.QueryRow(`SELECT summary_notice_posted_at FROM jobs WHERE id = 'NOTICE1'`).Scan(&posted); err != nil || posted.Valid {
		t.Fatalf("after re-upgrade posted = %v, %v; want the room not yet told", posted, err)
	}
}

// 0032 keys the lifecycle ledger by meeting id. Rows written under file names
// come up as ids with their format beside them; the journalled operation is
// renamed in its key and its JSON together; of a meeting with a row in each
// format the tombstone survives. Going down restores the file names.
func TestMigrateLifecycleToIDsAndBack(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := migrationIndex(migrations, "meeting_lifecycle_ids")
	if at < 0 {
		t.Fatal("no meeting_lifecycle_ids migration")
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatalf("migrateDownTo(%d) error = %v", migrations[at].Version-1, err)
	}
	insert := func(name, state, reason string, fileID int64) {
		t.Helper()
		if _, err := store.db.Exec(`INSERT INTO meeting_lifecycle(name,file_id,document_path,state,age_anchor,anchor_source,created_at_utc,recorded_at_local,reason)
VALUES(?,?,?,?,'2026-01-01T00:00:00Z','test','','',?)`, name, fileID, ncRecordingsRoot+"/meetings/"+name, state, reason); err != nil {
			t.Fatal(err)
		}
	}
	insert("REC.opus", "active", "", 1)
	insert("TXT.json", "retiring", meetingRetireReasonDeleted, 2)
	insert("TWIN.opus", "active", "", 3)
	insert("TWIN.json", "retired", meetingRetireReasonDeleted, 4)
	// An unfinished operation outranks the tombstone: recovery must still
	// find the journal for the file it was moving.
	insert("BUSY.opus", "active", "", 5)
	insert("BUSY.json", "retired", meetingRetireReasonDeleted, 6)
	busy, _ := json.Marshal(remoteRetentionOperation{Name: "BUSY.opus", Action: remoteRetentionActionDelete, Source: ncRecordingsRoot + "/meetings/BUSY.opus", FileID: 5})
	if _, err := store.db.Exec(`INSERT INTO remote_retention_operation(name,operation_json,status,updated_at) VALUES('BUSY.opus',?,'deleted','2026-01-01T00:00:00Z')`, busy); err != nil {
		t.Fatal(err)
	}
	op, _ := json.Marshal(remoteRetentionOperation{Name: "TXT.json", Action: remoteRetentionActionDelete, Source: ncRecordingsRoot + "/meetings/TXT.json", FileID: 2})
	if _, err := store.db.Exec(`INSERT INTO remote_retention_operation(name,operation_json,status,updated_at) VALUES('TXT.json',?,'prepared','2026-01-01T00:00:00Z')`, op); err != nil {
		t.Fatal(err)
	}

	if err := store.ensureSchema(); err != nil {
		t.Fatalf("ensureSchema() error = %v", err)
	}
	rows := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		r, err := store.db.Query(`SELECT name, format, state FROM meeting_lifecycle`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			var name, format, state string
			if err := r.Scan(&name, &format, &state); err != nil {
				t.Fatal(err)
			}
			got[name] = format + " " + state
		}
		return got
	}
	want := map[string]string{"REC": "opus active", "TXT": "json retiring", "TWIN": "json retired", "BUSY": "opus active"}
	if got := rows(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("lifecycle after up = %v, want %v", got, want)
	}
	ctx := context.Background()
	m, ok, err := store.meetingLifecycleByID(ctx, "TXT")
	if err != nil || !ok || m.Format != meetingFormatJSON || m.FileID != 2 {
		t.Fatalf("meetingLifecycleByID(TXT) = %+v, %v, %v", m, ok, err)
	}
	if pending, err := store.remoteOperationPending(ctx, "TXT"); err != nil || !pending {
		t.Fatalf("remoteOperationPending(TXT) = %v, %v; want the journalled delete", pending, err)
	}
	ops, err := store.pendingRemoteOperations(ctx)
	sort.Slice(ops, func(i, j int) bool { return ops[i].Name < ops[j].Name })
	if err != nil || len(ops) != 2 || ops[0].Name != "BUSY" || ops[1].Name != "TXT" || ops[1].Source != ncRecordingsRoot+"/meetings/TXT.json" {
		t.Fatalf("pending operations after up = %+v, %v; want BUSY and TXT, sources unchanged", ops, err)
	}

	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatal(err)
	}
	var names []string
	r, err := store.db.Query(`SELECT name FROM meeting_lifecycle ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var name string
		_ = r.Scan(&name)
		names = append(names, name)
	}
	r.Close()
	if strings.Join(names, ",") != "BUSY.opus,REC.opus,TWIN.json,TXT.json" {
		t.Fatalf("lifecycle after down = %v", names)
	}
	var key, raw string
	if err := store.db.QueryRow(`SELECT name, CAST(operation_json AS TEXT) FROM remote_retention_operation WHERE name LIKE 'TXT%'`).Scan(&key, &raw); err != nil {
		t.Fatal(err)
	}
	var back remoteRetentionOperation
	if err := json.Unmarshal([]byte(raw), &back); err != nil || key != "TXT.json" || back.Name != "TXT.json" {
		t.Fatalf("operation after down = %s %s (%v)", key, raw, err)
	}
}

// 0033 records which recording each meeting holds, and the meeting a
// duplicate import found. Going down drops both; the import rows stay. Coming
// back up, the table is empty again and the next start's backfill refills it.
func TestMigrateDownDropsMeetingContent(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := migrationIndex(migrations, "meeting_content")
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.recordMeetingContent(ctx, "JOB1", "mtg_"+strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateImportJobs(ctx, []ImportJob{queueTestJob("DUP1", "alice")}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetImportJobDuplicate(ctx, "DUP1", &duplicateImportError{MeetingID: "JOB1", ContentID: "mtg_" + strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`SELECT 1 FROM meeting_content`, `SELECT duplicate_of FROM import_jobs`} {
		if _, err := store.db.Exec(query); err == nil {
			t.Fatalf("%q worked after the down migration", query)
		}
	}
	var rows int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM import_jobs`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("import rows after the down migration = %d, %v; want 1", rows, err)
	}
	if err := store.ensureSchema(); err != nil {
		t.Fatal(err)
	}
	if known, err := store.meetingsWithKnownContent(ctx); err != nil || len(known) != 0 {
		t.Fatalf("after re-upgrade known = %v, %v; want an empty table", known, err)
	}
	if job, ok, err := store.ImportJob(ctx, "DUP1"); err != nil || !ok || job.duplicateOf != "" {
		t.Fatalf("after re-upgrade job = %+v, %t, %v", job, ok, err)
	}
}

// A rollback past 0034 drops the access requests; nothing else reads them.
func TestMigrateDownDropsAccessRequests(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := migrationIndex(migrations, "access_requests")
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.recordAccessRequest(ctx, "alice", "JOB1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateDownTo(migrations[at].Version - 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`SELECT 1 FROM access_requests`); err == nil {
		t.Fatal("access_requests survived the down migration")
	}
	if err := store.migrateUp(migrations); err != nil {
		t.Fatal(err)
	}
	if _, asked, err := store.accessRequestedAt(ctx, "alice", "JOB1"); err != nil || asked {
		t.Fatalf("after re-upgrade: asked=%v err=%v", asked, err)
	}
}

func TestTranscriptStyleRollback(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.migrateDownTo(migrations[migrationIndex(migrations, "transcript_style")].Version - 1); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"job_attempts", "import_jobs"} {
		if _, err := store.db.Exec("SELECT transcript_style FROM " + table); err == nil {
			t.Fatal(table)
		}
	}
	if err := store.migrateUp(migrations); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"job_attempts", "import_jobs"} {
		var d string
		if err := store.db.QueryRow("SELECT dflt_value FROM pragma_table_info(?) WHERE name='transcript_style'", table).Scan(&d); err != nil || d != "'verbatim'" {
			t.Fatal(table, d, err)
		}
	}
}
