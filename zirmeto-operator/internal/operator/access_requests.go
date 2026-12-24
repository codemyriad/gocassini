package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Asking for access (#475). An import refused because someone else's meeting
// already holds the recording tells the importer nothing about that meeting.
// They can ask for it instead: Cassini sends a Nextcloud notification to the
// person who has the meeting (who started the recording, or imported it), and
// that person decides whether to share. The importer still learns nothing:
// not the title, not who was asked.

// The outcomes of a request, as the Import sheet shows them.
const (
	accessAsked        = "asked"         // the owner was notified
	accessAlreadyAsked = "already_asked" // the same person asked for this meeting this week
	accessVisible      = "visible"       // the requester can read the meeting now
	accessGone         = "gone"          // no meeting holds the recording any more
	accessNoOne        = "no_one"        // Cassini cannot tell whom to ask
	accessLimited      = "limited"       // too many requests today
	accessUnavailable  = "unavailable"   // notifications cannot be sent here
)

// accessRequestCooldown is how long one person's request for one meeting
// stands before they can ask again.
const accessRequestCooldown = 7 * 24 * time.Hour

// accessRequestDailyLimit caps how many owners one person can ask in a day.
const accessRequestDailyLimit = 10

// accessRequestLocks serialises requests by one person for one recording, so
// a double click sends one notification.
var accessRequestLocks keyedLocks

// accessRequestedAt is when requester last asked for meetingID, if they did.
func (s *Store) accessRequestedAt(ctx context.Context, requester, meetingID string) (time.Time, bool, error) {
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT asked_at FROM access_requests WHERE requester=? AND meeting_id=?`, requester, meetingID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("access request time %q: %w", at, err)
	}
	return parsed, true, nil
}

// accessRequestsSince counts the requests requester made at or after since.
func (s *Store) accessRequestsSince(ctx context.Context, requester string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_requests WHERE requester=? AND asked_at>=?`,
		requester, since.UTC().Format(time.RFC3339Nano)).Scan(&n)
	return n, err
}

// recordAccessRequest notes that requester asked for meetingID at at.
func (s *Store) recordAccessRequest(ctx context.Context, requester, meetingID string, at time.Time) error {
	if strings.TrimSpace(requester) == "" {
		return errors.New("an access request needs a requester")
	}
	if err := checkMeetingID(meetingID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO access_requests(requester, meeting_id, asked_at) VALUES(?,?,?)
		ON CONFLICT(requester, meeting_id) DO UPDATE SET asked_at=excluded.asked_at`,
		requester, meetingID, at.UTC().Format(time.RFC3339Nano))
	return err
}

// meetingHolder is whom to ask for access to a meeting: whoever imported it,
// or the Talk user who started the recording. "" when neither is known.
func (rt *Runtime) meetingHolder(ctx context.Context, meetingID string) string {
	job, found, err := rt.store.ImportJob(ctx, meetingID)
	if err != nil {
		rt.logger.Printf("access request: read import %s: %v", meetingID, err)
	}
	if found {
		return strings.TrimSpace(job.CreatedBy)
	}
	if binding, ok := rt.talkBindingForJob(meetingID); ok {
		return strings.TrimSpace(binding.Owner)
	}
	return ""
}

// importAccessRequest asks for access to the meeting holding a recording.
type importAccessRequest struct {
	ContentID string `json:"contentId"`
}

// serveAccessRequest notifies the owner of a meeting that holds the caller's
// recording, when the caller cannot read it. The answer is one of the access
// outcomes and nothing else about the meeting; every outcome is a 200, and an
// error status means the request could not be decided (try again).
func (s *importService) serveAccessRequest(w http.ResponseWriter, r *http.Request, caller string) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req importAccessRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImportRequestBytes)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	contentID := strings.ToLower(strings.TrimSpace(req.ContentID))
	if !validContentID(contentID) {
		writeJSONError(w, http.StatusBadRequest, "invalid content id")
		return
	}
	ctx := r.Context()
	release, err := accessRequestLocks.acquire(ctx, caller+"\x00"+contentID)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "try again")
		return
	}
	defer release()
	state, status := s.askForAccess(ctx, caller, contentID)
	writeJSON(w, status, map[string]string{"state": state})
}

func (s *importService) askForAccess(ctx context.Context, caller, contentID string) (string, int) {
	held, err := s.rt.store.importHoldersOfContent(ctx, contentID)
	if err != nil {
		s.logf("access request: %v", err)
		return "", http.StatusInternalServerError
	}
	if len(held) == 0 {
		return accessGone, http.StatusOK
	}
	readable, err := readableMeetings(ctx, s.exapp, s.client, s.logger, caller)
	if err != nil {
		s.logf("access request: %v", err)
		return "", http.StatusBadGateway
	}
	if _, visible := pickExistingMeeting(held, "", readable); visible {
		return accessVisible, http.StatusOK
	}
	meetingID, holder := "", ""
	for _, id := range held {
		if h := s.rt.meetingHolder(ctx, id); h != "" && h != caller {
			meetingID, holder = id, h
			break
		}
	}
	if holder == "" {
		return accessNoOne, http.StatusOK
	}
	now := time.Now()
	if at, asked, err := s.rt.store.accessRequestedAt(ctx, caller, meetingID); err != nil {
		s.logf("access request: %v", err)
		return "", http.StatusInternalServerError
	} else if asked && now.Sub(at) < accessRequestCooldown {
		return accessAlreadyAsked, http.StatusOK
	}
	if n, err := s.rt.store.accessRequestsSince(ctx, caller, now.Add(-24*time.Hour)); err != nil {
		s.logf("access request: %v", err)
		return "", http.StatusInternalServerError
	} else if n >= accessRequestDailyLimit {
		return accessLimited, http.StatusOK
	}
	if !s.exapp.appAPIActive() {
		return accessUnavailable, http.StatusOK
	}
	if err := s.notifyAccessRequest(ctx, caller, holder, meetingID); err != nil {
		if errors.Is(err, errNotificationsAppOff) {
			return accessUnavailable, http.StatusOK
		}
		s.logf("access request: notify the owner of %s: %v", meetingID, err)
		return "", http.StatusBadGateway
	}
	if err := s.rt.store.recordAccessRequest(ctx, caller, meetingID, now); err != nil {
		// The owner was asked; a lost record only lets the requester ask again.
		s.logf("access request: record %s asking for %s: %v", caller, meetingID, err)
	}
	s.logf("access request: %s asked the owner of %s for access", caller, meetingID)
	return accessAsked, http.StatusOK
}

// notifyAccessRequest tells holder that requester asked for meetingID.
func (s *importService) notifyAccessRequest(ctx context.Context, requester, holder, meetingID string) error {
	title := strings.TrimSpace(s.rt.meetingFactsFor(ctx, meetingID).Title)
	if title == "" {
		title = "a meeting"
	}
	link, _ := cassiniViewerURL(s.rt.readinessBackendURL(), s.exapp.AppID, meetingID)
	params := map[string]any{
		"user":    map[string]string{"type": "user", "id": requester, "name": requester},
		"meeting": map[string]string{"type": "highlight", "id": meetingID, "name": notificationText(title, 80)},
	}
	sendCtx, cancel := context.WithTimeout(ctx, importNotifyTimeout)
	defer cancel()
	return s.exapp.sendUserNotification(sendCtx, s.client, holder,
		"{user} asked for access to {meeting}", params,
		"They tried to import the same recording into Cassini. If they should have it, share the meeting with them.",
		link)
}
