package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Nextcloud's OCS Share API is the permission boundary for recordings. The
// archive index may describe a file, but only a share returned to the current
// caller can make it visible in Cassini. DAV still checks every actual read.
const (
	ncShareTypeUser  = 0
	ncShareTypeGroup = 1
	ncShareTypeTeam  = 7
	ncShareRead      = 1
	ncShareReshare   = 16
	ncShareReplyMax  = 64 << 20
)

type ncShare struct {
	ID           ncShareID `json:"id"`
	ShareType    int       `json:"share_type"`
	ShareWith    string    `json:"share_with"`
	Permissions  int       `json:"permissions"`
	FileSource   int64     `json:"file_source"`
	FileTarget   string    `json:"file_target"`
	Path         string    `json:"path"`
	UIDFileOwner string    `json:"uid_file_owner"`
	// UIDOwner is who made the share; for a reshare it differs from the
	// file's owner.
	UIDOwner string `json:"uid_owner"`
	ItemType string `json:"item_type"`
	// Note is the text Cassini puts on every recording share (D-885). It
	// comes back on the share and on the pending share.
	Note string `json:"note"`
}

// ncShareError distinguishes a recipient or policy refusal from an outage.
// Network and malformed-response errors remain ordinary errors and fail closed.
type ncShareError struct {
	HTTPStatus int
	OCSStatus  int
	Message    string
}

func (e *ncShareError) Error() string {
	return fmt.Sprintf("Nextcloud share API: HTTP %d, OCS %d: %s", e.HTTPStatus, e.OCSStatus, oneLineListField(e.Message))
}

// errShareRateLimited is Nextcloud refusing a new share because the account
// making it reached its limit: the share API allows each account 20 new
// shares in any 10 minutes, and Cassini makes every recording share as its
// own account. It says nothing about who may receive the recording, so it is
// neither a refusal nor an outage: those recipients are shared with later.
// Nextcloud answers it with HTTP 429 and an empty body.
var errShareRateLimited = errors.New("Nextcloud's limit on new shares was reached: it allows 20 new shares every 10 minutes for each account")

func shareRateLimited(err error) bool {
	return errors.Is(err, errShareRateLimited)
}

// shareLimitWindow is how long after Nextcloud last refused a share for its
// limit Cassini waits before sharing for an import again: the limit's own 10
// minutes, and a margin.
const shareLimitWindow = 10*time.Minute + 30*time.Second

// shareLimitClock remembers when Nextcloud last refused a share for its
// limit, whoever asked (a recording or an import), since every share counts
// against the same account. Imports read it so they do not ask while the
// limit holds (#484): a refused attempt gains nothing, and may count too.
type shareLimitClock struct {
	mu   sync.Mutex
	last time.Time
	now  func() time.Time
}

func (c *shareLimitClock) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *shareLimitClock) hit() {
	c.mu.Lock()
	c.last = c.clock()
	c.mu.Unlock()
}

// holding is whether the last refusal is under shareLimitWindow old.
func (c *shareLimitClock) holding() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.last.IsZero() && c.clock().Sub(c.last) < shareLimitWindow
}

var ncShareLimit = &shareLimitClock{}

func recipientShareRefusal(err error) bool {
	var refusal *ncShareError
	return errors.As(err, &refusal) &&
		(refusal.OCSStatus == http.StatusNotFound || refusal.OCSStatus == http.StatusForbidden)
}

func resharePermissionRefusal(err error) bool {
	var refusal *ncShareError
	return errors.As(err, &refusal) &&
		refusal.OCSStatus == http.StatusForbidden
}

// Nextcloud serializes share IDs as strings on some server versions and as
// numbers on others. Both forms identify the same OCS share.
type ncShareID int64

func (id *ncShareID) UnmarshalJSON(raw []byte) error {
	value := strings.Trim(string(raw), `"`)
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return err
	}
	*id = ncShareID(n)
	return nil
}

func (s ncShare) recipientPath() (string, error) {
	value := strings.TrimSpace(s.Path)
	if value == "" {
		value = strings.TrimSpace(s.FileTarget)
	}
	if value == "" || strings.ContainsAny(value, "\\\x00") {
		return "", fmt.Errorf("share %d has no valid recipient path", s.ID)
	}
	// Never let an OCS path escape the caller's DAV home. PathEscape in
	// davFileURL protects URL syntax, while this rejects traversal semantics.
	for _, segment := range strings.Split(strings.TrimPrefix(value, "/"), "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", fmt.Errorf("share %d has an invalid recipient path", s.ID)
		}
	}
	return strings.TrimPrefix(path.Clean(value), "/"), nil
}

func (c ExAppConfig) shareAPIURL() string {
	return strings.TrimRight(c.NextcloudURL, "/") + "/ocs/v2.php/apps/files_sharing/api/v1/shares"
}

// shareRequest validates both HTTP and OCS status. Nextcloud can put a refusal
// in an HTTP 200 response, so neither status alone is sufficient. A reply
// that carries no data is an error here: every read and create expects some.
func (c ExAppConfig) shareRequest(ctx context.Context, client *http.Client, actor, method, rawURL string, form url.Values) (json.RawMessage, error) {
	data, err := c.shareCall(ctx, client, actor, method, rawURL, form)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || string(data) == "null" {
		return nil, fmt.Errorf("Nextcloud share API %s returned no data", method)
	}
	return data, nil
}

// shareCall is shareRequest without the data requirement, for a call whose
// success is the status alone — accepting a pending share answers with an
// empty data element.
func (c ExAppConfig) shareCall(ctx context.Context, client *http.Client, actor, method, rawURL string, form url.Values) (json.RawMessage, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	c.setAppAPIOCSHeadersForUser(req, actor)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer drainClose(resp.Body)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ncShareReplyMax+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > ncShareReplyMax {
		return nil, fmt.Errorf("Nextcloud share response exceeds %d bytes", ncShareReplyMax)
	}
	// Checked before decoding: the reply has no body to decode, and a decode
	// error would pass for an outage.
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("Nextcloud share API %s: HTTP 429: %w", method, errShareRateLimited)
	}
	var envelope struct {
		OCS struct {
			Meta struct {
				Status     string `json:"status"`
				StatusCode int    `json:"statuscode"`
				Message    string `json:"message"`
			} `json:"meta"`
			Data json.RawMessage `json:"data"`
		} `json:"ocs"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode Nextcloud share response: %w", err)
	}
	meta := envelope.OCS.Meta
	if resp.StatusCode < 200 || resp.StatusCode >= 300 ||
		(meta.StatusCode != 100 && meta.StatusCode != 200) ||
		strings.EqualFold(meta.Status, "failure") {
		return nil, &ncShareError{HTTPStatus: resp.StatusCode, OCSStatus: meta.StatusCode, Message: meta.Message}
	}
	return envelope.OCS.Data, nil
}

// receivedShares is one fresh, unpaginated Nextcloud visibility snapshot.
// Never replace it with locally remembered recipients for authorization.
func (c ExAppConfig) receivedShares(ctx context.Context, client *http.Client, caller string) ([]ncShare, error) {
	if strings.TrimSpace(caller) == "" {
		return nil, fmt.Errorf("Nextcloud caller is required")
	}
	u := c.shareAPIURL() + "?shared_with_me=true"
	data, err := c.shareRequest(ctx, client, caller, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	var shares []ncShare
	if err := json.Unmarshal(data, &shares); err != nil {
		return nil, fmt.Errorf("decode received shares: %w", err)
	}
	if shares == nil {
		shares = []ncShare{}
	}
	return shares, nil
}

// pendingShares lists the shares waiting for the caller's acceptance, as the
// caller. A pending share has permissions 0 until it is accepted, and its
// path is the owner's; neither grants anything, which is the point: the
// caller is told what is waiting, and accepts it themselves (D-885).
func (c ExAppConfig) pendingShares(ctx context.Context, client *http.Client, caller string) ([]ncShare, error) {
	if strings.TrimSpace(caller) == "" {
		return nil, fmt.Errorf("Nextcloud caller is required")
	}
	data, err := c.shareRequest(ctx, client, caller, http.MethodGet, c.shareAPIURL()+"/pending", nil)
	if err != nil {
		return nil, err
	}
	var shares []ncShare
	if err := json.Unmarshal(data, &shares); err != nil {
		return nil, fmt.Errorf("decode pending shares: %w", err)
	}
	if shares == nil {
		shares = []ncShare{}
	}
	return shares, nil
}

func (c ExAppConfig) ownerSharesForPath(ctx context.Context, client *http.Client, relPath string) ([]ncShare, error) {
	u := c.shareAPIURL() + "?path=" + url.QueryEscape("/"+strings.TrimPrefix(relPath, "/"))
	data, err := c.shareRequest(ctx, client, ncRecordingsOwner, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	var shares []ncShare
	if err := json.Unmarshal(data, &shares); err != nil {
		return nil, fmt.Errorf("decode owner shares: %w", err)
	}
	return shares, nil
}

// createRecordingShare makes one share as the recordings owner. note is the
// text the recipient sees on it in Files and in Cassini's own list of
// recordings waiting for them (D-885); empty sends none.
func (c ExAppConfig) createRecordingShare(ctx context.Context, client *http.Client, relPath string, principal sharePrincipal, permissions int, note string) (ncShare, error) {
	shareType := -1
	switch principal.Type {
	case "user":
		shareType = ncShareTypeUser
	case "group":
		shareType = ncShareTypeGroup
	case "circle":
		shareType = ncShareTypeTeam
	default:
		return ncShare{}, fmt.Errorf("unsupported share principal type %q", principal.Type)
	}
	if principal.ID == "" || (permissions != ncShareRead && permissions != ncShareRead|ncShareReshare) {
		return ncShare{}, fmt.Errorf("invalid recording share")
	}
	form := url.Values{
		"path":        {"/" + strings.TrimPrefix(relPath, "/")},
		"shareType":   {strconv.Itoa(shareType)},
		"shareWith":   {principal.ID},
		"permissions": {strconv.Itoa(permissions)},
	}
	if note = strings.TrimSpace(note); note != "" {
		form.Set("note", note)
	}
	data, err := c.shareRequest(ctx, client, ncRecordingsOwner, http.MethodPost, c.shareAPIURL(), form)
	if err != nil {
		return ncShare{}, err
	}
	var share ncShare
	if err := json.Unmarshal(data, &share); err != nil {
		return ncShare{}, fmt.Errorf("decode created share: %w", err)
	}
	if share.ID <= 0 {
		return ncShare{}, fmt.Errorf("Nextcloud returned a share without an ID")
	}
	return share, nil
}

func shareTypeForPrincipal(kind string) (int, bool) {
	switch kind {
	case "user":
		return ncShareTypeUser, true
	case "group":
		return ncShareTypeGroup, true
	case "circle":
		return ncShareTypeTeam, true
	default:
		return 0, false
	}
}

func shareCoversPrincipal(shares []ncShare, principal sharePrincipal) bool {
	kind, ok := shareTypeForPrincipal(principal.Type)
	if !ok {
		return false
	}
	for _, share := range shares {
		if share.ShareType == kind && share.ShareWith == principal.ID && share.Permissions&ncShareRead != 0 {
			return true
		}
	}
	return false
}

// starterShareRefusedError is Nextcloud refusing to share a recording with
// the person who started it. A meeting its own starter cannot open is not
// published (D-885); everyone else is best effort.
type starterShareRefusedError struct {
	Starter string
	Err     error
}

// starterRefusedMarker is in every starter refusal's message, so a job's error
// says whether that refusal is still why it failed.
const starterRefusedMarker = "could not be shared with its starter"

func (e *starterShareRefusedError) Error() string {
	return fmt.Sprintf("the recording %s, %s: %v", starterRefusedMarker, e.Starter, e.Err)
}

func (e *starterShareRefusedError) Unwrap() error { return e.Err }

// shareMode says which refusals a reconciliation cannot do without.
type shareMode int

const (
	// sharePublish: the recording's starter must receive it; anyone else
	// Nextcloud refuses, a group or a Team included, is skipped and reported.
	sharePublish shareMode = iota
	// shareImport: the importer must receive it, and so must any group or
	// Team chosen, as before D-885; a refused person is skipped, and the
	// import's row names them. Nextcloud's limit on new shares holds nobody
	// back: those it defers are shared with by the completion pass (#484).
	shareImport
	// shareReapply: the meeting is published already, so no refusal can
	// unpublish it; every refusal is reported.
	shareReapply
	// shareComplete is shareReapply for an import's completion pass (#484):
	// the first entry only names the meeting's importer and is never shared
	// with, so a share they removed is not made again; the importer is shared
	// with only when listed again among those waiting.
	shareComplete
)

// reconcileRecordingShares adds only missing audience members. Existing shares
// are left exactly as an administrator or recipient changed them. This is used
// for a first publish or an interrupted first publish, and for an
// administrator's explicit re-share; completed republishes must skip it, since
// removing a recipient is an intentional audience edit.
//
// Nextcloud refusing a recipient — a sharing policy, a user or group that no
// longer exists — skips that recipient and reports it, unless the mode needs
// that recipient: a refused starter is a *starterShareRefusedError. Anything
// else (the server unreachable, a share that did not land) fails, as it says
// nothing about who may receive the recording.
//
// Nextcloud's limit on new shares (errShareRateLimited) stops the creates for
// this run: the recipient it refused and everyone after them not yet covered
// are returned as deferred entries (shareLimitDeferred), neither refused nor
// an error, the starter included — for an administrator's re-share to reach
// later, or, for an import, Cassini's own completion pass (#484). Nothing is
// retried after it, since every attempt, a refused one too, counts against
// the same limit; an import that starts while the limit holds (ncShareLimit)
// likewise defers everyone not yet covered without trying.
//
// note goes on every share made here; see meetingFacts.shareNote.
func (c ExAppConfig) reconcileRecordingShares(ctx context.Context, client *http.Client, relPath string, audience []sharePrincipal, public bool, mode shareMode, note string) ([]skippedShare, error) {
	return c.reconcileRecordingSharesFor(ctx, client, relPath, audience, public, mode, note, true)
}

// reconcileRecordingSharesFor is reconcileRecordingShares where the starter,
// audience[0], may be left out (#505): with shareStarter false, an
// administrator turned off always sharing with whoever started a recording,
// so only the rest of the audience is shared with — the starter included if
// they are in it. A recording is never left with nobody: when none of the
// others could be given it, the starter is, under the usual rule that a
// refused starter stops the publish.
func (c ExAppConfig) reconcileRecordingSharesFor(ctx context.Context, client *http.Client, relPath string, audience []sharePrincipal, public bool, mode shareMode, note string, shareStarter bool) ([]skippedShare, error) {
	if len(audience) == 0 || audience[0].Type != "user" || audience[0].ID == "" || audience[0].ID == ncRecordingsOwner {
		return nil, fmt.Errorf("recording has no local starter to share with")
	}
	existing, err := c.ownerSharesForPath(ctx, client, relPath)
	if err != nil {
		c.supportShare(ctx, "share_list", "", "", err, 0)
		return nil, fmt.Errorf("list recording shares: %w", err)
	}
	skipped := []skippedShare{}
	limited := mode == shareImport && ncShareLimit.holding()
	seen := map[string]bool{}
	required := []sharePrincipal{}
	permissions := ncShareRead
	if public {
		permissions |= ncShareReshare
	}
	for index, principal := range audience {
		if index == 0 && (mode == shareComplete || !shareStarter) {
			continue
		}
		principal.Type = strings.TrimSpace(principal.Type)
		principal.ID = strings.TrimSpace(principal.ID)
		if principal.ID == "" || (principal.Type == "user" && principal.ID == ncRecordingsOwner) {
			continue
		}
		if _, ok := shareTypeForPrincipal(principal.Type); !ok {
			return nil, fmt.Errorf("unsupported recording recipient type %q", principal.Type)
		}
		key := principal.Type + "\x00" + principal.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		if shareCoversPrincipal(existing, principal) {
			required = append(required, principal)
			continue
		}
		if limited {
			skipped = append(skipped, skippedShare{Type: principal.Type, ID: principal.ID, ShareLimit: shareLimitDeferred})
			continue
		}
		var createErr error
		for attempt := 0; attempt < 3; attempt++ {
			var share ncShare
			share, createErr = c.createRecordingShare(ctx, client, relPath, principal, permissions, note)
			c.supportShare(ctx, "share_create", principal.Type, principal.ID, createErr, attempt+1)
			if createErr != nil && public && resharePermissionRefusal(createErr) {
				// Respect instance policy: read access can still work when
				// resharing is disabled for this recipient.
				share, createErr = c.createRecordingShare(ctx, client, relPath, principal, ncShareRead, note)
				c.supportShare(ctx, "share_create", principal.Type, principal.ID, createErr, attempt+1)
			}
			if createErr == nil {
				existing = append(existing, share)
				break
			}
			// Nextcloud made no share, so there is nothing to re-list, and a
			// retry would only spend the limit again.
			if shareRateLimited(createErr) {
				ncShareLimit.hit()
				break
			}
			// The server may have committed a share before the reply was lost.
			// Re-list before retrying so we never intentionally duplicate it.
			refreshed, listErr := c.ownerSharesForPath(ctx, client, relPath)
			if listErr != nil {
				c.supportShare(ctx, "share_list", principal.Type, principal.ID, listErr, attempt+1)
				return nil, fmt.Errorf("share %s %s: %w (and re-list failed: %v)", principal.Type, principal.ID, createErr, listErr)
			}
			existing = refreshed
			if shareCoversPrincipal(existing, principal) {
				createErr = nil
				break
			}
			if recipientShareRefusal(createErr) {
				break
			}
			if attempt < 2 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(attempt+1) * time.Second):
				}
			}
		}
		if createErr != nil && shareRateLimited(createErr) {
			// Not a share warning for the storage details: nothing is wrong
			// with the storage, and the outcome records who is waiting.
			limited = true
			c.supportShare(ctx, "share_skipped", principal.Type, principal.ID, createErr, 1)
			skipped = append(skipped, skippedShare{Type: principal.Type, ID: principal.ID, ShareLimit: shareLimitDeferred})
			continue
		}
		if createErr != nil {
			if !recipientShareRefusal(createErr) {
				return nil, fmt.Errorf("share %s %s: %w", principal.Type, principal.ID, createErr)
			}
			skip := skippedShare{Type: principal.Type, ID: principal.ID, Reason: shareRefusalReason(createErr)}
			if index == 0 && mode != shareReapply {
				return []skippedShare{skip}, &starterShareRefusedError{Starter: principal.ID, Err: createErr}
			}
			if mode == shareImport && principal.Type != "user" {
				return nil, fmt.Errorf("share %s %s: %w", principal.Type, principal.ID, createErr)
			}
			// Anyone else is skipped and named, a group or a Team included:
			// the meeting still reaches everyone Nextcloud does allow, and the
			// run says who it does not (D-885).
			c.supportShare(ctx, "share_skipped", principal.Type, principal.ID, createErr, 1)
			ncAccessSubstrate.warnShare(fmt.Sprintf("recording %s: share skipped for %s %s: %v", path.Base(relPath), principal.Type, principal.ID, createErr))
			skipped = append(skipped, skip)
			continue
		}
		required = append(required, principal)
	}
	// Check Nextcloud's state, rather than treating a successful POST as proof
	// that every expected share actually landed.
	verified, err := c.ownerSharesForPath(ctx, client, relPath)
	if err != nil {
		c.supportShare(ctx, "share_list", "", "", err, 0)
		return nil, fmt.Errorf("verify recording shares: %w", err)
	}
	for _, principal := range required {
		if !shareCoversPrincipal(verified, principal) {
			c.supportShare(ctx, "share_verify", principal.Type, principal.ID, fmt.Errorf("missing after publication"), len(required))
			return nil, fmt.Errorf("recording share for %s %s is missing after publication", principal.Type, principal.ID)
		}
	}
	c.supportShare(ctx, "share_verify", "", "", nil, len(required))
	if !shareStarter && mode != shareComplete && len(required) == 0 && !anyShareDeferred(skipped) {
		more, err := c.reconcileRecordingSharesFor(ctx, client, relPath, audience[:1], public, mode, note, true)
		return append(skipped, more...), err
	}
	return skipped, nil
}

func anyShareDeferred(skipped []skippedShare) bool {
	for _, skip := range skipped {
		if skip.ShareLimit == shareLimitDeferred {
			return true
		}
	}
	return false
}
