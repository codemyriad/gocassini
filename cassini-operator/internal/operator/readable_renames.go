package operator

import (
	"context"
	"encoding/json"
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
// the metadata index and its title as Browse shows it, a rename first. nil
// when the index has no entry for the file: the name would be a guess.
func (rt *Runtime) readableNameEntry(ctx context.Context, meetingID string, fileID int64) json.RawMessage {
	if rt.meetingMetadata == nil {
		return nil
	}
	entries, err := rt.meetingMetadata.EntriesFor(ctx, []int64{fileID})
	if err != nil || len(entries[fileID]) == 0 {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal(entries[fileID], &fields); err != nil {
		return nil
	}
	if store := rt.annotationReads(); store != nil {
		if titles, err := store.Titles(ctx, []string{meetingID}); err == nil && strings.TrimSpace(titles[meetingID]) != "" {
			fields["title"] = titles[meetingID]
		}
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return out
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
	entry := rt.readableNameEntry(ctx, meetingID, row.FileID)
	if entry == nil {
		return false, nil
	}
	ref := meetingRef{ID: meetingID, Format: row.Format}
	current := path.Base(row.Path)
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
	if err := cfg.davMove(ctx, client, ncRecordingsOwner, row.Path, target); err != nil {
		return false, err
	}
	state, err := cfg.davPropfindLeafState(ctx, client, ncRecordingsOwner, target)
	if err != nil || !state.Exists || state.FileID != row.FileID {
		return true, fmt.Errorf("after moving %s to %s, Nextcloud does not show file %d there: %v", row.Path, target, row.FileID, err)
	}
	if err := rt.store.moveMeetingLifecyclePath(ctx, meetingID, row.FileID, row.Path, target); err != nil {
		return true, fmt.Errorf("record the move of %s to %s: %w", row.Path, target, err)
	}
	cfg.forgetOwnerListing()
	return true, nil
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
	var renamed, skipped, failed int
	for fileID, name := range names {
		ref, ok := meetingRefFromFileName(name)
		if !ok || !validMeetingID(ref.ID) || !looksLikeMeetingID(ref.ID) {
			continue // a readable name already, or not a meeting file
		}
		if ctx.Err() != nil {
			return failed, ctx.Err()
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

func (rt *Runtime) renameLegacyFile(ctx context.Context, cfg ExAppConfig, client *http.Client, ref meetingRef, fileID int64, remote string) (bool, error) {
	release, err := annotationWriteLocks.acquire(ctx, ref.ID)
	if err != nil {
		return false, err
	}
	defer release()
	if err := cfg.meetingNotRetiredByID(ctx, ref.ID); err != nil {
		return false, nil
	}
	entry := rt.readableNameEntry(ctx, ref.ID, fileID)
	if entry == nil {
		return false, nil // the index does not know the meeting yet
	}
	rt.adoptPublishedMeeting(ctx, ref, fileID, remote, entry)
	if row, ok, err := rt.store.meetingLifecycleByID(ctx, ref.ID); err != nil || !ok || row.FileID != fileID {
		return false, err // another file is this meeting's, or adoption failed (logged)
	}
	return rt.renameToReadable(ctx, cfg, client, ref.ID)
}
