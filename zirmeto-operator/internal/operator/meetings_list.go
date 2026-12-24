package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The meetings-list endpoint: `GET published/meetings`.
//
// Until now there was no meetings-list API at all. Every consumer — the viewer
// in each of its three deployment modes, and the `zirmeto-nc meetings` CLI that
// agents drive — fetched `published/catalog.json` and narrowed it client-side.
// That works, and it stays working: this endpoint is additive, and nothing is
// required to move to it.
//
// What it adds is a place for the narrowing to happen where the caller's
// identity already is. Three properties follow from that, and they are the
// reason it exists rather than being sugar over the same document:
//
//  1. the wire format is the SAME `cassini.viewer.catalog.v1` envelope, so a
//     viewer build and a CLI binary that predate this endpoint can consume it
//     unchanged. The format is a shipped contract with three independent
//     clients, none upgraded in lockstep; adding a query surface is not a
//     reason to open a v2;
//  2. failures are LOUD (see resolveCatalogForCaller). An agent that reads
//     "Nextcloud is unreachable" as "you have no meetings" acts on a false
//     negative it has no way to detect, and unlike a human looking at a viewer
//     it will not notice the archive looked fuller yesterday;
//  3. entries are re-emitted VERBATIM. The exporter owns their shape; this code
//     reads exactly three fields (id, audioPath/artifactPath for the join key,
//     dateLabel and roomId for the filters) and never normalises the rest.
//
// It mounts under `published/`, which the AppAPI manifest already exposes as
// `^published\/.+$` at USER access level for GET,HEAD — so no manifest change
// and no re-registration. AppAPI's proxy forwards the query string, so the
// filter arrives intact.

// meetingsListPath is the archive-relative path the proxy forwards here. It sits
// beside catalog.json rather than under a new prefix so it inherits the
// manifest route, the USER access level and the per-caller proxy identity that
// already govern the published surface.
const meetingsListPath = "meetings-list"

// meetingsListFilter is the narrowing a request asks for. A zero value matches
// everything, which is what a bare `published/meetings-list` means.
type meetingsListFilter struct {
	// from and to are INCLUSIVE bounds on when a meeting happened.
	//
	// A bound may be an instant (RFC 3339 with Z or an offset) or a zone-less
	// wall clock in a dateLabel layout, and is kept in both readings:
	//
	//   - from/to, the instant. A meeting that has recordedAtUtc is compared
	//     against it. A zone-less bound is read as the UTC wall clock it was
	//     always compared as (no zone is invented, D-484).
	//   - fromWall/toWall, the bound's own wall-clock digits (in the offset it
	//     was written with), as a UTC-located time. A meeting with only a
	//     dateLabel, which deliberately does not know its zone, is compared
	//     digit for digit against these, as every reader always did. Reading
	//     the label as UTC against an offset instant would shift the range by
	//     the caller's offset, and disagree with the CLI's own catalog
	//     fallback, which compares the label in the caller's zone.
	from        time.Time
	fromWall    time.Time
	hasFrom     bool
	fromInstant bool
	to          time.Time
	toWall      time.Time
	hasTo       bool
	toInstant   bool
	// room is a room id exactly as `zirmeto-nc meetings rooms` prints it. Matched
	// on equality only: the id is an opaque one-way derivation, so prefix or
	// substring matching it would be meaningless.
	room string
	// tag keeps meetings carrying a mark of it (D-737): a label, any case, or
	// a tag id. tagged is the caller's meetings that do, by `.opus` name,
	// filled in once the caller's visible set is known.
	tag    string
	tagged map[string]bool
}

func (f meetingsListFilter) active() bool {
	return f.hasFrom || f.hasTo || f.room != "" || f.tag != ""
}

// meetingsListStampLayout is how the filter echoes a parsed bound back.
const meetingsListStampLayout = "2006-01-02 15:04:05"

// meetingsListDateLayouts are the dateLabel forms the exporter emits, most
// precise first. Kept identical to the CLI's meetingDateLabelLayouts so this
// endpoint accepts exactly what the catalog prints — a caller must never have
// to reformat a date it read out of a listing to filter by it.
var meetingsListDateLayouts = []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"}

// meetingsListBadRequest is a caller error: something they typed is wrong, and
// they can fix it. Distinguished from a substrate failure so the handler can
// answer 400 rather than 502 — telling an agent "Nextcloud is down" when it
// actually swapped two dates would send it retrying forever.
type meetingsListBadRequest struct{ msg string }

func (e *meetingsListBadRequest) Error() string { return e.msg }

// parseMeetingsListFilter validates query parameters into a filter.
func parseMeetingsListFilter(query url.Values) (meetingsListFilter, error) {
	return newMeetingsListFilter(query.Get("from"), query.Get("to"), query.Get("room"), query.Get("tag"))
}

// newMeetingsListFilter validates the narrowing a caller asked for, whichever
// surface it arrived through: the list route's query string or an MCP tool's
// arguments. Every error it returns is the caller's to fix.
func newMeetingsListFilter(from, to, room, tag string) (meetingsListFilter, error) {
	var filter meetingsListFilter
	var err error
	if raw := strings.TrimSpace(from); raw != "" {
		filter.from, filter.fromWall, filter.fromInstant, err = parseMeetingsListBound(raw, false)
		if err != nil {
			return meetingsListFilter{}, fmt.Errorf("from: %w", err)
		}
		filter.hasFrom = true
	}
	if raw := strings.TrimSpace(to); raw != "" {
		filter.to, filter.toWall, filter.toInstant, err = parseMeetingsListBound(raw, true)
		if err != nil {
			return meetingsListFilter{}, fmt.Errorf("to: %w", err)
		}
		filter.hasTo = true
	}
	if filter.hasFrom && filter.hasTo && filter.to.Before(filter.from) {
		// An inverted range can only ever match nothing, and answering it with
		// an empty list would look identical to "you may read no recordings" —
		// a far more alarming answer than "you typed the dates the wrong way
		// round".
		return meetingsListFilter{}, &meetingsListBadRequest{fmt.Sprintf(
			"from %s is after to %s, which can never match anything; did you swap them?",
			filter.fromEcho(), filter.toEcho())}
	}
	filter.room = strings.TrimSpace(room)
	if filter.tag, err = validateTagParam(tag); err != nil {
		return meetingsListFilter{}, err
	}
	return filter, nil
}

// parseMeetingsListBound parses one end of the range: an instant in RFC 3339
// (with Z or an offset, answered instant=true), or exactly the zone-less
// layouts the catalog's own dateLabel uses. It answers the instant and the
// bound's wall-clock digits (see meetingsListFilter); for a zone-less bound
// the two are the same.
//
// A bare date means the whole day: 00:00:00 at the start of a range and
// 23:59:59 at the end. `from=2026-08-01&to=2026-08-31` has to mean August,
// which is what anyone writing it intends; a `to` that stopped at midnight
// would silently drop the last day.
func parseMeetingsListBound(value string, endOfRange bool) (instant, wall time.Time, isInstant bool, err error) {
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		wall := time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), time.UTC)
		return at.UTC(), wall, true, nil
	}
	for _, layout := range meetingsListDateLayouts {
		at, err := time.Parse(layout, value)
		if err != nil {
			continue
		}
		if endOfRange && layout == "2006-01-02" {
			at = at.Add(24*time.Hour - time.Second)
		}
		return at, at, false, nil
	}
	return time.Time{}, time.Time{}, false, &meetingsListBadRequest{fmt.Sprintf(
		"%q is not a date this catalog uses; write it as 2026-08-11, "+
			"2026-08-11 14:30 or 2026-08-11 14:30:05, or as an instant "+
			"with its offset, 2026-08-11T14:30:05+02:00",
		oneLineListField(value))}
}

// fromEcho and toEcho write a parsed bound back the way it was given: an
// instant in RFC 3339 UTC, a wall clock in the stamp layout.
func (f meetingsListFilter) fromEcho() string { return meetingsListBoundEcho(f.from, f.fromInstant) }
func (f meetingsListFilter) toEcho() string   { return meetingsListBoundEcho(f.to, f.toInstant) }

func meetingsListBoundEcho(at time.Time, instant bool) string {
	if instant {
		return at.UTC().Format(time.RFC3339Nano)
	}
	return at.Format(meetingsListStampLayout)
}

// oneLineListField keeps a echoed-back value from breaking the response or a
// log line, and bounds how much of a caller's input is reflected.
func oneLineListField(value string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, value)
	if len(cleaned) > 80 {
		return cleaned[:80] + "…"
	}
	return cleaned
}

// meetingsListResponse is the endpoint's body.
//
// `version` and `meetings` ARE the catalog envelope, byte-compatible with
// catalog.json — an existing viewer or CLI decodes this with no change, and
// both ignore the extra fields (the viewer rebuilds from a field allowlist, the
// CLI decodes into a struct). The extra fields are therefore additive for old
// clients and informative for new ones.
type meetingsListResponse struct {
	Version  string            `json:"version"`
	Meetings []json.RawMessage `json:"meetings"`
	// Filter echoes what the server actually applied, so a short list is
	// self-explaining rather than mysterious.
	Filter *meetingsListFilterEcho `json:"filter,omitempty"`
	// Excluded counts entries the filter removed. Present only when a filter
	// ran, so an unfiltered listing does not carry a meaningless zero.
	Excluded *meetingsListExcluded `json:"excluded,omitempty"`
}

type meetingsListFilterEcho struct {
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Room string `json:"room,omitempty"`
	Tag  string `json:"tag,omitempty"`
}

// meetingsListExcluded explains a short list.
type meetingsListExcluded struct {
	// Total is every entry the filter removed, for any reason.
	Total int `json:"total"`
	// Undated is the subset dropped because a date bound was set and their
	// dateLabel could not be parsed. It deserves its own number because nothing
	// the caller typed is wrong: those meetings are readable and simply cannot
	// be placed in time.
	//
	// This is the endpoint's honesty about a live archive defect. A published
	// dateLabel can be a raw filename slug rather than a date, so a date-range
	// query silently omits meetings the caller can read. Reporting the count
	// turns that from a wrong answer into a partial one the caller can notice.
	Undated int `json:"undated"`
}

// applyMeetingsListFilter narrows the entries of a resolved catalog.
//
// Undated entries are dropped explicitly whenever a date bound is set, rather
// than compared as a zero time. A zero timestamp fails every `from` and matches
// every `to`, so the same meeting would appear or vanish depending on which end
// of the range the caller happened to send — a silent, direction-dependent lie.
// Dropping them and saying how many is the only answer true in both directions.
func applyMeetingsListFilter(entries []json.RawMessage, filter meetingsListFilter) ([]json.RawMessage, meetingsListExcluded) {
	kept := make([]json.RawMessage, 0, len(entries))
	var excluded meetingsListExcluded
	dated := filter.hasFrom || filter.hasTo

	for _, entry := range entries {
		var probe struct {
			DateLabel     string `json:"dateLabel"`
			RecordedAtUTC string `json:"recordedAtUtc"`
			RoomID        string `json:"roomId"`
			AudioPath     string `json:"audioPath"`
			MeetingPath   string `json:"meetingPath"`
			ArtifactPath  string `json:"artifactPath"`
		}
		// A malformed entry is not this endpoint's to adjudicate — the exporter
		// owns the shape. It simply cannot be placed in time or in a room, so an
		// active filter excludes it exactly like an undated one.
		_ = json.Unmarshal(entry, &probe)

		// The room predicate runs FIRST so the undated count means what its
		// field says: the meetings THIS caller lost to the date range. Counting
		// an undated meeting from another room would suggest re-querying without
		// the dates, which would surface nothing extra.
		if filter.room != "" && strings.TrimSpace(probe.RoomID) != filter.room {
			excluded.Total++
			continue
		}
		// Tag before date, for the same reason room is: the undated count must
		// mean meetings that would otherwise have been listed.
		if filter.tag != "" && !filter.tagged[catalogEntryMeetingID(meetingPath(probe.AudioPath, probe.MeetingPath), probe.ArtifactPath)] {
			excluded.Total++
			continue
		}
		if dated {
			// An instant against the bound's instant; a label's digits
			// against the bound's digits (see meetingsListFilter).
			from, to := filter.from, filter.to
			at, ok := parseRecordedAtUTC(probe.RecordedAtUTC)
			if !ok {
				at, ok = parseMeetingsListDateLabel(probe.DateLabel)
				from, to = filter.fromWall, filter.toWall
			}
			if !ok {
				excluded.Total++
				excluded.Undated++
				continue
			}
			if filter.hasFrom && at.Before(from) {
				excluded.Total++
				continue
			}
			if filter.hasTo && at.After(to) {
				excluded.Total++
				continue
			}
		}
		kept = append(kept, entry)
	}
	return kept, excluded
}

// parseMeetingsListDateLabel reads a catalog dateLabel as a wall clock.
func parseMeetingsListDateLabel(label string) (time.Time, bool) {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range meetingsListDateLayouts {
		if at, err := time.Parse(layout, trimmed); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// serveMeetingsList answers `published/meetings-list` for one caller.
func (c ExAppConfig) serveMeetingsList(ctx context.Context, w http.ResponseWriter, r *http.Request, client *http.Client, caller string, deps searchDeps, logger *log.Logger) {
	filter, err := parseMeetingsListFilter(r.URL.Query())
	if err != nil {
		// Validated BEFORE the network calls: a malformed date is the caller's
		// to fix, and making them wait on two round trips to Nextcloud to hear
		// it is pure cost.
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	response, err := c.meetingsList(ctx, client, caller, filter, deps, logger)
	if err != nil {
		writeReadFailure(w, r, err)
		return
	}
	body, err := json.Marshal(response)
	if err != nil {
		if logger != nil {
			logger.Printf("meetings list: encode response caller=%s: %v", caller, err)
		}
		writeJSONError(w, http.StatusInternalServerError, "could not encode the meeting list")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// The list changes after every publish, and AppAPI's proxy would otherwise
	// give this response a one-hour browser freshness window — hiding newly
	// published meetings, and pinning a stale visible set after a revocation.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(ncFilesSourceHeader, ncFilesSourceValue)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// meetingsList is the caller's meetings, narrowed by filter.
//
// The visible set comes from resolveCatalogForCaller — the same resolution
// catalog.json uses, so this adds a query surface and NOT a second
// access-control path. What differs is only how an outcome maps to a status:
// here every substrate failure is loud, and an empty list means one thing
// only, that the caller may genuinely read no matching meeting.
// deps.annotations is the tag index, nil when it could not be opened: a `tag`
// request is then 503, never an unnarrowed list. Every failure is a
// *readFailure.
func (c ExAppConfig) meetingsList(ctx context.Context, client *http.Client, caller string, filter meetingsListFilter, deps searchDeps, logger *log.Logger) (meetingsListResponse, error) {
	tags := deps.annotations
	if filter.tag != "" && tags == nil {
		return meetingsListResponse{}, readFail(http.StatusServiceUnavailable, tagIndexUnavailableMessage)
	}

	resolved, err := c.resolveCatalogForCaller(ctx, client, caller, logger)
	if err != nil {
		return meetingsListResponse{}, readFail(http.StatusBadGateway, "could not determine which recordings you may read; this is not an empty result")
	}

	var envelope struct {
		Version  string            `json:"version"`
		Meetings []json.RawMessage `json:"meetings"`
	}
	if err := json.Unmarshal(resolved, &envelope); err != nil {
		// resolved is what serveFilteredCatalog would have served, so a
		// parse failure here is our own output being malformed, not the
		// caller's input. Loud, for the same reason as every branch above.
		if logger != nil {
			logger.Printf("meetings list: parse resolved catalog caller=%s: %v", caller, err)
		}
		return meetingsListResponse{}, readFail(http.StatusBadGateway, "the recordings archive could not be read; this is not an empty result")
	}

	response := meetingsListResponse{Version: envelope.Version, Meetings: envelope.Meetings}
	if deps.importAnnotations != nil {
		if entries, err := decodeCatalogEntries(resolved); err == nil {
			deps.importAnnotations(ctx, caller, entries)
		}
	}
	if response.Version == "" {
		response.Version = "cassini.viewer.catalog.v1"
	}
	if filter.tag != "" {
		entries, err := decodeCatalogEntries(resolved)
		if err == nil {
			filter.tagged, err = tags.taggedMeetings(ctx, filter.tag, visibleOpusNames(entries))
		}
		if err != nil {
			if logger != nil {
				logger.Printf("meetings list: tag narrowing failed caller=%s: %v", caller, err)
			}
			return meetingsListResponse{}, readFail(http.StatusBadGateway, tagIndexUnreadableMessage)
		}
	}
	if filter.active() {
		kept, excluded := applyMeetingsListFilter(envelope.Meetings, filter)
		response.Meetings = kept
		response.Excluded = &excluded
		echo := meetingsListFilterEcho{Room: filter.room, Tag: filter.tag}
		if filter.hasFrom {
			echo.From = filter.fromEcho()
		}
		if filter.hasTo {
			echo.To = filter.toEcho()
		}
		response.Filter = &echo
	}
	// Never nil: `meetings` is an array in the wire format, and a null there
	// breaks a client that iterates it without a guard.
	if response.Meetings == nil {
		response.Meetings = []json.RawMessage{}
	}
	return response, nil
}
