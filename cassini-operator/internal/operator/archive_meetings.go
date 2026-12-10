package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Which meeting an archive file holds (#475, part 1b). A file's name says
// nothing a program may rely on: it is for people, and once files get
// readable names it is a date and a title. What names the meeting is, in
// order:
//
//  1. the lifecycle row with the file's Nextcloud id, which publishing and
//     importing write as soon as the file is in place;
//  2. a name of the form <meeting id>.<ext>, which every file had before
//     readable names, until the one-off rename pass;
//  3. the file's own tags: the content id (CASSINI_MEETING_ID) an import or
//     a recorded meeting holds, then the recording's job (CASSINI_JOB_ID).
//
// The extension still gives the format, which readable names keep.

// archiveTagReads remembers what a file's tags said, by Nextcloud file id: a
// meeting for good (a file keeps its id and its meeting), no meeting for
// archiveUnknownTagsTTL, after which the file is read again in case Cassini
// has learnt of it since.
var archiveTagReads sync.Map // int64 -> archiveTagRead

type archiveTagRead struct {
	ref meetingRef
	at  time.Time
}

const archiveUnknownTagsTTL = time.Hour

// archiveMeetingRefs maps each listed file (Nextcloud file id to name) to
// the meeting it holds. A file none of the three ways names is left out and
// logged once.
func (c ExAppConfig) archiveMeetingRefs(ctx context.Context, client *http.Client, names map[int64]string) map[int64]meetingRef {
	refs, _ := c.archiveMeetingRefsBySource(ctx, client, names)
	return refs
}

// archiveMeetingRefsBySource is archiveMeetingRefs, also answering which
// files only their tags tie to a meeting: a copy made in Files carries its
// original's tags, so those are the weakest claim.
func (c ExAppConfig) archiveMeetingRefsBySource(ctx context.Context, client *http.Client, names map[int64]string) (map[int64]meetingRef, map[int64]bool) {
	refs := make(map[int64]meetingRef, len(names))
	fromTags := map[int64]bool{}
	var rows map[int64]meetingLifecycle
	if c.lifecycle != nil {
		var err error
		if rows, err = c.lifecycle.meetingLifecyclesByFileID(ctx); err != nil {
			log.Printf("archive: read the lifecycle ledger: %v (names and tags decide)", err)
		}
	}
	for fileID, name := range names {
		format, ok := meetingFormatOf(name)
		if !ok {
			continue
		}
		if row, ok := rows[fileID]; ok && validMeetingID(row.Name) {
			refs[fileID] = meetingRef{ID: row.Name, Format: row.Format}
			c.followMovedFile(ctx, row, name)
			continue
		}
		if ref, ok := meetingRefFromFileName(name); ok && validMeetingID(ref.ID) && !strings.ContainsAny(ref.ID, "\r\n") && looksLikeMeetingID(ref.ID) {
			refs[fileID] = ref
			continue
		}
		if ref, ok := c.meetingFromTags(ctx, client, fileID, name, format); ok {
			refs[fileID] = ref
			fromTags[fileID] = true
		}
	}
	return refs, fromTags
}

// looksLikeMeetingID is whether a file name's stem can be an id Cassini
// minted: a ULID (job, import) or the older ids, none of which has a space
// or brackets. A readable name always has a space.
func looksLikeMeetingID(stem string) bool {
	return stem != "" && !strings.ContainsAny(stem, " ()")
}

// followMovedFile updates a lifecycle row whose file was renamed or moved
// within the meetings folder outside Cassini: the file id is the meeting,
// the path only where it is now.
func (c ExAppConfig) followMovedFile(ctx context.Context, row meetingLifecycle, name string) {
	now := ncRecordingsRoot + "/meetings/" + name
	if row.Path == now || c.lifecycle == nil {
		return
	}
	if err := c.lifecycle.moveMeetingLifecyclePath(ctx, row.Name, row.FileID, row.Path, now); err != nil {
		log.Printf("archive: meeting %s moved from %s to %s: %v", row.Name, row.Path, now, err)
	}
}

// meetingFromTags reads a file's tags to name its meeting.
func (c ExAppConfig) meetingFromTags(ctx context.Context, client *http.Client, fileID int64, name string, format meetingFormat) (meetingRef, bool) {
	if cached, ok := archiveTagReads.Load(fileID); ok {
		read := cached.(archiveTagRead)
		if read.ref.ID != "" || time.Since(read.at) < archiveUnknownTagsTTL {
			return read.ref, read.ref.ID != ""
		}
	}
	if c.lifecycle == nil || client == nil {
		return meetingRef{}, false
	}
	ref, err := c.readMeetingFromTags(ctx, client, name, format)
	if err != nil {
		if ctx.Err() != nil {
			return meetingRef{}, false
		}
		if !errors.Is(err, errNoMeetingInTags) && !errors.Is(err, errUnreadableTags) {
			// Nextcloud or the store failed, not the file: ask again next time.
			log.Printf("archive: cannot read which meeting %s (file %d) is: %v", name, fileID, err)
			return meetingRef{}, false
		}
		log.Printf("archive: %s (file %d) names no meeting Cassini knows: %v", name, fileID, err)
	}
	archiveTagReads.Store(fileID, archiveTagRead{ref: ref, at: time.Now()})
	return ref, ref.ID != ""
}

// errNoMeetingInTags is a file whose tags name no meeting this Cassini has,
// and errUnreadableTags one whose tags cannot be read at all. Either is an
// answer about the file, remembered for archiveUnknownTagsTTL.
var (
	errNoMeetingInTags = errors.New("its tags name no meeting here")
	errUnreadableTags  = errors.New("its tags cannot be read")
)

// bodyErrReader remembers a failure reading a body, so a download cut short
// is told apart from a file whose contents make no sense.
type bodyErrReader struct {
	r   io.Reader
	err error
}

func (b *bodyErrReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

func (c ExAppConfig) readMeetingFromTags(ctx context.Context, client *http.Client, name string, format meetingFormat) (meetingRef, error) {
	resp, err := c.davGet(ctx, client, ncRecordingsOwner, ncRecordingsRoot+"/meetings/"+name)
	if err != nil {
		return meetingRef{}, err
	}
	defer drainClose(resp.Body)
	body := &bodyErrReader{r: resp.Body}
	contentID, jobID, err := meetingTagsFrom(body, format)
	if body.err != nil {
		return meetingRef{}, fmt.Errorf("read %s: %w", name, body.err)
	}
	if err != nil {
		return meetingRef{}, fmt.Errorf("%w: %v", errUnreadableTags, err)
	}
	store := c.lifecycle
	if contentID != "" {
		if id, ok, err := store.doneImportWithContent(ctx, contentID); err != nil {
			return meetingRef{}, err
		} else if ok {
			return meetingRef{ID: id, Format: format}, nil
		}
		held, err := store.meetingsWithContent(ctx, contentID)
		if err != nil {
			return meetingRef{}, err
		}
		if len(held) == 1 {
			return meetingRef{ID: held[0], Format: format}, nil
		}
	}
	if jobID != "" && validMeetingID(jobID) {
		if _, err := store.GetJob(ctx, jobID); err == nil {
			return meetingRef{ID: jobID, Format: format}, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return meetingRef{}, err
		}
	}
	return meetingRef{}, errNoMeetingInTags
}

// meetingTagsFrom reads a meeting file's content id and job id, whichever it
// carries: from the head of a recording, or from a transcription document.
func meetingTagsFrom(r io.Reader, format meetingFormat) (contentID, jobID string, err error) {
	var tags map[string]string
	if format == meetingFormatJSON {
		if tags, err = transcriptionTags(r); err != nil {
			return "", "", err
		}
	} else if tags, err = readOpusTags(r, []string{"CASSINI_MEETING_ID", "CASSINI_JOB_ID"}, opusTagsHeadLimit); err != nil {
		return "", "", err
	}
	if id := strings.ToLower(strings.TrimSpace(tags["CASSINI_MEETING_ID"])); validContentID(id) {
		contentID = id
	}
	return contentID, strings.TrimSpace(tags["CASSINI_JOB_ID"]), nil
}
