package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// maxTranscriptionContentRead bounds how much of a transcript-only meeting
// (a .json document, whose tags follow its transcripts) is read to find its
// content id.
const maxTranscriptionContentRead = 256 << 20

// meetingContentBackfillTimeout bounds the one pass over the archive.
const meetingContentBackfillTimeout = 2 * time.Hour

// contentIDFrom reads the content id a meeting file carries: the
// CASSINI_MEETING_ID tag of a recording, or of a transcription document.
func contentIDFrom(r io.Reader, format meetingFormat) (string, error) {
	if format != meetingFormatJSON {
		return readContentID(r)
	}
	tags, err := transcriptionTags(r)
	if err != nil {
		return "", err
	}
	value, ok := tags["CASSINI_MEETING_ID"]
	if !ok {
		return "", errOpusTagNotFound
	}
	id := strings.ToLower(strings.TrimSpace(value))
	if !validContentID(id) {
		return "", fmt.Errorf("the document's CASSINI_MEETING_ID %q is not a content id", value)
	}
	return id, nil
}

// transcriptionTags are a transcription document's tags, by upper-case key.
func transcriptionTags(r io.Reader) (map[string]string, error) {
	var doc struct {
		Tags map[string]string `json:"tags"`
	}
	limited := &io.LimitedReader{R: r, N: maxTranscriptionContentRead + 1}
	if err := json.NewDecoder(limited).Decode(&doc); err != nil {
		if limited.N <= 0 {
			return nil, fmt.Errorf("the transcription document is larger than %d MiB", maxTranscriptionContentRead>>20)
		}
		return nil, fmt.Errorf("read the transcription document: %w", err)
	}
	tags := make(map[string]string, len(doc.Tags))
	for key, value := range doc.Tags {
		tags[strings.ToUpper(key)] = value
	}
	return tags, nil
}

// localContentID is the content id of a meeting file on this disk.
func localContentID(path string, format meetingFormat) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return contentIDFrom(f, format)
}

// recordPublishedContent records which recording a just-published meeting
// holds. Best effort: a meeting it misses is found by the next start's
// backfill, and until then only goes unrecognised as a duplicate.
func (rt *Runtime) recordPublishedContent(ctx context.Context, meeting meetingRef, local string) {
	contentID, err := localContentID(local, meeting.Format)
	if err == nil {
		err = rt.store.recordMeetingContent(ctx, meeting.ID, contentID)
	}
	if err != nil {
		rt.logger.Printf("content id: meeting=%s: %v (the next start's backfill will retry)", meeting.ID, err)
	}
}

// startMeetingContentBackfill records the content id of every archived
// meeting that has none yet, in the background: meetings from before the
// table existed, and any whose publish could not record it. Each start runs
// it; once every meeting is recorded it only lists the archive. A file that
// carries no content id (one from before the tag) is read again each start,
// at most its first megabyte for a recording: nothing remembers it, so a
// file upgraded later is still read.
func (rt *Runtime) startMeetingContentBackfill(cfg ExAppConfig) {
	if rt.store == nil || !cfg.Active || rt.resolvedPublishSinkName() != publishSinkNextcloudFiles {
		return
	}
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		ctx, cancel := context.WithTimeout(rt.ctx, meetingContentBackfillTimeout)
		defer cancel()
		rt.backfillMeetingContentUntilRead(ctx, cfg, &http.Client{Timeout: ncFilesUploadTimeout}, searchRefillDelays)
	}()
}

// backfillMeetingContentUntilRead runs the backfill again after delays[i]
// while the i-th pass could not reach the archive or some of its files. It
// starts seconds after the operator does, often while Nextcloud is still
// registering the app and refuses it (401, as the search refill met on
// staging). A file that was read but carries no content id is not retried.
func (rt *Runtime) backfillMeetingContentUntilRead(ctx context.Context, cfg ExAppConfig, client *http.Client, delays []time.Duration) {
	wait := rt.meetingContentWait
	if wait == nil {
		wait = sleepCtx
	}
	for attempt := 0; ; attempt++ {
		unreached, err := rt.backfillMeetingContent(ctx, cfg, client)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			rt.logger.Printf("ERROR: content id backfill: %v", err)
		}
		if err == nil && unreached == 0 {
			return
		}
		if attempt >= len(delays) {
			rt.logger.Printf("WARNING: content id backfill gave up after %d attempts; the next start tries again", attempt+1)
			return
		}
		rt.logger.Printf("content id backfill: attempt %d did not reach the whole archive; trying again in %s", attempt+1, delays[attempt])
		if !wait(ctx, delays[attempt]) {
			return
		}
	}
}

// backfillMeetingContent reads the content id of each listed meeting that
// has none recorded, and reports recordings the archive holds more than once.
// It answers how many files it could not reach: those are worth another try.
func (rt *Runtime) backfillMeetingContent(ctx context.Context, cfg ExAppConfig, client *http.Client) (int, error) {
	names, _, err := cfg.ownerRecordingInventory(ctx, client)
	if err != nil {
		return 0, fmt.Errorf("list the archive: %w", err)
	}
	known, err := rt.store.meetingsWithKnownContent(ctx)
	if err != nil {
		return 0, err
	}
	var recorded, unreadable, failed int
	for _, target := range backfillTargetsFromRefs(cfg.archiveMeetingRefs(ctx, client, names)) {
		if known[target.JobID] {
			continue
		}
		if ctx.Err() != nil {
			return failed, ctx.Err()
		}
		meeting := meetingRef{ID: target.JobID, Format: target.Format}
		contentID, err := rt.remoteContentID(ctx, cfg, client, meeting)
		if err == nil {
			err = rt.store.recordMeetingContent(ctx, meeting.ID, contentID)
		}
		if errors.Is(err, errMeetingRetired) {
			continue
		}
		if errors.Is(err, errNoContentID) {
			unreadable++
			rt.logger.Printf("content id backfill: meeting=%s: %v", meeting.ID, err)
			continue
		}
		if err != nil {
			failed++
			rt.logger.Printf("content id backfill: meeting=%s: %v", meeting.ID, err)
			continue
		}
		recorded++
	}
	if recorded > 0 || unreadable > 0 || failed > 0 {
		rt.logger.Printf("content id backfill: recorded=%d unreadable=%d failed=%d", recorded, unreadable, failed)
	}
	dups, err := rt.store.duplicatedContent(ctx)
	if err != nil {
		return failed, err
	}
	for content, ids := range dups {
		rt.logger.Printf("WARNING: the archive holds one recording in %d meetings (%s): %s", len(ids), content, strings.Join(ids, ", "))
	}
	return failed, nil
}

// errNoContentID marks a meeting file that was read but holds no usable
// content id. Reading it again gives the same answer, so it is not retried.
var errNoContentID = errors.New("no content id")

// remoteContentID reads a meeting's content id from its file in the owner's
// archive, stopping as soon as the tag is read.
func (rt *Runtime) remoteContentID(ctx context.Context, cfg ExAppConfig, client *http.Client, meeting meetingRef) (string, error) {
	rel, err := cfg.ownerMeetingFileAs(ctx, meeting)
	if err != nil {
		return "", err
	}
	resp, err := cfg.davGet(ctx, client, ncRecordingsOwner, rel)
	if err != nil {
		return "", err
	}
	defer drainClose(resp.Body)
	body := &bodyErrReader{r: resp.Body}
	contentID, err := contentIDFrom(body, meeting.Format)
	if body.err != nil {
		// A download cut short says nothing about the file: try again.
		return "", fmt.Errorf("read %s: %w", rel, body.err)
	}
	if errors.Is(err, errOpusTagNotFound) {
		return "", fmt.Errorf("%s carries no CASSINI_MEETING_ID tag: %w", rel, errNoContentID)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %v: %w", rel, err, errNoContentID)
	}
	return contentID, nil
}
