package operator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Durable annotation documents and their relational search projection share one
// transaction and database. Archive files can seed a replacement database, but
// an existing database must never be discarded during a schema upgrade.
const (
	annotationsStoreFilename = "annotations.sqlite3"

	// annotationsSchemaVersion is upgraded through managed migrations.
	// 10: meetings are keyed by id, not file name (#475).
	annotationsSchemaVersion = 10

	annotationsStateIndexed = "indexed"
	// annotationsStateUnavailable: the meeting is known but its marks could not
	// be read, so it counts against coverage rather than as untagged.
	annotationsStateUnavailable = "unavailable"

	// The format's contract, duplicated from the CLI's portable package, which
	// the operator cannot import.
	annotationsDocFormatV1     = "cassini.annotations.v1"
	annotationsTargetMeeting   = "meeting"
	annotationsTargetTimeRange = "time-range"

	// annotationsMetaBuilt is the annotations_meta key a completed rebuild sets.
	annotationsMetaBuilt = "built"
)

// annotationsNamespaceRE is the only namespace shape offered to a writer: a
// lowercase urn:uuid, as the CLI's validation requires.
var annotationsNamespaceRE = regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// errAnnotationIndexBuilding is Namespace refusing while the first rebuild of a
// never-built index runs: against an index that does not yet know the archive,
// a label lookup would miss and mint a second id for a word already in use.
var errAnnotationIndexBuilding = errors.New("the tag index has not finished its first rebuild")

const annotationsSchemaSQL = `
CREATE TABLE IF NOT EXISTS annotations_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- References only: the caller's own catalog supplies dates and rooms. The one
-- exception is title: a user-set rename (the document's meeting.title, D-862)
-- is projected here so catalog resolution can overlay it without reading the
-- file.
CREATE TABLE IF NOT EXISTS meeting_annotations (
  meeting_id       TEXT PRIMARY KEY, -- the meeting id
  state            TEXT NOT NULL,
  revision         INTEGER NOT NULL DEFAULT 0,
  -- 0 when the marks were made against other audio: they still tag the
  -- meeting, but their ranges are never cited against this audio.
  resolved         INTEGER NOT NULL DEFAULT 1,
  namespace        TEXT NOT NULL DEFAULT '',
  -- The bytes these rows came from, so a rebuild skips an unchanged file.
  container_sha256 TEXT NOT NULL DEFAULT '',
  -- The document's user-set meeting title, '' when nobody renamed it.
  title            TEXT NOT NULL DEFAULT ''
);

-- Per meeting, because relabel is per file: one id can carry several labels.
CREATE TABLE IF NOT EXISTS annotation_tag (
  meeting_id    TEXT NOT NULL REFERENCES meeting_annotations(meeting_id) ON DELETE CASCADE,
  tag_id       TEXT NOT NULL,
  label        TEXT NOT NULL,
	-- foldTagLabel(label): SQLite's NOCASE folds ASCII only.
	label_folded TEXT NOT NULL,
	color        TEXT,
	icon         TEXT,
  PRIMARY KEY (meeting_id, tag_id)
);

CREATE TABLE IF NOT EXISTS annotation_item (
  meeting_id TEXT NOT NULL REFERENCES meeting_annotations(meeting_id) ON DELETE CASCADE,
  tag_id    TEXT NOT NULL,
  kind      TEXT NOT NULL,
  start_ms  INTEGER,
  end_ms    INTEGER
);

CREATE INDEX IF NOT EXISTS annotation_item_by_meeting ON annotation_item(meeting_id, tag_id);
CREATE INDEX IF NOT EXISTS annotation_tag_by_label ON annotation_tag(label_folded);
CREATE INDEX IF NOT EXISTS annotation_tag_by_id ON annotation_tag(tag_id, meeting_id);
`

// annotationStore implements annotationIndex for the write paths, and serves
// the vocabulary, tag narrowing and the marks a search hit cites.
type annotationStore struct {
	sidecarDB
	// rebuildPending is set while the first rebuild of a never-built index runs.
	rebuildPending atomic.Bool
}

var _ annotationIndex = (*annotationStore)(nil)

// annotationReads is the concrete store behind rt.annotations, or nil — the
// read routes then answer 503, never an empty result.
func (rt *Runtime) annotationReads() *annotationStore {
	if rt == nil {
		return nil
	}
	store, _ := rt.annotations.(*annotationStore)
	return store
}

func openAnnotationStore(path string, logger *log.Logger) (*annotationStore, error) {
	db, err := openDurableAnnotationDB(path)
	if err != nil {
		return nil, err
	}
	return &annotationStore{sidecarDB: db}, nil
}

// foldTagLabel is what "the same label" means everywhere in the operator:
// trimmed, then lower-cased by Go, which folds Unicode as well as ASCII.
func foldTagLabel(label string) string {
	return strings.ToLower(strings.TrimSpace(label))
}

// --- ingest -----------------------------------------------------------------

// projectedDocument is the minimal v1 reader: tolerant where the writer is
// strict, because one malformed mark must cost that mark, not the meeting.
type projectedDocument struct {
	Format          string `json:"format"`
	Revision        int    `json:"revision"`
	AudioOpusSHA256 string `json:"audioOpusSha256"`
	TagNamespace    string `json:"tagNamespace"`
	Tags            []struct {
		ID    string  `json:"id"`
		Label string  `json:"label"`
		Color *string `json:"color"`
		Icon  *string `json:"icon"`
	} `json:"tags"`
	Items []struct {
		ID     string `json:"id"`
		TagID  string `json:"tagId"`
		Target struct {
			Kind    string `json:"kind"`
			StartMS *int64 `json:"startMs"`
			EndMS   *int64 `json:"endMs"`
		} `json:"target"`
	} `json:"items"`
	Meeting *struct {
		Title string `json:"title"`
	} `json:"meeting"`
}

type projectedTag struct {
	id, label   string
	color, icon *string
}

type projectedItem struct {
	tagID, kind    string
	startMS, endMS sql.NullInt64
}

// projectedMeeting is what one file contributes to the index.
type projectedMeeting struct {
	unreadable bool
	revision   int
	resolved   bool
	namespace  string
	title      string
	tags       []projectedTag
	items      []projectedItem
}

// projectAnnotations reads one file's document into rows. Absent or null is a
// meeting with no marks. A document in another format may carry marks this
// reader cannot see, so it is unreadable rather than a confident zero. Inside a
// v1 document, an entry it cannot interpret is skipped on its own.
func projectAnnotations(raw json.RawMessage, cliResolved *bool, fileAudio string) projectedMeeting {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return projectedMeeting{resolved: true}
	}
	var doc projectedDocument
	if err := json.Unmarshal(trimmed, &doc); err != nil || doc.Format != annotationsDocFormatV1 {
		return projectedMeeting{unreadable: true}
	}

	out := projectedMeeting{revision: doc.Revision, namespace: strings.TrimSpace(doc.TagNamespace)}
	if doc.Meeting != nil {
		out.title = strings.TrimSpace(doc.Meeting.Title)
	}
	// The CLI's verdict when it gave one; otherwise the same comparison.
	if cliResolved != nil {
		out.resolved = *cliResolved
	} else {
		audio := strings.ToLower(strings.TrimSpace(doc.AudioOpusSHA256))
		out.resolved = audio != "" && audio == strings.ToLower(strings.TrimSpace(fileAudio))
	}

	defined := make(map[string]bool, len(doc.Tags))
	for _, tag := range doc.Tags {
		id, label := strings.TrimSpace(tag.ID), strings.TrimSpace(tag.Label)
		if id == "" || label == "" || defined[id] {
			continue
		}
		defined[id] = true
		out.tags = append(out.tags, projectedTag{id: id, label: label, color: tag.Color, icon: tag.Icon})
	}
	seen := make(map[string]bool, len(doc.Items))
	for _, item := range doc.Items {
		id, tagID := strings.TrimSpace(item.ID), strings.TrimSpace(item.TagID)
		if id == "" || seen[id] || !defined[tagID] {
			continue
		}
		row := projectedItem{tagID: tagID, kind: item.Target.Kind}
		switch item.Target.Kind {
		case annotationsTargetMeeting:
		case annotationsTargetTimeRange:
			start, end := item.Target.StartMS, item.Target.EndMS
			if start == nil || end == nil || *start < 0 || *end <= *start {
				continue
			}
			row.startMS = sql.NullInt64{Int64: *start, Valid: true}
			row.endMS = sql.NullInt64{Int64: *end, Valid: true}
		default:
			// A kind this reader cannot say the coverage of.
			continue
		}
		seen[id] = true
		out.items = append(out.items, row)
	}
	return out
}

// Record replaces everything known about opusName with what its file now
// carries (annotationIndex). Live writes race — revision 5's slower Record must
// not replace 6's rows — so a lower revision than the recorded one is skipped.
func (s *annotationStore) Record(ctx context.Context, opusName string, result annotateResult) error {
	_, err := s.record(ctx, opusName, result, true)
	return err
}

// record is Record reporting the state the meeting ended in. The rebuild
// passes onlyIfNewer=false: it read the delivered file itself, so what it saw
// is the truth even if older.
func (s *annotationStore) record(ctx context.Context, opusName string, result annotateResult, onlyIfNewer bool) (string, error) {
	projected := projectAnnotations(result.Annotations, result.Resolved, result.AudioOpusSHA256)
	if result.Unsupported {
		projected.unreadable = true
	}
	if projected.revision == 0 {
		projected.revision = result.Revision
	}
	return s.replace(ctx, opusName, projected, result.ContainerSHA256, onlyIfNewer, &result)
}

// MarkUnavailable records opusName as unreadable (annotationIndex), with no
// container digest, so a rebuild reads the file again rather than skipping it.
func (s *annotationStore) MarkUnavailable(ctx context.Context, opusName, _ string) error {
	_, err := s.replace(ctx, opusName, projectedMeeting{unreadable: true}, "", false)
	return err
}

// replace swaps a meeting's rows in one transaction — replace, never merge, so
// a mark removed from the file leaves the index too. "" state means skipped.
func (s *annotationStore) replace(ctx context.Context, opusName string, m projectedMeeting, container string, onlyIfNewer bool, documents ...*annotateResult) (string, error) {
	name := strings.TrimSpace(opusName)
	if err := checkMeetingID(name); err != nil {
		return "", err
	}
	state := annotationsStateIndexed
	if m.unreadable {
		state = annotationsStateUnavailable
	}
	skipped := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM annotation_head WHERE meeting_id=? AND (desired != confirmed OR republish_json IS NOT NULL)`, name).Scan(&pending); err != nil {
			return err
		}
		if pending != 0 {
			skipped = true
			var republishing bool
			if err := tx.QueryRowContext(ctx, `SELECT republish_json IS NOT NULL FROM annotation_head WHERE meeting_id=?`, name).Scan(&republishing); err != nil {
				return err
			}
			if !republishing && len(documents) > 0 && documents[0] != nil && !m.unreadable {
				if err := refreshAnnotationAudio(ctx, tx, name, *documents[0]); err != nil {
					return err
				}
			}
			return rebuildDesiredAnnotationProjection(ctx, tx, name)
		}
		if onlyIfNewer {
			var current int
			switch err := tx.QueryRowContext(ctx,
				`SELECT revision FROM meeting_annotations WHERE meeting_id = ?`, name).Scan(&current); {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return fmt.Errorf("read the recorded revision: %w", err)
			case current > m.revision:
				skipped = true
				return nil
			}
		}
		if err := replaceAnnotationProjection(ctx, tx, name, m, container, state); err != nil {
			return err
		}
		if len(documents) > 0 && documents[0] != nil && !m.unreadable {
			return importAnnotationSnapshot(ctx, tx, name, *documents[0])
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM annotation_head WHERE meeting_id=? AND desired=confirmed`, name)
		return err
	})
	if err != nil || skipped {
		return "", err
	}
	return state, nil
}

// Titles answers the user-set meeting titles among names — only the meetings
// someone renamed (annotationTitleSource). Catalog resolution overlays these
// onto the entries it serves, so a rename shows everywhere the moment it is
// committed, without waiting for the write-behind to land in the file (D-862).
func (s *annotationStore) Titles(ctx context.Context, names []string) (map[string]string, error) {
	titles := map[string]string{}
	if len(names) == 0 {
		return titles, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT meeting_id, title
  FROM meeting_annotations
 WHERE title != '' AND meeting_id IN (SELECT value FROM json_each(?1))`, namesJSON(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, title string
		if err := rows.Scan(&name, &title); err != nil {
			return nil, err
		}
		titles[name] = title
	}
	return titles, rows.Err()
}

// deleteAnnotationRows drops a meeting and its rows — explicitly, so
// correctness does not hang on the per-connection foreign_keys pragma.
func deleteAnnotationRows(ctx context.Context, tx *sql.Tx, opusName string) error {
	for _, stmt := range []string{
		`DELETE FROM annotation_item WHERE meeting_id = ?`,
		`DELETE FROM annotation_tag WHERE meeting_id = ?`,
		`DELETE FROM meeting_annotations WHERE meeting_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, opusName); err != nil {
			return fmt.Errorf("drop meeting annotations: %w", err)
		}
	}
	return nil
}

// --- the installation's vocabulary -----------------------------------------

// ResolveLabel maps a label to the tag id the caller's visible meetings already
// use for it across document namespaces (annotationIndex). Hidden meetings
// are never consulted: getting an id back would reveal that a meeting the
// caller cannot open carries the word. Several ids with one label — files
// tagged before the index existed — resolve to the one on the most meetings,
// preferring exact spelling, then frequency, then the smallest id.
func (s *annotationStore) ResolveLabel(ctx context.Context, label string, visible []string) (string, bool, error) {
	folded := foldTagLabel(label)
	if folded == "" {
		return "", false, nil
	}
	query := `
SELECT t.tag_id
  FROM annotation_tag t
  JOIN meeting_annotations m ON m.meeting_id = t.meeting_id AND m.state = ?2
  JOIN json_each(?3) v ON v.value = t.meeting_id
 WHERE t.label_folded = ?1`
	args := []any{folded, annotationsStateIndexed, namesJSON(visible), strings.TrimSpace(label)}
	query += `
 GROUP BY t.tag_id
 ORDER BY SUM(t.label = ?4) DESC, COUNT(*) DESC, t.tag_id
 LIMIT 1`
	var tagID string
	switch err := s.db.QueryRowContext(ctx, query, args...).Scan(&tagID); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("resolve tag label: %w", err)
	}
	return tagID, true, nil
}

// Namespace is the installation's tag namespace (annotationIndex): the one most
// indexed files carry, or "" when none does — the CLI then keeps the file's own
// or mints one. Nothing is stored, so a rebuilt index answers the same.
func (s *annotationStore) Namespace(ctx context.Context) (string, error) {
	if s.rebuildPending.Load() {
		return "", errAnnotationIndexBuilding
	}
	return s.archiveNamespace(ctx)
}

// archiveNamespace is the well-formed namespace carried by the most indexed
// files, ties to the smallest; "" when none carries one.
func (s *annotationStore) archiveNamespace(ctx context.Context) (string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT namespace FROM meeting_annotations
 WHERE state = ? AND namespace != ''
 GROUP BY namespace
 ORDER BY COUNT(*) DESC, namespace`, annotationsStateIndexed)
	if err != nil {
		return "", fmt.Errorf("read archive namespaces: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var namespace string
		if err := rows.Scan(&namespace); err != nil {
			return "", fmt.Errorf("scan archive namespace: %w", err)
		}
		if annotationsNamespaceRE.MatchString(namespace) {
			return namespace, nil
		}
	}
	return "", rows.Err()
}

// --- reads for one caller ---------------------------------------------------

// annotationCoverage is how many of the caller's visible meetings the index
// holds marks for; Indexed below Visible means a partial answer.
type annotationCoverage struct {
	Visible int `json:"visible"`
	Indexed int `json:"indexed"`
}

// tagVocabularyEntry is one tag as the caller's visible meetings use it.
type tagVocabularyEntry struct {
	TagID     string `json:"tagId"`
	Namespace string `json:"namespace"`
	// Label is the one most of those meetings give the tag, ties to the
	// smallest: relabel is per file.
	Label    string `json:"label"`
	Meetings int    `json:"meetings"`
	Marks    int    `json:"marks"`
	// Appearance is the most common per-recording value, with a stable lexical
	// tie-break. It is a vocabulary convenience only; each archive remains
	// authoritative for its own tag appearance.
	Color string `json:"color"`
	Icon  string `json:"icon"`
}

func (s *annotationStore) Coverage(ctx context.Context, visible []string) (annotationCoverage, error) {
	names := uniqueNames(visible)
	coverage := annotationCoverage{Visible: len(names)}
	if len(names) == 0 {
		return coverage, nil
	}
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM meeting_annotations m
  JOIN json_each(?1) v ON v.value = m.meeting_id
 WHERE m.state = ?2`, namesJSON(names), annotationsStateIndexed).Scan(&coverage.Indexed); err != nil {
		return annotationCoverage{}, fmt.Errorf("read annotations coverage: %w", err)
	}
	return coverage, nil
}

// Vocabulary lists the tags marked on the caller's visible meetings, counted
// over those meetings only, keyed by tag ID, like writes and styles. A tag whose every
// mark is of a kind this reader does not know has nothing to point at and is
// not listed.
func (s *annotationStore) Vocabulary(ctx context.Context, visible []string) ([]tagVocabularyEntry, error) {
	names := uniqueNames(visible)
	if len(names) == 0 {
		return []tagVocabularyEntry{}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT m.namespace, t.tag_id, t.label, t.color, t.icon, COUNT(*)
  FROM annotation_item i
  JOIN json_each(?1) v       ON v.value = i.meeting_id
  JOIN meeting_annotations m ON m.meeting_id = i.meeting_id AND m.state = ?2
  JOIN annotation_tag t      ON t.meeting_id = i.meeting_id AND t.tag_id = i.tag_id
 GROUP BY i.meeting_id, t.tag_id`, namesJSON(names), annotationsStateIndexed)
	if err != nil {
		return nil, fmt.Errorf("read tag vocabulary: %w", err)
	}
	defer rows.Close()

	type tally struct {
		entry      tagVocabularyEntry
		labels     map[string]int
		namespaces map[string]int
		styles     map[string]int
	}
	tallies := map[string]*tally{}
	for rows.Next() {
		var namespace, tagID, label string
		var color, icon sql.NullString
		var marks int
		if err := rows.Scan(&namespace, &tagID, &label, &color, &icon, &marks); err != nil {
			return nil, fmt.Errorf("scan tag vocabulary: %w", err)
		}
		t := tallies[tagID]
		if t == nil {
			t = &tally{entry: tagVocabularyEntry{TagID: tagID}, labels: map[string]int{}, namespaces: map[string]int{}, styles: map[string]int{}}
			tallies[tagID] = t
		}
		// One row per (meeting, tag).
		t.entry.Meetings++
		t.entry.Marks += marks
		t.labels[label]++
		t.namespaces[namespace]++
		t.styles[color.String+"\x00"+icon.String]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tag vocabulary: %w", err)
	}

	out := make([]tagVocabularyEntry, 0, len(tallies))
	for _, t := range tallies {
		t.entry.Label = mostCommonLabel(t.labels)
		t.entry.Namespace = mostCommonLabel(t.namespaces)
		style := mostCommonLabel(t.styles)
		t.entry.Color, t.entry.Icon, _ = strings.Cut(style, "\x00")
		out = append(out, t.entry)
	}
	sort.Slice(out, func(i, j int) bool {
		fi, fj := foldTagLabel(out[i].Label), foldTagLabel(out[j].Label)
		if fi != fj {
			return fi < fj
		}
		if out[i].TagID != out[j].TagID {
			return out[i].TagID < out[j].TagID
		}
		return out[i].Namespace < out[j].Namespace
	})
	return out, nil
}

// tagStyledOtherwise reports whether a visible carrier does not already have
// every requested appearance field. A nil requested field is left untouched.
func (s *annotationStore) tagStyledOtherwise(ctx context.Context, tagID string, color, icon *string, visible []string) (bool, error) {
	if color == nil && icon == nil {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT t.color, t.icon
  FROM annotation_tag t
  JOIN json_each(?2) v ON v.value = t.meeting_id
 WHERE t.tag_id = ?1`, tagID, namesJSON(visible))
	if err != nil {
		return false, fmt.Errorf("look up a tag's appearance: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var existingColor, existingIcon sql.NullString
		if err := rows.Scan(&existingColor, &existingIcon); err != nil {
			return false, fmt.Errorf("scan a tag's appearance: %w", err)
		}
		if (color != nil && (!existingColor.Valid || existingColor.String != *color)) ||
			(icon != nil && (!existingIcon.Valid || existingIcon.String != *icon)) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// meetingTagMarks is how one meeting carries one tag.
type meetingTagMarks struct {
	TagID     string  `json:"tagId"`
	Whole     bool    `json:"whole"`
	Stretches int     `json:"stretches"`
	Color     *string `json:"color,omitempty"`
	Icon      *string `json:"icon,omitempty"`
}

// meetingTags is, per visible meeting whose marks are resolved, the tags it
// carries: on the whole meeting, and on how many stretches.
func (s *annotationStore) meetingTags(ctx context.Context, visible []string) (map[string][]meetingTagMarks, error) {
	out := map[string][]meetingTagMarks{}
	names := uniqueNames(visible)
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT i.meeting_id, i.tag_id, MAX(i.kind = ?3), SUM(i.kind = ?4), t.color, t.icon
  FROM annotation_item i
  JOIN json_each(?1) v       ON v.value = i.meeting_id
  JOIN meeting_annotations m ON m.meeting_id = i.meeting_id AND m.state = ?2 AND m.resolved = 1
  JOIN annotation_tag t      ON t.meeting_id = i.meeting_id AND t.tag_id = i.tag_id
 GROUP BY i.meeting_id, i.tag_id
 ORDER BY i.meeting_id, i.tag_id`, namesJSON(names), annotationsStateIndexed, annotationsTargetMeeting, annotationsTargetTimeRange)
	if err != nil {
		return nil, fmt.Errorf("read meeting tags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var entry meetingTagMarks
		var color, icon sql.NullString
		if err := rows.Scan(&name, &entry.TagID, &entry.Whole, &entry.Stretches, &color, &icon); err != nil {
			return nil, fmt.Errorf("scan meeting tags: %w", err)
		}
		if color.Valid {
			entry.Color = &color.String
		}
		if icon.Valid {
			entry.Icon = &icon.String
		}
		out[name] = append(out[name], entry)
	}
	return out, rows.Err()
}

func mostCommonLabel(labels map[string]int) string {
	best, bestCount := "", -1
	for label, count := range labels {
		if count > bestCount || (count == bestCount && label < best) {
			best, bestCount = label, count
		}
	}
	return best
}

// taggedMeetings is the meetings in visible carrying at least one mark of tag,
// matched by id exactly or by label case-insensitively. The CROSS JOIN makes
// the visible set the outer loop, so the cost does not grow with hidden
// meetings carrying the tag, and a tag only they carry narrows to the same
// empty set as one nobody uses.
func (s *annotationStore) taggedMeetings(ctx context.Context, tag string, visible []string) (map[string]bool, error) {
	out := map[string]bool{}
	trimmed := strings.TrimSpace(tag)
	names := uniqueNames(visible)
	if trimmed == "" || len(names) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT i.meeting_id
  FROM json_each(?4) v
 CROSS JOIN annotation_item i ON i.meeting_id = v.value
  JOIN annotation_tag t      ON t.meeting_id = i.meeting_id AND t.tag_id = i.tag_id
  JOIN meeting_annotations m ON m.meeting_id = i.meeting_id AND m.state = ?3
 WHERE t.tag_id = ?1 OR t.label_folded = ?2`,
		trimmed, foldTagLabel(trimmed), annotationsStateIndexed, namesJSON(names))
	if err != nil {
		return nil, fmt.Errorf("resolve tag: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan tagged meeting: %w", err)
		}
		out[name] = true
	}
	return out, rows.Err()
}

// searchHitMark is one tag a search hit's range overlaps.
type searchHitMark struct {
	TagID string `json:"tagId"`
	Label string `json:"label"`
}

// markSpan is a half-open range in one meeting.
type markSpan struct {
	opusName       string
	startMS, endMS int64
}

// marksOverlapping answers, per span, the tags whose time-range marks overlap
// it; half-open, so touching is not overlapping. An entry is nil when the
// meeting's marks are unknown — not indexed, unreadable, or made against other
// audio, whose ranges would point at the wrong moment — and non-nil, possibly
// empty, otherwise. Whole-meeting marks are never cited.
func (s *annotationStore) marksOverlapping(ctx context.Context, spans []markSpan) ([][]searchHitMark, error) {
	out := make([][]searchHitMark, len(spans))
	if len(spans) == 0 {
		return out, nil
	}
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.opusName)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT m.meeting_id, i.tag_id, t.label, i.start_ms, i.end_ms
  FROM meeting_annotations m
  JOIN json_each(?1) v        ON v.value = m.meeting_id
  LEFT JOIN annotation_item i ON i.meeting_id = m.meeting_id AND i.kind = ?3
  LEFT JOIN annotation_tag t  ON t.meeting_id = i.meeting_id AND t.tag_id = i.tag_id
 WHERE m.state = ?2 AND m.resolved = 1`, namesJSON(names), annotationsStateIndexed, annotationsTargetTimeRange)
	if err != nil {
		return nil, fmt.Errorf("read marks for hits: %w", err)
	}
	defer rows.Close()
	type rangeMark struct {
		tagID, label   string
		startMS, endMS int64
	}
	known := map[string][]rangeMark{}
	for rows.Next() {
		var name string
		var tagID, label sql.NullString
		var start, end sql.NullInt64
		if err := rows.Scan(&name, &tagID, &label, &start, &end); err != nil {
			return nil, fmt.Errorf("scan mark for hit: %w", err)
		}
		marks := known[name]
		if tagID.Valid && label.Valid {
			marks = append(marks, rangeMark{tagID.String, label.String, start.Int64, end.Int64})
		}
		known[name] = marks
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read marks for hits: %w", err)
	}

	for i, span := range spans {
		marks, ok := known[span.opusName]
		if !ok {
			continue
		}
		out[i] = []searchHitMark{}
		seen := map[string]bool{}
		for _, mark := range marks {
			if mark.startMS < span.endMS && span.startMS < mark.endMS && !seen[mark.tagID] {
				seen[mark.tagID] = true
				out[i] = append(out[i], searchHitMark{TagID: mark.tagID, Label: mark.label})
			}
		}
		sort.Slice(out[i], func(a, b int) bool {
			fa, fb := foldTagLabel(out[i][a].Label), foldTagLabel(out[i][b].Label)
			if fa != fb {
				return fa < fb
			}
			return out[i][a].TagID < out[i][b].TagID
		})
	}
	return out, nil
}

// --- changing a tag ---------------------------------------------------------

// tagCarriers is the recordings among visible that carry tagID.
func (s *annotationStore) tagCarriers(ctx context.Context, tagID string, visible []string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT t.meeting_id
  FROM annotation_tag t
  JOIN json_each(?2) v ON v.value = t.meeting_id
 WHERE t.tag_id = ?1
 ORDER BY t.meeting_id`, tagID, namesJSON(visible))
	if err != nil {
		return nil, fmt.Errorf("read the recordings carrying a tag: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan a recording carrying a tag: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (s *annotationStore) TagVisible(ctx context.Context, tagID string, visible []string) (bool, error) {
	names, err := s.tagCarriers(ctx, tagID, visible)
	return len(names) > 0, err
}

// tagLabelledOtherwise reports whether one of visible carries tagID under a
// label other than label.
func (s *annotationStore) tagLabelledOtherwise(ctx context.Context, tagID, label string, visible []string) (bool, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx, `
SELECT 1
  FROM annotation_tag t
  JOIN json_each(?3) v ON v.value = t.meeting_id
 WHERE t.tag_id = ?1 AND t.label != ?2
 LIMIT 1`, tagID, label, namesJSON(visible)).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("look up a tag's labels: %w", err)
	}
	return true, nil
}

// labelOwner is a tag other than except that one of visible labels label.
func (s *annotationStore) labelOwner(ctx context.Context, label, except string, visible []string) (string, bool, error) {
	var tagID string
	switch err := s.db.QueryRowContext(ctx, `
SELECT t.tag_id
  FROM annotation_tag t
  JOIN json_each(?3) v ON v.value = t.meeting_id
 WHERE t.label_folded = ?1 AND t.tag_id != ?2
 ORDER BY t.tag_id
 LIMIT 1`, foldTagLabel(label), except, namesJSON(visible)).Scan(&tagID); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("look up a tag label: %w", err)
	}
	return tagID, true, nil
}

// tagInUse reports whether any indexed recording, whoever may read it, carries
// tagID. It only ever decides what happens to the tag's style.
func (s *annotationStore) tagInUse(ctx context.Context, tagID string) (bool, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx, `SELECT 1 FROM annotation_tag WHERE tag_id = ? LIMIT 1`, tagID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("look up a tag: %w", err)
	}
	return true, nil
}

// --- rebuild support --------------------------------------------------------

// recordedContainers is each recorded meeting's container digest ("" when
// unknown), for a rebuild deciding whether a file needs reading again.
func (s *annotationStore) recordedContainers(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.meeting_id, CASE WHEN h.desired IS NULL AND m.state='indexed' THEN '' ELSE m.container_sha256 END FROM meeting_annotations m LEFT JOIN annotation_head h ON h.meeting_id=m.meeting_id`)
	if err != nil {
		return nil, fmt.Errorf("read recorded annotations: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, container string
		if err := rows.Scan(&name, &container); err != nil {
			return nil, fmt.Errorf("scan recorded annotations: %w", err)
		}
		out[name] = container
	}
	return out, rows.Err()
}

// builtOnce reports whether a rebuild has ever completed on this index.
func (s *annotationStore) builtOnce(ctx context.Context) (bool, error) {
	var value string
	switch err := s.db.QueryRowContext(ctx,
		`SELECT value FROM annotations_meta WHERE key = ?`, annotationsMetaBuilt).Scan(&value); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the index's build marker: %w", err)
	}
	return true, nil
}

// markBuilt records that a rebuild has completed, with when.
func (s *annotationStore) markBuilt(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO annotations_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		annotationsMetaBuilt, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("record the index's build marker: %w", err)
	}
	return nil
}

func uniqueNames(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// namesJSON binds a set of names for json_each; a []string always encodes.
func namesJSON(names []string) string {
	encoded, _ := json.Marshal(uniqueNames(names))
	return string(encoded)
}

// Rebuild only disposable query rows. Durable desired/confirmed pointers and
// receipts stay intact, even when the archive still has an older document.
func rebuildDesiredAnnotationProjection(ctx context.Context, tx *sql.Tx, name string) error {
	var data []byte
	var container sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT s.result_json,m.container_sha256
 FROM annotation_head h JOIN annotation_snapshot s ON s.id=h.desired
 LEFT JOIN meeting_annotations m ON m.meeting_id=h.meeting_id WHERE h.meeting_id=?`, name).Scan(&data, &container)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var desired annotateResult
	if err := json.Unmarshal(data, &desired); err != nil {
		return err
	}
	m := projectAnnotations(desired.Annotations, desired.Resolved, desired.AudioOpusSHA256)
	if m.unreadable || desired.Unsupported {
		return errors.New("durable annotation document cannot be projected")
	}
	if m.revision == 0 {
		m.revision = desired.Revision
	}
	if !container.Valid {
		container.String = desired.ContainerSHA256
	}
	return replaceAnnotationProjection(ctx, tx, name, m, container.String, annotationsStateIndexed)
}

func replaceAnnotationProjection(ctx context.Context, tx *sql.Tx, name string, m projectedMeeting, container, state string) error {
	if err := deleteAnnotationRows(ctx, tx, name); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO meeting_annotations (meeting_id, state, revision, resolved, namespace, container_sha256, title)
VALUES (?, ?, ?, ?, ?, ?, ?)`, name, state, m.revision, m.resolved, m.namespace,
		strings.ToLower(strings.TrimSpace(container)), m.title); err != nil {
		return fmt.Errorf("record meeting annotations: %w", err)
	}
	for _, tag := range m.tags {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO annotation_tag (meeting_id, tag_id, label, label_folded, color, icon) VALUES (?, ?, ?, ?, ?, ?)`,
			name, tag.id, tag.label, foldTagLabel(tag.label), tag.color, tag.icon); err != nil {
			return fmt.Errorf("insert tag: %w", err)
		}
	}
	for _, item := range m.items {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO annotation_item (meeting_id, tag_id, kind, start_ms, end_ms) VALUES (?, ?, ?, ?, ?)`,
			name, item.tagID, item.kind, item.startMS, item.endMS); err != nil {
			return fmt.Errorf("insert mark: %w", err)
		}
	}

	return nil
}
