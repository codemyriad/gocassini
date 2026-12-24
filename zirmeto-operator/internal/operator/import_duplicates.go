package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
)

// A file whose recording the archive already holds is not imported again
// (#475). Storing it twice would split one meeting's marks, titles and
// shares across two copies; sharing the existing meeting instead would hand
// its transcript and summary to anyone who has the audio, past whoever
// decides who may read it. So the import is refused, and says where the
// meeting is when the importer can already read it. When they cannot, it
// says nothing about the meeting: not its title, not who has it.

// The errors a duplicate import fails with; importFailureCode reads the code
// back from them. Reword one only together with importFailureCode.
const (
	importDuplicateMessage       = "this recording is already in Cassini, and you already have it"
	importDuplicateHiddenMessage = "this recording is already in Cassini, in a meeting you cannot see"

	importFailDuplicate       = "duplicate"        // the importer already has the meeting: open it
	importFailDuplicateHidden = "duplicate_hidden" // someone else has the meeting
)

// importContentLocks holds one content id from the duplicate check until the
// import has recorded its own, so two imports of one file cannot both pass.
var importContentLocks keyedLocks

// duplicateImportError is an import refused because a meeting already holds
// its recording. Visible says whether the importer can read that meeting.
type duplicateImportError struct {
	MeetingID string
	ContentID string
	Visible   bool
}

func (e *duplicateImportError) Error() string {
	if e.Visible {
		return importDuplicateMessage
	}
	return importDuplicateHiddenMessage
}

// existingMeetingFor is the meeting that already holds this recording, other
// than the import's own, or "" when none does. Of several it prefers one the
// caller can read.
func (s *nextcloudFilesPublishSink) existingMeetingFor(ctx context.Context, contentID, ownID, caller string) (meetingID string, visible bool, err error) {
	held, err := s.rt.store.importHoldersOfContent(ctx, contentID)
	if err != nil {
		return "", false, fmt.Errorf("look for the recording in the archive: %w", err)
	}
	if len(otherMeetings(held, ownID)) == 0 {
		return "", false, nil
	}
	readable, err := readableMeetings(ctx, s.cfg, s.client, s.logger, caller)
	if err != nil {
		return "", false, err
	}
	meetingID, visible = pickExistingMeeting(held, ownID, readable)
	return meetingID, visible, nil
}

// otherMeetings is held without ownID.
func otherMeetings(held []string, ownID string) []string {
	others := make([]string, 0, len(held))
	for _, id := range held {
		if id != ownID {
			others = append(others, id)
		}
	}
	return others
}

// pickExistingMeeting chooses, of the meetings holding a recording other than
// ownID, the first the caller can read, or else the first.
func pickExistingMeeting(held []string, ownID string, readable map[string]bool) (meetingID string, visible bool) {
	others := otherMeetings(held, ownID)
	for _, id := range others {
		if readable[id] {
			return id, true
		}
	}
	if len(others) == 0 {
		return "", false
	}
	return others[0], false
}

// readableMeetings is the set of meetings the caller can read, by the same
// access check search and the catalog use.
func readableMeetings(ctx context.Context, cfg ExAppConfig, client *http.Client, logger *log.Logger, caller string) (map[string]bool, error) {
	entries, err := cfg.visibleMeetings(ctx, client, caller, logger, "import duplicate check")
	if err != nil {
		return nil, fmt.Errorf("check who can read the meeting that already holds this recording: %w", err)
	}
	readable := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.opusName != "" {
			readable[entry.opusName] = true
		}
	}
	return readable, nil
}

// refuseDuplicateImport fails an import whose recording a meeting already
// holds. It returns a release that must be called once the import has
// recorded its own content id, or has failed: until then no other import of
// the same recording can pass the check.
func (s *nextcloudFilesPublishSink) refuseDuplicateImport(ctx context.Context, req meetingImportRequest, contentID string) (func(), error) {
	if contentID == "" {
		return func() {}, nil
	}
	release, err := importContentLocks.acquire(ctx, contentID)
	if err != nil {
		return nil, err
	}
	existing, visible, err := s.existingMeetingFor(ctx, contentID, req.ImportID, req.CreatedBy)
	if err != nil {
		release()
		return nil, err
	}
	if existing != "" {
		release()
		return nil, &duplicateImportError{MeetingID: existing, ContentID: contentID, Visible: visible}
	}
	return release, nil
}

// asDuplicateImport is the duplicate a failed import found, or nil.
func asDuplicateImport(err error) *duplicateImportError {
	var dup *duplicateImportError
	if errors.As(err, &dup) {
		return dup
	}
	return nil
}

// importDuplicatesRequest asks which of these content ids the archive holds.
type importDuplicatesRequest struct {
	ContentIDs []string `json:"contentIds"`
}

// importDuplicate is one content id the archive holds, and whether the caller
// can read a meeting holding it. The viewer opens that meeting by the content
// id, its catalog id; of a meeting they cannot read they learn only that it
// exists.
type importDuplicate struct {
	ContentID string `json:"contentId"`
	Visible   bool   `json:"visible"`
}

// serveDuplicates answers the Import sheet's check before upload: which of
// the files a person picked the archive already holds. The import re-checks
// before delivery; this spares the upload.
func (s *importService) serveDuplicates(w http.ResponseWriter, r *http.Request, caller string) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req importDuplicatesRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImportRequestBytes)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.ContentIDs) > importBatchLimit {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("at most %d files can be checked at once", importBatchLimit))
		return
	}
	ctx := r.Context()
	held := map[string][]string{}
	for _, raw := range req.ContentIDs {
		contentID := strings.ToLower(strings.TrimSpace(raw))
		if !validContentID(contentID) {
			writeJSONError(w, http.StatusBadRequest, "invalid content id")
			return
		}
		if _, seen := held[contentID]; seen {
			continue
		}
		ids, err := s.rt.store.importHoldersOfContent(ctx, contentID)
		if err != nil {
			s.logf("import duplicates: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "could not look for the recordings in the archive")
			return
		}
		held[contentID] = ids
	}
	duplicates := []importDuplicate{}
	var readable map[string]bool
	for contentID, ids := range held {
		if len(ids) == 0 {
			continue
		}
		if readable == nil {
			var err error
			if readable, err = readableMeetings(ctx, s.exapp, s.client, s.logger, caller); err != nil {
				s.logf("import duplicates: %v", err)
				writeJSONError(w, http.StatusBadGateway, "could not check which meetings you can read")
				return
			}
		}
		_, visible := pickExistingMeeting(ids, "", readable)
		duplicates = append(duplicates, importDuplicate{ContentID: contentID, Visible: visible})
	}
	sort.Slice(duplicates, func(i, j int) bool { return duplicates[i].ContentID < duplicates[j].ContentID })
	writeJSON(w, http.StatusOK, map[string]any{"duplicates": duplicates})
}
