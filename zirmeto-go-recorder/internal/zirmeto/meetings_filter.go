package zirmeto

import (
	"fmt"
	"strings"
	"time"

	"zirmeto-nc/internal/inspect"
)

// meetingsFilter is the optional narrowing `zirmeto-nc meetings list` applies to a
// fetched catalog. A zero value matches everything.
//
// It is applied client-side, over the catalog the caller already fetched. There
// is no server-side query to push it into: the published catalog is one
// document, already filtered to what this account may read, and it is the only
// index there is.
type meetingsFilter struct {
	// from and to are inclusive bounds, read in the reader's zone (D-484's
	// zone-less wall clock for entries that carry only a dateLabel, an instant
	// for entries that carry recordedAtUtc; see meetingTime).
	from    time.Time
	hasFrom bool
	to      time.Time
	hasTo   bool
	// room is a room id, as printed by `meetings rooms`.
	room string
	// tag is a tag label or id (D-737). Only the app can apply it — the catalog
	// carries no marks — so fetchMeetings refuses the catalog fallback when it
	// is set, rather than answering with every meeting unnarrowed.
	tag string
}

func (f meetingsFilter) active() bool {
	return f.hasFrom || f.hasTo || f.room != "" || f.tag != ""
}

// describe renders the filter for the summary line and the JSON echo, so a
// short list is self-explaining rather than mysterious.
func (f meetingsFilter) describe() string {
	var parts []string
	if f.hasFrom {
		parts = append(parts, "from:"+f.from.Format(meetingsFilterStampLayout))
	}
	if f.hasTo {
		parts = append(parts, "to:"+f.to.Format(meetingsFilterStampLayout))
	}
	if f.room != "" {
		parts = append(parts, "room:"+oneLineField(f.room))
	}
	if f.tag != "" {
		parts = append(parts, "tag:"+inspect.Token(f.tag))
	}
	return strings.Join(parts, " ")
}

const meetingsFilterStampLayout = "2006-01-02 15:04:05"

// parseMeetingsFilter validates the flags and turns them into a filter.
//
// Validation happens before the network call on purpose: a malformed date is a
// usage error the caller must fix, and making them wait for a round trip to
// hear it is pure cost.
func parseMeetingsFilter(from, to, room string, loc *time.Location) (meetingsFilter, error) {
	var filter meetingsFilter
	var err error
	if trimmed := strings.TrimSpace(from); trimmed != "" {
		filter.from, err = parseMeetingsFilterBound(trimmed, false, loc)
		if err != nil {
			return meetingsFilter{}, fmt.Errorf("--from: %w", err)
		}
		filter.hasFrom = true
	}
	if trimmed := strings.TrimSpace(to); trimmed != "" {
		filter.to, err = parseMeetingsFilterBound(trimmed, true, loc)
		if err != nil {
			return meetingsFilter{}, fmt.Errorf("--to: %w", err)
		}
		filter.hasTo = true
	}
	if filter.hasFrom && filter.hasTo && filter.to.Before(filter.from) {
		// An inverted range can only ever match nothing, and silently returning
		// an empty list would look identical to "you may read no recordings" —
		// a far more alarming answer than "you typed the dates the wrong way
		// round".
		return meetingsFilter{}, fmt.Errorf(
			"--from %s is after --to %s, which can never match anything; did you swap them?",
			filter.from.Format(meetingsFilterStampLayout), filter.to.Format(meetingsFilterStampLayout))
	}
	filter.room = strings.TrimSpace(room)
	return filter, nil
}

// parseMeetingsFilterBound parses one end of the range, accepting exactly the
// layouts the catalog's own dateLabel uses — so the CLI accepts what it prints.
//
// A bare date means the whole day: 00:00:00 at the start of a range and
// 23:59:59 at the end. `--from 2026-08-01 --to 2026-08-31` has to mean August,
// which is what anyone typing it intends; a --to that stopped at midnight would
// silently drop the last day.
//
// The bound is read in loc, the reader's zone. Against a meeting that carries
// recordedAtUtc that makes `--from 2026-11-09` mean local midnight. Against a
// meeting that only has a dateLabel, which deliberately does not know its zone
// (D-484), the label is read in the same zone (meetingTime), so the comparison
// stays the zone-less digit comparison it always was. The list route keeps the
// same reading: it compares a label against the digits of the bound in the
// offset the CLI sent it with (meetingsListURL), not against its UTC instant.
func parseMeetingsFilterBound(value string, endOfRange bool, loc *time.Location) (time.Time, error) {
	for _, layout := range meetingDateLabelLayouts {
		at, err := time.ParseInLocation(layout, value, loc)
		if err != nil {
			continue
		}
		if endOfRange && layout == "2006-01-02" {
			// The last second of that calendar day, by the calendar rather
			// than +24h, which is wrong across a DST change.
			return time.Date(at.Year(), at.Month(), at.Day(), 23, 59, 59, 0, loc), nil
		}
		return at, nil
	}
	return time.Time{}, fmt.Errorf(
		"%q is not a date this catalog uses; write it as 2026-08-11, 2026-08-11 14:30 or 2026-08-11 14:30:05 (read in your local time zone)",
		oneLineField(value))
}

// meetingsFilterResult is what applying a filter produced: the surviving items
// and why the rest went, split so the caller can explain a short list.
type meetingsFilterResult struct {
	items []meetingsCatalogItem
	// excluded counts items the filter removed for a reason it can state.
	excluded int
	// undated counts items dropped because a date filter was applied and their
	// dateLabel could not be parsed. They are inside excluded as well; this is
	// the subset that deserves its own sentence, since nothing the caller typed
	// is wrong.
	undated int
}

// applyMeetingsFilter narrows a listing.
//
// Undated entries are dropped explicitly whenever a date bound is set, rather
// than compared as a zero time. A zero timestamp fails every --from and matches
// every --to, so the same meeting would appear or vanish depending on which end
// of the range the caller happened to type — a silent, direction-dependent lie.
// Dropping them and saying how many is the only answer true in both directions.
func applyMeetingsFilter(items []meetingsCatalogItem, filter meetingsFilter) meetingsFilterResult {
	if !filter.active() {
		return meetingsFilterResult{items: items}
	}
	result := meetingsFilterResult{items: make([]meetingsCatalogItem, 0, len(items))}
	dated := filter.hasFrom || filter.hasTo
	for _, item := range items {
		// The room predicate runs FIRST so the undated count means what its note
		// claims: the meetings THIS caller lost to the date range. Counting an
		// undated meeting from some other room would tell them to re-list
		// without --from/--to, which surfaces nothing extra.
		if filter.room != "" && !meetingMatchesRoom(item.entry, filter.room) {
			result.excluded++
			continue
		}
		if dated && !item.dated {
			result.excluded++
			result.undated++
			continue
		}
		if filter.hasFrom && item.at.Before(filter.from) {
			result.excluded++
			continue
		}
		if filter.hasTo && item.at.After(filter.to) {
			result.excluded++
			continue
		}
		result.items = append(result.items, item)
	}
	return result
}

// meetingMatchesRoom reports whether an entry belongs to the room a selector
// names.
//
// Exact equality on the room id, and nothing else. The id is opaque — a
// derivation, not a name — so substring or prefix matching it would be
// meaningless, and the value is always copied from a `meetings rooms` listing
// rather than typed from memory.
//
// A meeting that carries no room is matched by no selector at all, which is why
// `rooms` counts those separately instead of inventing a bucket for them.
func meetingMatchesRoom(entry meetingsCatalogEntry, selector string) bool {
	id := strings.TrimSpace(entry.RoomID)
	return id != "" && id == selector
}
