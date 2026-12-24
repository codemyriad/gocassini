package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Meeting import (D-828): ingest a portable meeting file into the archive as if
// it had been published here.
//
// The engine mirrors the direct-shares publish delivery step for step — upload
// as the recordings owner, read back the file ID, index the metadata, share,
// ingest marks and search — but it is fed by an uploaded file instead of a
// sealed attempt, so three things differ by design:
//
//   - The delivered stem is a FRESH local ULID (the import job's id), never the
//     file's original stem. Reusing the source stem would collide with the
//     original job row when a meeting is imported back into its source instance
//     (the backup-recovery case), and retention, speaker edits and publish
//     would all mistake the import for that job's artifact.
//   - The audience comes from the importer's selection, not a Talk binding: the
//     importer is always the share starter, and resharing is granted by default
//     (the same permission a public room's recording carries).
//   - Retention is adopted eagerly, with the meeting's own timestamps as the
//     age anchor — the standard policy. A file without a usable createdAtUtc is
//     invalid for import, because retention could never establish its age.
//   - The catalog entry files the meeting under one fixed "Imported meetings"
//     room, never the source room. The source room belongs to another
//     installation (or to this one's past): showing it would seed the rooms
//     rail with phantom rooms, and a backup restored into its own instance
//     would land beside live recordings of that room without saying so. The
//     source room id is still kept on the import job row as lineage.
//
// The file bytes are stored untouched: the manifest (source job and room ids,
// speakers, provenance, annotations) stays the authoritative travel record, and
// the unchanged audio digest keeps its marks resolved. What is local-only — who
// imported it, when — is stamped on the catalog entry and kept on the import
// job row.

// meetingImportRequest is one file the engine ingests. LocalPath is a staged
// copy on the operator's own disk; fetching it (from the caller's Files, or a
// path on the CLI) is the caller's business.
type meetingImportRequest struct {
	transcriptStyle string
	ImportID        string
	CreatedBy       string
	LocalPath       string
	Audience        []sharePrincipal
	// Uploaded marks a meeting Zirmeto built here from an uploaded recording
	// (#505): it is filed under Uploaded meetings and stamped "uploaded"
	// rather than "imported", since it came from no other archive.
	Uploaded bool
}

// meetingImportResult is what the ingest settled.
type meetingImportResult struct {
	DeliveredName   string `json:"deliveredName"`
	FileID          int64  `json:"fileId"`
	Format          string `json:"format"`
	ContentID       string `json:"contentId,omitempty"`
	SourceRoomID    string `json:"sourceRoomId,omitempty"`
	CreatedAtUTC    string `json:"createdAtUtc"`
	RecordedAtLocal string `json:"recordedAtLocal,omitempty"`
	RecordedAtUTC   string `json:"recordedAtUtc,omitempty"`
	ImportedAtUTC   string `json:"importedAtUtc"`
	SharedWith      int    `json:"sharedWith"`
	// NotSharedWith are individual recipients Nextcloud refused (D-885); a
	// refused importer, group or Team fails the import instead. It also holds
	// those Nextcloud's limit on new shares held back (ShareLimit deferred),
	// whom the completion pass reaches later (#484).
	NotSharedWith []skippedShare `json:"notSharedWith,omitempty"`
	SearchIndexed bool           `json:"searchIndexed"`
}

// importPhase lets the long-running engine report coarse progress; the HTTP
// worker persists it, the CLI ignores it.
type importPhaseFunc func(state, phase string)

// meetingImporter wraps the Nextcloud delivery sink: everything that writes to
// the archive goes through the same code the publish path uses.
type meetingImporter struct {
	sink *nextcloudFilesPublishSink
}

func newMeetingImporter(cfg Config, exapp ExAppConfig, rt *Runtime, logger *log.Logger) *meetingImporter {
	return &meetingImporter{sink: &nextcloudFilesPublishSink{
		// No whole-request timeout: one would cut off the upload of a large
		// file, all the more with several imports sharing the link. A server
		// that stops answering is caught by the header timeout, and every
		// import runs under its own size-scaled time limit (importTimeLimit).
		// It keeps the default transport's proxy, as the client it replaced did.
		cfg: exapp, logger: logger, client: &http.Client{Transport: importTransport(ncFilesUploadTimeout, true)},
		zirmetoBin: cfg.ZirmetoBin, rt: rt,
	}}
}

// importTransport is the default transport's connection handling — a 30 s
// dial timeout, a 10 s TLS handshake timeout, idle-connection reuse — with a
// bound on the wait for response headers. A bare http.Transport has none of
// those, so a Nextcloud that accepts no connection, or stalls the handshake,
// would hold an import until its overall time limit. withProxy keeps the
// environment's proxy settings, for the clients that always had them.
func importTransport(headerTimeout time.Duration, withProxy bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = headerTimeout
	if !withProxy {
		t.Proxy = nil
	}
	return t
}

// importCLITimeout bounds each zirmeto subprocess the engine runs. Validation
// re-reads the whole file, so long meetings take real time, but never hours.
const importCLITimeout = 10 * time.Minute

// errNotPortableMeeting is a file that is neither kind; importFailureCode
// reads it as an invalid file.
var errNotPortableMeeting = errors.New("the file is neither an Ogg/Opus recording nor a transcription document")

// run ingests one staged file. It is idempotent: a re-run after a crash puts
// the same bytes under the same name, re-indexes the same rows and adds only
// missing shares, so re-queueing interrupted jobs is the whole recovery story.
func (imp *meetingImporter) run(ctx context.Context, req meetingImportRequest, report importPhaseFunc) (meetingImportResult, error) {
	var result meetingImportResult
	if report == nil {
		report = func(string, string) {}
	}
	s := imp.sink
	if s.rt == nil || s.rt.store == nil {
		return result, fmt.Errorf("meeting import has no job store")
	}
	if req.ImportID == "" || req.CreatedBy == "" || req.LocalPath == "" {
		return result, fmt.Errorf("invalid import request")
	}

	// --- validate ---------------------------------------------------------
	report(importStateValidating, "validating")
	ext, err := sniffPortableMeetingExtension(req.LocalPath)
	if err != nil {
		return result, err
	}
	result.Format = strings.TrimPrefix(ext, ".")
	staging, err := os.MkdirTemp(filepath.Dir(req.LocalPath), ".import-"+req.ImportID+"-")
	if err != nil {
		return result, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	// The exporter names the delivered asset after the input file's stem, so the
	// minted identity is applied by staging the file under it before validation.
	staged := filepath.Join(staging, req.ImportID+ext)
	if err := os.Link(req.LocalPath, staged); err != nil {
		if err := copyFileContents(req.LocalPath, staged); err != nil {
			return result, err
		}
	}
	siteDir := filepath.Join(staging, "site")
	// `zirmeto-nc publish` re-checks the embedded integrity fail-closed (format
	// tag, manifest digests, audio identity) and emits the one-entry catalog.
	if err := imp.runZirmeto(ctx, []string{"publish", staged, "--out", siteDir}); err != nil {
		if ctx.Err() == nil && zirmetoRefusedTheFile(err) {
			return result, fmt.Errorf("%s: %w", importInvalidPrefix, err)
		}
		return result, fmt.Errorf("validate: %w", err)
	}
	catalog, ok, err := loadSiteCatalog(siteDir)
	if err != nil {
		return result, err
	}
	if !ok || len(catalog.Meetings) == 0 {
		// publish skips a file it cannot read as a meeting.
		return result, fmt.Errorf("%s: validation found no meeting in the file", importInvalidPrefix)
	}
	if len(catalog.Meetings) != 1 {
		return result, fmt.Errorf("validation did not describe exactly one meeting")
	}
	entry := catalog.Meetings[0]
	assets, err := catalogEntryAssets(entry)
	if err != nil || len(assets) != 1 || assets[0] != filepath.Join("meetings", req.ImportID+ext) {
		return result, fmt.Errorf("validation did not describe the staged recording")
	}
	// The site holds a full copy of the recording that nothing reads past
	// this point; dropping it now keeps the import at one copy on the work
	// volume while it delivers (importDiskNeed counts on that).
	if err := os.RemoveAll(siteDir); err != nil {
		return result, fmt.Errorf("remove the validation copy: %w", err)
	}

	// Retention anchors on the meeting's own dates (the standard policy), so a
	// file that cannot state them cannot be managed and is refused up front.
	times, err := imp.inspectMeetingTimes(ctx, staged)
	if err != nil {
		return result, err
	}
	if strings.TrimSpace(times.CreatedAtUTC) == "" {
		return result, fmt.Errorf("the meeting carries no createdAtUtc timestamp, so retention could never establish its age; it cannot be imported")
	}
	result.CreatedAtUTC, result.RecordedAtLocal, result.RecordedAtUTC = times.CreatedAtUTC, times.RecordedAtLocal, times.RecordedAtUTC
	if shown, err := runAnnotateShow(ctx, s.zirmetoBin, staged); err == nil {
		if digest := strings.TrimSpace(shown.AudioOpusSHA256); digest != "" {
			result.ContentID = "mtg_" + strings.ToLower(digest)
		}
	}
	result.SourceRoomID = catalogStringFieldRaw(entry, "roomId")
	releaseContent, err := s.refuseDuplicateImport(ctx, req, result.ContentID)
	if err != nil {
		return result, err
	}
	defer releaseContent()

	// --- deliver ----------------------------------------------------------
	report(importStateDelivering, "delivering")
	if !ncAccessSubstrate.usable() {
		s.cfg.preflightDirectShares(ctx, s.logger)
	}
	if !ncAccessSubstrate.usable() {
		snap := ncAccessSubstrate.snapshot(publishSinkNextcloudFiles)
		return result, fmt.Errorf("Nextcloud recording shares are not ready (%s: %s)", snap.Step, snap.Detail)
	}
	format, ok := meetingFormatOf(ext)
	if !ok {
		return result, fmt.Errorf("unsupported meeting format %q", ext)
	}
	ref := meetingRef{ID: req.ImportID, Format: format}
	// A re-run goes back over the file the first run delivered, wherever it
	// is now: found by its Nextcloud id. A first delivery gets a readable
	// name (#475).
	contentID := result.ContentID
	ours := func(fileContent, _ string) bool { return contentID != "" && fileContent == contentID }
	target, err := s.rt.meetingDeliveryTarget(ctx, s.cfg, s.client, entry, ref, ours)
	if err != nil {
		return result, err
	}
	remote := target.remote
	name := path.Base(remote)
	for _, dir := range recordingsTreeDirs(ncRecordingsRoot) {
		if err := s.cfg.davMkcol(ctx, s.client, ncRecordingsOwner, dir); err != nil {
			return result, fmt.Errorf("create private archive directory %s: %w", dir, err)
		}
	}
	release, err := annotationWriteLocks.acquire(ctx, ref.ID)
	if err != nil {
		return result, err
	}
	defer release()
	if err := s.cfg.meetingNotRetiredByID(ctx, req.ImportID); err != nil {
		return result, err
	}
	info, err := os.Stat(staged)
	if err != nil || info.Size() <= 0 {
		return result, fmt.Errorf("staged recording is missing or empty: %v", err)
	}
	localDigest, err := fileSHA256(staged)
	if err != nil {
		return result, err
	}
	before, err := s.cfg.davPropfindLeafState(ctx, s.client, ncRecordingsOwner, remote)
	if err != nil {
		return result, fmt.Errorf("inspect delivered recording: %w", err)
	}
	item := upload{meetingID: ref.ID, local: staged, remote: remote, size: info.Size()}
	// A pre-existing leaf under a minted stem can only be this import's own
	// interrupted attempt, so equal bytes are already delivered and different
	// bytes are a truncated upload to replace. Marks cannot have accrued on it
	// before the import finished sharing it, so no carry is attempted. An
	// attempt can stop after its upload landed but before it was verified
	// and its marks recorded, so a re-run still does those.
	alreadyDelivered := before.Exists && strings.EqualFold(strings.TrimSpace(before.Checksum), localDigest)
	if alreadyDelivered {
		if err := s.confirmAssetDelivery(ctx, item); err != nil {
			return result, err
		}
	} else if err := s.putAssetBytes(ctx, item, ""); err != nil {
		return result, err
	}
	after, err := s.cfg.davPropfindLeafState(ctx, s.client, ncRecordingsOwner, remote)
	if err != nil || !after.Exists || after.FileID <= 0 {
		return result, fmt.Errorf("Nextcloud did not report a file ID for %s after upload: %v", remote, err)
	}
	if before.Exists && before.FileID > 0 && before.FileID != after.FileID {
		return result, fmt.Errorf("Nextcloud changed %s from file ID %d to %d; re-run the import", remote, before.FileID, after.FileID)
	}
	if target.replaces != nil {
		if err := s.rt.replaceMeetingFile(ctx, s.cfg, s.client, *target.replaces, ref, after.FileID, remote); err != nil {
			return result, err
		}
	}
	result.DeliveredName, result.FileID = name, after.FileID
	result.ImportedAtUTC = nowUTCString()

	if s.rt.meetingMetadata != nil {
		stamped, err := stampImportedEntry(entry, req.CreatedBy, result.ImportedAtUTC, req.Uploaded)
		if err != nil {
			return result, err
		}
		if err := s.rt.meetingMetadata.Put(ctx, after.FileID, ref, stamped); err != nil {
			return result, fmt.Errorf("index recording metadata: %w", err)
		}
	}

	// Adopt the retention lifecycle eagerly: the provenance that the inventory
	// pass would otherwise have to re-establish is in hand right now.
	lifecycle := meetingLifecycle{
		CreatedAtUTC:    times.CreatedAtUTC,
		RecordedAtLocal: times.RecordedAtLocal,
		RecordedAtUTC:   times.RecordedAtUTC,
		Name:            ref.ID,
		Format:          ref.Format,
		FileID:          after.FileID,
		Path:            remote,
		State:           "active",
	}
	if err := setMeetingRetentionAge(&lifecycle); err != nil {
		return result, fmt.Errorf("establish meeting age: %w", err)
	}
	if err := s.rt.store.adoptMeetingLifecycle(ctx, lifecycle); err != nil {
		return result, fmt.Errorf("adopt retention lifecycle: %w", err)
	}
	if result.ContentID != "" {
		if err := s.rt.store.recordMeetingContent(ctx, ref.ID, result.ContentID); err != nil {
			return result, fmt.Errorf("record which recording the meeting holds: %w", err)
		}
	}

	// --- share ------------------------------------------------------------
	report(importStateSharing, "sharing")
	audience := append([]sharePrincipal{{Type: "user", ID: req.CreatedBy}}, req.Audience...)
	// public=true grants read+reshare, the same bits a public Talk room's
	// recording gets: recipients may pass the meeting along (D-828 decision D1),
	// and reconcileRecordingShares already falls back to read-only where
	// instance policy refuses the reshare bit.
	// Imports share through the same path, so their shares carry a note too,
	// worded for an import; its facts come from the entry indexed and the
	// lifecycle adopted above.
	note := s.rt.meetingFactsFor(ctx, req.ImportID).shareNote(true)
	skipped, err := s.cfg.reconcileRecordingShares(ctx, s.client, remote, audience, true, shareImport, note)
	var refused *starterShareRefusedError
	if errors.As(err, &refused) {
		return result, fmt.Errorf("the meeting could not be shared with you, the importer (%s): %w", refused.Starter, refused.Err)
	}
	if err != nil {
		return result, err
	}
	// Nextcloud's limit on new shares holds nobody's import back: the meeting
	// is added, and those it held back are recorded as waiting.
	result.SharedWith = len(audience) - len(skipped)
	if len(skipped) > 0 {
		result.NotSharedWith = skipped
	}

	// --- index ------------------------------------------------------------
	report(importStateIndexing, "indexing")
	result.SearchIndexed = imp.indexDelivered(ctx, item, ref.ID, staged, localDigest)
	return result, nil
}

// completeShares shares a done import's meeting with those Nextcloud's limit
// on new shares held back, and only them (#484): anyone shared with at import
// time and removed by hand since is not added back. It returns who is still
// waiting (the limit held again) and whom Nextcloud refused this time. A
// meeting retired since has nobody left to share with.
func (imp *meetingImporter) completeShares(ctx context.Context, job ImportJob) (waiting, refused []skippedShare, err error) {
	s := imp.sink
	if job.DeliveredName == "" || len(job.Sharing.Waiting) == 0 {
		return nil, nil, nil
	}
	// An imported meeting's id is its import's, whatever its file is called.
	id := job.ID
	if s.cfg.retiredMeetingReasonByID(ctx, id) != "" {
		return nil, nil, nil
	}
	// The lock publication, re-share and retirement take, so the meeting
	// cannot be retired between the check below and the shares being made.
	release, err := annotationWriteLocks.acquire(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	remote, err := s.cfg.ownerMeetingFileNow(ctx, s.client, id)
	if errors.Is(err, errMeetingRetired) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// The reconciler takes the importer first; in shareComplete that entry
	// is never shared with, and the importer is again among the rest only if
	// waiting.
	audience := []sharePrincipal{{Type: "user", ID: job.CreatedBy}}
	for _, principal := range job.Sharing.Waiting {
		audience = append(audience, sharePrincipal{Type: principal.Type, ID: principal.ID})
	}
	note := s.rt.meetingFactsFor(ctx, job.ID).shareNote(true)
	// The meeting is added already, so a refusal now is reported, never fatal.
	skipped, err := s.cfg.reconcileRecordingShares(ctx, s.client, remote, audience, true, shareComplete, note)
	if err != nil {
		return nil, nil, err
	}
	return deferredShares(skipped), refusedShares(skipped), nil
}

// importIndexTimeout bounds the indexing that finishes an import once its
// meeting is delivered and shared.
const importIndexTimeout = 2 * time.Minute

// indexDelivered makes a delivered, shared meeting's marks and words
// searchable. By now a cancel or a shutdown comes too late to undo the
// import, which is recorded as done, so the indexing runs to the end through
// either, bounded by importIndexTimeout: stopped halfway, it would leave a
// done meeting that search cannot find until an administrator repairs the
// index. A process killed meanwhile leaves the row unfinished, and the
// startup requeue re-runs the whole import, which is idempotent.
func (imp *meetingImporter) indexDelivered(ctx context.Context, item upload, name, staged, digest string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), importIndexTimeout)
	defer cancel()
	imp.sink.indexDeliveredMarks(ctx, []upload{item}, nil)
	return imp.ingestSearchRows(ctx, name, staged, digest)
}

// ingestSearchRows makes the imported meeting searchable from its own words —
// the archive-backfill granularity, since an import has no producer bundle.
// Failure is non-fatal and recorded, the same contract publish-time ingest has.
func (imp *meetingImporter) ingestSearchRows(ctx context.Context, name, local, containerDigest string) bool {
	rt := imp.sink.rt
	if rt == nil || rt.searchStore == nil {
		return false
	}
	words, err := transcriptWordsFromOpus(ctx, imp.sink.zirmetoBin, local)
	if err != nil {
		imp.logf("import search ingest: %s: %v", name, err)
		if err := rt.searchStore.MarkUnavailable(ctx, name, searchIngestReasonUnreadable); err != nil {
			imp.logf("import search ingest: %s: recording the failure failed too: %v", name, err)
		}
		return false
	}
	rows := deriveSearchRowsFromWords(words)
	if len(rows) == 0 {
		// Empty words alone cannot distinguish silence from disabled or failed
		// transcription, and an import has no bundle manifest to consult.
		if err := rt.searchStore.MarkUnavailable(ctx, name, searchIngestReasonNoSegments); err != nil {
			imp.logf("import search ingest: %s: %v", name, err)
		}
		return false
	}
	if err := rt.searchStore.ReplaceMeeting(ctx, name, containerDigest, searchRowSourceWords, rows); err != nil {
		imp.logf("import search ingest: %s: %v", name, err)
		return false
	}
	return true
}

func (imp *meetingImporter) logf(format string, args ...any) {
	if imp.sink.logger != nil {
		imp.sink.logger.Printf(format, args...)
	}
}

// inspectMeetingTimes runs `zirmeto-nc inspect --meeting-times`: the same reader
// retention uses to establish a delivered meeting's age.
func (imp *meetingImporter) inspectMeetingTimes(ctx context.Context, file string) (meetingTimes, error) {
	ctx, cancel := context.WithTimeout(ctx, importCLITimeout)
	defer cancel()
	cmd := zirmetoCommand(ctx, imp.sink.zirmetoBin, "inspect", "--meeting-times", file)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return meetingTimes{}, fmt.Errorf("read meeting times: %w: %s", err, tailOfOutput(stderr.String()))
	}
	var times meetingTimes
	if err := json.Unmarshal(out, &times); err != nil {
		return meetingTimes{}, fmt.Errorf("decode meeting times: %w", err)
	}
	return times, nil
}

func (imp *meetingImporter) runZirmeto(ctx context.Context, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, importCLITimeout)
	defer cancel()
	cmd := zirmetoCommand(ctx, imp.sink.zirmetoBin, args...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("zirmeto %s: %w: %s", args[0], err, tailOfOutput(output.String()))
	}
	return nil
}

// zirmetoRefusedTheFile tells a CLI run that refused the file from one that
// could not do its work. The CLI exits 1 either way, so only an exit with a
// code counts (not a process killed by a time limit, nor a binary that would
// not start), and not one whose output says the disk is full. Read as an
// invalid file, it is shown as one (#510); anything else is a plain failure.
func zirmetoRefusedTheFile(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 {
		return false
	}
	return !strings.Contains(strings.ToLower(err.Error()), "no space left on device")
}

// zirmetoCommand prepares one run of the zirmeto CLI on a file a caller
// supplied. Two things every such run needs: its own process group with a
// cancel that kills the group, so a canceled import does not leave an ffmpeg
// grandchild reading the file to the end (`inspect` and `annotate` spawn one
// for Opus input); and an environment without the operator's own credentials,
// since any logged-in caller can make the operator run this (D-700).
func zirmetoCommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = contextChildEnv(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	return cmd
}

func tailOfOutput(out string) string {
	out = strings.TrimSpace(out)
	if len(out) > 1000 {
		out = out[len(out)-1000:]
	}
	return out
}

// sniffPortableMeetingExtension decides whether an uploaded file is an Ogg/Opus
// portable meeting or a transcription-only JSON document — by content, never by
// the name it arrived under, mirroring how the published routes tolerate a
// recipient's rename. The CLI still validates the contract; this only picks the
// extension the archive stores it under, which is what classifies its format.
func sniffPortableMeetingExtension(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := f.Read(head)
	head = head[:n]
	if bytes.HasPrefix(head, []byte("OggS")) {
		return ".opus", nil
	}
	if trimmed := bytes.TrimLeft(bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF}), " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '{' {
		return ".json", nil
	}
	return "", errNotPortableMeeting
}

// The room every imported meeting is filed under. One bucket for all of them,
// whoever imported and whoever it was shared with: a meeting you imported is
// there, and so is one somebody shared with you. The id is deliberately not
// in the rm_<hex> shape a derived Talk room id has, so it can never be
// mistaken for one, and it is stable across installations so a meeting
// re-exported from here still names the same bucket.
const (
	importedRoomID   = "imported"
	importedRoomName = "Imported meetings"
	// Meetings built here from an uploaded recording have their own bucket:
	// filing them with imported ones would say they came from another
	// archive. Same id shape rules as above.
	uploadedRoomID   = "uploaded"
	uploadedRoomName = "Uploaded meetings"
)

// stampImportedEntry records the local-only provenance on the catalog entry:
// who brought the meeting in and when, and files it under the Imported
// meetings room in place of the source room — or, for a meeting built from an
// uploaded recording, as "uploaded" under Uploaded meetings. Everything else
// the entry carries came out of the file. Visible to everyone the meeting is
// shared with — it is attribution, the same way marks carry their authors.
func stampImportedEntry(entry json.RawMessage, importedBy, importedAtUTC string, uploaded bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry, &fields); err != nil {
		return nil, err
	}
	stamp, err := json.Marshal(map[string]string{"by": importedBy, "atUtc": importedAtUTC})
	if err != nil {
		return nil, err
	}
	field, id, label := "imported", importedRoomID, importedRoomName
	if uploaded {
		field, id, label = "uploaded", uploadedRoomID, uploadedRoomName
	}
	fields[field] = stamp
	roomID, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	roomName, err := json.Marshal(label)
	if err != nil {
		return nil, err
	}
	fields["roomId"] = roomID
	fields["roomName"] = roomName
	return json.Marshal(fields)
}

// catalogStringFieldRaw reads one optional string field off a raw entry.
func catalogStringFieldRaw(entry json.RawMessage, field string) string {
	var fields map[string]any
	if err := json.Unmarshal(entry, &fields); err != nil {
		return ""
	}
	return catalogStringField(fields, field)
}

// copyFileContents is the fallback when the staged upload and the import
// scratch directory are on different filesystems and a hard link is refused.
func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
