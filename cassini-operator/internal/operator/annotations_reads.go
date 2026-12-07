package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
)

func (s *annotationService) readDocument(ctx context.Context, caller, meetingID, opusName, relPath string) (annotateResult, error) {
	if err := s.exapp.meetingNotRetiredByID(ctx, meetingIDFromAnnotationsKey(opusName)); err != nil {
		return annotateResult{}, annotateNotFound(err)
	}
	store := s.rt.annotationReads()
	if store == nil {
		return annotateResult{}, &annotateFailure{status: 503, public: "annotations store unavailable", cause: fmt.Errorf("annotations store unavailable")}
	}
	relPath, err := s.authorizeRecording(ctx, caller, opusName)
	if err != nil {
		return annotateResult{}, err
	}
	result, err := store.document(ctx, opusName)
	if errors.Is(err, sql.ErrNoRows) {
		var state string
		if e := store.db.QueryRowContext(ctx, `SELECT state FROM meeting_annotations WHERE opus_name=?`, opusName).Scan(&state); e == nil && state == annotationsStateUnavailable {
			return annotateResult{}, &annotateFailure{status: 502, public: "the recording's annotations could not be read", cause: err}
		}
		s.importDocument(caller, meetingID, opusName, relPath)
		return annotateResult{}, &annotateFailure{status: 503, public: "annotations are preparing; retry shortly", cause: err}
	}
	if err != nil {
		return annotateResult{}, &annotateFailure{status: 503, public: "annotations store unavailable", cause: err}
	}
	return result, nil
}

// authorizeRecording checks, as the caller and right now, that Nextcloud still
// lets them read the recording: the share list a request starts from can name
// a share Nextcloud has since stopped honouring (expired, user disabled, a
// file-level denial). It returns the recording's current path for the caller,
// which may differ from the listed one if they renamed the share since.
func (s *annotationService) authorizeRecording(ctx context.Context, caller, opusName string) (string, error) {
	currentPath, err := s.exapp.currentRecordingPath(ctx, s.client, caller, opusName, s.exapp.meetingMetadata)
	if errors.Is(err, errRecordingNotShared) {
		return "", annotateNotFound(fmt.Errorf("recording is no longer shared with caller"))
	}
	if err != nil {
		return "", annotateUnavailable(err)
	}
	// Check the current leaf permission without downloading its media bytes.
	identity := caller
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.exapp.davFileURL(identity, currentPath), nil)
	if err != nil {
		return "", annotateUnavailable(err)
	}
	s.exapp.setAppAPIDAVHeadersForUser(req, identity)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", annotateUnavailable(err)
	}
	drainClose(resp.Body)
	if deniedOrAbsent(resp.StatusCode) {
		return "", annotateNotFound(fmt.Errorf("annotation access denied: %d", resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		return "", annotateUnavailable(fmt.Errorf("annotation access check: %d", resp.StatusCode))
	}
	return currentPath, nil
}

var annotationImportSlots = make(chan struct{}, 2)

// Catalog reads keep skipped imports discoverable without putting media I/O on
// the request path. Only caller-visible recordings may trigger an import.
func (s *annotationService) importListedDocuments(ctx context.Context, caller string, entries []catalogHydration) {
	store := s.rt.annotationReads()
	if store == nil {
		return
	}
	rows, err := store.db.QueryContext(ctx, `SELECT v.value FROM json_each(?) v
 LEFT JOIN annotation_head h ON h.opus_name=v.value
 LEFT JOIN meeting_annotations m ON m.opus_name=v.value
 WHERE h.opus_name IS NULL AND (m.state IS NULL OR m.state!=?)`, namesJSON(visibleOpusNames(entries)), annotationsStateUnavailable)
	if err != nil {
		s.logf("annotations: find missing imports: %v", err)
		return
	}
	missing := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			break
		}
		missing[name] = true
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		s.logf("annotations: read missing imports: %v", err)
		return
	}
	for _, entry := range entries {
		if missing[entry.opusName] && isMeetingFile(entry.opusName) {
			rel, err := s.exapp.recipientRecordingPath(ctx, s.client, caller, entry.opusName, s.exapp.meetingMetadata)
			if err != nil {
				continue
			}
			s.importDocument(caller, entry.id, entry.opusName, rel)
		}
	}
}

func (s *annotationService) importDocument(caller, meetingID, opusName, relPath string) {
	if _, busy := s.imports.LoadOrStore(relPath, true); busy {
		return
	}
	ctx := s.rt.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.background(func() {
		defer s.imports.Delete(relPath)
		// Keep discovered imports queued instead of dropping every recording
		// beyond the two active downloads. Shutdown cancels queued work too.
		select {
		case annotationImportSlots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-annotationImportSlots }()
		ctx, cancel := context.WithTimeout(ctx, annotateRequestTimeout)
		defer cancel()
		store := s.rt.annotationReads()
		if _, err := store.document(ctx, opusName); err == nil {
			return
		}
		// File writers and importers must agree on which delivered version was read.
		unlock, err := annotationWriteLocks.acquire(ctx, opusName)
		if err != nil {
			return
		}
		defer unlock()
		if err := s.exapp.meetingNotRetiredByID(ctx, meetingIDFromAnnotationsKey(opusName)); err != nil {
			return
		}
		result, err := s.showMeeting(ctx, caller, meetingID, relPath)
		if err == nil {
			err = store.Record(ctx, opusName, result)
		} else if annotateExitCode(err) != 0 && ctx.Err() == nil {
			// Download succeeded and the CLI rejected the content. Transient DAV
			// and process-launch errors leave the document eligible for retry.
			if markErr := store.MarkUnavailable(ctx, opusName, ""); markErr != nil {
				s.logf("annotations: mark unreadable meeting=%s: %v", meetingID, markErr)
			}
		}
		if err != nil {
			s.logf("annotations: import meeting=%s: %v", meetingID, err)
		}
	}) {
		s.imports.Delete(relPath)
	}
}
