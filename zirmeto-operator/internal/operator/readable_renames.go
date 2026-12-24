package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
)

// Renaming files (#475, part 3). A meeting's file keeps the readable name its
// title and day give: when someone renames the meeting in Cassini, its file
// in the owner's archive is moved to the new name once the rename has been
// written into it; and files from before readable names, called <id>.<ext>,
// are renamed by a pass at start. A move keeps the file's Nextcloud id, so
// its shares, marks and metadata stay with it.
//
// Only the owner's archive moves. Nextcloud keeps the name each recipient
// first received (their share mount is their own), so people a meeting was
// shared with before keep the old name until they rename it.

// davMove moves an owner file to a new path in the same folder, refusing to
// replace anything already there.
func (c ExAppConfig) davMove(ctx context.Context, client *http.Client, userID, from, to string) error {
	req, err := http.NewRequestWithContext(ctx, "MOVE", c.davFileURL(userID, from), nil)
	if err != nil {
		return err
	}
	c.setAppAPIDAVHeadersForUser(req, userID)
	req.Header.Set("Destination", c.davFileURL(userID, to))
	req.Header.Set("Overwrite", "F")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer drainClose(resp.Body)
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return fmt.Errorf("MOVE %s to %s -> %d", from, to, resp.StatusCode)
}

// readableNameEntry is what a meeting's file name is made of: its dates from
// the metadata index and its title as Browse shows it, a rename first. nil,
// without an error, when the index has no entry for the file: the name would
// be a guess. A store it cannot read is an error, never a guess either.
func (rt *Runtime) readableNameEntry(ctx context.Context, meetingID string, fileID int64) (json.RawMessage, error) {
	if rt.meetingMetadata == nil {
		return nil, nil
	}
	entries, err := rt.meetingMetadata.EntriesFor(ctx, []int64{fileID})
	if err != nil {
		return nil, fmt.Errorf("read the metadata of file %d: %w", fileID, err)
	}
	if len(entries[fileID]) == 0 {
		return nil, nil
	}
	var fields map[string]any
	if err := json.Unmarshal(entries[fileID], &fields); err != nil {
		return nil, fmt.Errorf("read the metadata of file %d: %w", fileID, err)
	}
	if store := rt.annotationReads(); store != nil {
		titles, err := store.Titles(ctx, []string{meetingID})
		if err != nil {
			return nil, fmt.Errorf("read the title of meeting %s: %w", meetingID, err)
		}
		if strings.TrimSpace(titles[meetingID]) != "" {
			fields["title"] = titles[meetingID]
		}
	}
	return json.Marshal(fields)
}

// renameToReadable moves a meeting's file to the readable name it should
// have, when it has any other. It answers whether the file moved. The caller
// holds the meeting's annotationWriteLocks, so nothing writes the file while
// it moves.
func (rt *Runtime) renameToReadable(ctx context.Context, cfg ExAppConfig, client *http.Client, meetingID string) (bool, error) {
	row, ok, err := rt.store.meetingLifecycleByID(ctx, meetingID)
	if err != nil || !ok || row.State != "active" || row.FileID <= 0 || row.Path == "" {
		return false, err
	}
	entry, err := rt.readableNameEntry(ctx, meetingID, row.FileID)
	if err != nil || entry == nil {
		return false, err
	}
	// The file may have been renamed or moved in Files since: move it from
	// where it is.
	from, err := cfg.currentMeetingPath(ctx, client, row)
	if err != nil {
		return false, err
	}
	current := path.Base(from)
	// A readable name keeps its day: only the title follows a rename.
	if day := isoDatePrefix.FindString(current); day != "" && !looksLikeMeetingID(strings.TrimSuffix(current, path.Ext(current))) {
		if entry, err = withNameDay(entry, day); err != nil {
			return false, err
		}
	}
	ref := meetingRef{ID: meetingID, Format: row.Format}
	for _, n := range append(append([]int(nil), readableShortIDLengths...), 0) {
		if readableMeetingName(entry, ref, n) == current {
			return false, nil
		}
	}
	nobodyElse := func(string, string) bool { return false }
	target, err := cfg.readableMeetingRemote(ctx, client, entry, ref, nobodyElse)
	if err != nil {
		return false, err
	}
	if err := cfg.davMove(ctx, client, ncRecordingsOwner, from, target); err != nil {
		return false, err
	}
	// Nextcloud took the move: record it before anything else can fail, or
	// the ledger would point at a path that no longer exists.
	cfg.forgetOwnerListing()
	if err := rt.store.moveMeetingLifecyclePath(ctx, meetingID, row.FileID, from, target); err != nil {
		return true, fmt.Errorf("record the move of %s to %s: %w", from, target, err)
	}
	if state, err := cfg.davPropfindLeafState(ctx, client, ncRecordingsOwner, target); err != nil || !state.Exists || state.FileID != row.FileID {
		rt.logger.Printf("WARNING: readable name: after moving %s to %s, Nextcloud does not show file %d there (%v); the next archive listing finds it by id", from, target, row.FileID, err)
	}
	return true, nil
}

// withNameDay fixes the day a name is made with (readableNameDayKey).
func withNameDay(entry json.RawMessage, day string) (json.RawMessage, error) {
	var fields map[string]any
	if err := json.Unmarshal(entry, &fields); err != nil {
		return nil, err
	}
	fields[readableNameDayKey] = day
	return json.Marshal(fields)
}

// renameAfterSync renames a meeting's file once an annotation write has
// landed in it: a rename in Cassini is written into the file first, and the
// name follows. Best effort; the next write, or the pass at start, retries.
func (s *annotationService) renameAfterSync(ctx context.Context, meetingID string) {
	if s.exapp.PublishSink != publishSinkNextcloudFiles || s.rt.store == nil {
		return
	}
	if moved, err := s.rt.renameToReadable(ctx, s.exapp, s.client, meetingID); err != nil {
		s.rt.logger.Printf("readable name: meeting=%s: %v (retried at the next write or start)", meetingID, err)
	} else if moved {
		s.rt.logger.Printf("readable name: meeting=%s renamed after its title", meetingID)
	}
}

// forgetOwnerListing drops the cached archive listing, which a move made
// stale.
func (c ExAppConfig) forgetOwnerListing() {
	if c.sharePaths == nil {
		return
	}
	c.sharePaths.mu.Lock()
	c.sharePaths.ownerExpires = time.Time{}
	c.sharePaths.mu.Unlock()
}

// startReadableNamesPass renames, in the background, the archive's files
// from before readable names. Each start runs it; once every file has a
// readable name it only lists the archive. It retries while Nextcloud
// refuses the app after an upgrade, as the content id backfill does.
func (rt *Runtime) startReadableNamesPass(cfg ExAppConfig) {
	if rt.store == nil || !cfg.Active || rt.resolvedPublishSinkName() != publishSinkNextcloudFiles {
		return
	}
	cfg.lifecycle = rt.store
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		ctx, cancel := context.WithTimeout(rt.ctx, meetingContentBackfillTimeout)
		defer cancel()
		client := &http.Client{Timeout: ncFilesUploadTimeout}
		wait := rt.meetingContentWait
		if wait == nil {
			wait = sleepCtx
		}
		for attempt := 0; ; attempt++ {
			failed, err := rt.renameLegacyFiles(ctx, cfg, client)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				rt.logger.Printf("ERROR: readable names: %v", err)
			}
			if err == nil && failed == 0 {
				return
			}
			if attempt >= len(searchRefillDelays) {
				rt.logger.Printf("WARNING: readable names gave up after %d attempts; the next start tries again", attempt+1)
				return
			}
			if !wait(ctx, searchRefillDelays[attempt]) {
				return
			}
		}
	}()
}

// renameLegacyFiles renames every <id>.<ext> file in the archive that this
// installation published or imported, adopting its lifecycle row first so
// the file is still found by id once its name says nothing. It answers how
// many it could not rename.
func (rt *Runtime) renameLegacyFiles(ctx context.Context, cfg ExAppConfig, client *http.Client) (int, error) {
	names, err := cfg.ownerRecordingNames(ctx, client)
	if err != nil {
		return 0, fmt.Errorf("list the archive: %w", err)
	}
	imports, err := rt.store.doneImportIDs(ctx)
	if err != nil {
		return 0, err
	}
	imported := map[string]bool{}
	for _, id := range imports {
		imported[id] = true
	}
	// A meeting with an <id>.opus and an <id>.json (0.4 never removed the
	// other format when a meeting was built again) leaves it unclear which
	// file is the meeting's. Map order would pick one at random, and the other
	// would never be retired, so such a meeting is left alone unless the
	// ledger already names its file; retention reports it the same way.
	legacy := map[string]int{}
	for _, name := range names {
		if ref, ok := meetingRefFromFileName(name); ok {
			legacy[ref.ID]++
		}
	}
	var renamed, skipped, failed int
	for fileID, name := range names {
		ref, ok := meetingRefFromFileName(name)
		if !ok || !validMeetingID(ref.ID) || !looksLikeMeetingID(ref.ID) {
			continue // a readable name already, or not a meeting file
		}
		if ctx.Err() != nil {
			return failed, ctx.Err()
		}
		if legacy[ref.ID] > 1 {
			if _, tracked, err := rt.store.meetingLifecycleByID(ctx, ref.ID); err != nil {
				return failed, err
			} else if !tracked {
				skipped++
				rt.logger.Printf("readable names: %s: the meeting has a file in each format, so which one is its file is unclear; both left unchanged", name)
				continue
			}
		}
		published, err := rt.store.HasSuccessfulPublish(ctx, ref.ID)
		if err != nil {
			return failed, err
		}
		if !published && !imported[ref.ID] {
			skipped++ // not this installation's: no provenance to rename it on
			continue
		}
		moved, err := rt.renameLegacyFile(ctx, cfg, client, ref, fileID, ncRecordingsRoot+"/meetings/"+name)
		switch {
		case err != nil:
			failed++
			rt.logger.Printf("readable names: %s: %v", name, err)
		case moved:
			renamed++
		default:
			skipped++
		}
	}
	if renamed > 0 || failed > 0 {
		rt.logger.Printf("readable names: renamed=%d skipped=%d failed=%d", renamed, skipped, failed)
	}
	return failed, nil
}

// anchorSourceLegacyRename marks a lifecycle row adopted by the one-time
// rename for a meeting whose catalog entry carries none of its dates. Its
// anchor is the adoption time, never an original age: like a delete request's
// row it is not frozen, so retention reads the dates from the file itself
// before it ages the meeting, and never ages it from the upgrade day.
const anchorSourceLegacyRename = "legacyRename"

// adoptLegacyMeeting adopts the lifecycle row of a meeting published before
// readable names, so its file is still found by id once renamed. An entry
// with a date ages it as a publish does; one without leaves its age to
// retention (anchorSourceLegacyRename) rather than starting it today.
func (rt *Runtime) adoptLegacyMeeting(ctx context.Context, ref meetingRef, fileID int64, remote string, entry json.RawMessage) {
	var times meetingTimes
	_ = json.Unmarshal(entry, &times)
	if times.CreatedAtUTC != "" || times.RecordedAtUTC != "" || times.RecordedAtLocal != "" {
		rt.adoptPublishedMeeting(ctx, ref, fileID, remote, entry)
		return
	}
	if _, ok, err := rt.store.meetingLifecycleByID(ctx, ref.ID); err != nil || ok {
		if err != nil {
			rt.logger.Printf("lifecycle: meeting=%s: %v (the retention pass will adopt it)", ref.ID, err)
		}
		return
	}
	m := meetingLifecycle{Name: ref.ID, Format: ref.Format, FileID: fileID, Path: remote, State: "active", Anchor: nowUTCString(), AnchorSource: anchorSourceLegacyRename}
	if err := rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
		rt.logger.Printf("lifecycle: meeting=%s: %v (the retention pass will adopt it)", ref.ID, err)
	}
}

func (rt *Runtime) renameLegacyFile(ctx context.Context, cfg ExAppConfig, client *http.Client, ref meetingRef, fileID int64, remote string) (bool, error) {
	release, err := annotationWriteLocks.acquire(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	defer release()
	if err := cfg.meetingNotRetiredByID(ctx, ref.ID); errors.Is(err, errMeetingRetired) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	entry, err := rt.readableNameEntry(ctx, ref.ID, fileID)
	if err != nil {
		return false, err
	}
	if entry == nil {
		return false, nil // the index does not know the meeting yet
	}
	rt.adoptLegacyMeeting(ctx, ref, fileID, remote, entry)
	row, ok, err := rt.store.meetingLifecycleByID(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("meeting %s could not be adopted (logged above)", ref.ID)
	}
	if row.FileID != fileID {
		return false, nil // another file is this meeting's
	}
	return rt.renameToReadable(ctx, cfg, client, ref.ID)
}
