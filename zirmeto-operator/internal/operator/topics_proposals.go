package operator

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Recurring-topic proposals (docs/proposals/automatic-tagging, "Recurring-
// topic proposals"): per Talk room, passages that no topic covers are grouped
// by meaning, and a group that recurs over several meetings and days becomes
// a proposal people can turn into a topic. Pure Go over the stored vectors.

// The cosines are on recipe r2's vectors. The join was set on a room's real
// meetings (Gate 2): at 0.80 a room collapsed into three groups, at 0.84 a
// theme that recurred over fifteen meetings split apart.
const (
	proposalMinWords       = 40
	proposalJoinCosine     = 0.83
	proposalMinMeetings    = 3
	proposalMinDays        = 3
	proposalMaxOpenDefault = 12
	proposalWindow         = 90 * 24 * time.Hour
	proposalRoomEvery      = 6 * time.Hour
	proposalNightly        = 24 * time.Hour
	proposalRecomputeEvery = 10 * time.Minute
	proposalEdgeShare      = 0.05
	proposalNearestCosine  = 0.78
	proposalMatchOverlap   = 0.5
	// proposalSamePassage is how much of the shorter of two time ranges of
	// a meeting must overlap the other for them to count as one passage.
	proposalSamePassage   = 0.5
	proposalMatchCentroid = 0.90
)

// Proposal states.
const (
	proposalOpen      = "open"
	proposalApproved  = "approved"
	proposalLinked    = "linked"
	proposalDismissed = "dismissed"
	proposalStale     = "stale"
	proposalRecompute = "recompute"
)

const topicMetaNightly = "proposals_nightly"

// proposalSeams are the seams for tests of the proposal code and of the
// library's create route, part of topicsService.
type proposalSeams struct {
	// proposalMaxOpen caps the open proposals of a room; 0 is
	// proposalMaxOpenDefault.
	proposalMaxOpen int
	// proposalBeforeWrite runs between naming a room's groups and writing
	// them, proposalBeforeDecide between a decision's checks and its
	// transaction: tests change things in those gaps.
	proposalBeforeWrite, proposalBeforeDecide func()
	// libraryBeforeResolve runs in a library create between its replay
	// check and resolving the new topic's id.
	libraryBeforeResolve func()
}

// maxOpenProposals caps the open proposals of a room.
func (p proposalSeams) maxOpenProposals() int {
	if p.proposalMaxOpen > 0 {
		return p.proposalMaxOpen
	}
	return proposalMaxOpenDefault
}

// topicMeetingInfo is what clustering needs from a meeting's catalog entry.
type topicMeetingInfo struct {
	RoomID string
	At     time.Time
}

// meetingInfo reads the room and date of meetings from the metadata index.
func (s *meetingMetadataStore) meetingInfo(ctx context.Context, names []string) (map[string]topicMeetingInfo, error) {
	out := map[string]topicMeetingInfo{}
	if s == nil || len(names) == 0 {
		return out, nil
	}
	set, _ := json.Marshal(uniqueNames(names))
	rows, err := s.db.QueryContext(ctx, `SELECT meeting_id,entry_json FROM meeting_metadata WHERE meeting_id IN (SELECT value FROM json_each(?)) ORDER BY indexed_at`, string(set))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var entry struct {
			RoomID    string `json:"roomId"`
			DateLabel string `json:"dateLabel"`
		}
		if json.Unmarshal([]byte(raw), &entry) != nil {
			continue
		}
		info := topicMeetingInfo{RoomID: entry.RoomID}
		label := strings.TrimSpace(entry.DateLabel)
		for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04:05Z07:00", "2006-01-02"} {
			if at, err := time.Parse(layout, label[:min(len(label), len(layout))]); err == nil {
				info.At = at
				break
			}
		}
		out[name] = info
	}
	return out, rows.Err()
}

// proposalCandidate is a passage no topic covers.
type proposalCandidate struct {
	Opus     string
	At       time.Time
	StartMS  int64
	EndMS    int64
	Duration int64
	Vector   []float32
	// Sim is set on a stored proposal's member: its cosine to the centroid
	// it was written with.
	Sim float64
}

func (c proposalCandidate) key() string { return fmt.Sprintf("%s\x00%d", c.Opus, c.StartMS) }

// proposalGroup is one cluster of candidates.
type proposalGroup struct {
	Members  []proposalCandidate
	Centroid []float32
}

func (g proposalGroup) meetings() map[string]bool {
	out := map[string]bool{}
	for _, m := range g.Members {
		out[m.Opus] = true
	}
	return out
}

func (g proposalGroup) days() int {
	days := map[string]bool{}
	for _, m := range g.Members {
		days[m.At.UTC().Format(time.DateOnly)] = true
	}
	return len(days)
}

// edges says whether most of the group's passages sit in the first or last
// 5% of their meeting: greetings and wrap-ups.
func (g proposalGroup) edges() bool {
	n := 0
	for _, m := range g.Members {
		if m.Duration <= 0 {
			continue
		}
		margin := int64(float64(m.Duration) * proposalEdgeShare)
		if m.StartMS < margin || m.EndMS > m.Duration-margin {
			n++
		}
	}
	return n*2 > len(g.Members)
}

func normalizedSum(vectors [][]float32) []float32 {
	if len(vectors) == 0 {
		return nil
	}
	sum := make([]float64, len(vectors[0]))
	for _, v := range vectors {
		for i, x := range v {
			sum[i] += float64(x)
		}
	}
	var norm float64
	for _, x := range sum {
		norm += x * x
	}
	norm = math.Sqrt(norm)
	out := make([]float32, len(sum))
	for i, x := range sum {
		if norm > 0 {
			out[i] = float32(x / norm)
		}
	}
	return out
}

// clusterProposals groups candidates (deterministic for a fixed input): in
// meeting and time order each joins the nearest centroid at cosine 0.83 or
// starts a group; then one reassignment against the final centroids. Groups
// on at least 3 meetings and 3 days are returned, largest first; the cap of
// 12 open proposals is applied after matching, so decided themes do not use
// it up.
func clusterProposals(ctx context.Context, candidates []proposalCandidate) ([]proposalGroup, error) {
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.Opus != b.Opus {
			return a.Opus < b.Opus
		}
		return a.StartMS < b.StartMS
	})
	// Each group keeps its running sum and its normalised centroid, updated
	// only when a passage joins: comparing a passage with every group costs a
	// dot product per group, not a normalisation.
	type acc struct {
		sum      []float64
		centroid []float32
		members  []int
	}
	normalise := func(sum []float64, into []float32) {
		var norm float64
		for _, x := range sum {
			norm += x * x
		}
		norm = math.Sqrt(norm)
		for i, x := range sum {
			into[i] = 0
			if norm > 0 {
				into[i] = float32(x / norm)
			}
		}
	}
	var groups []*acc
	for i, c := range candidates {
		// A long room is many comparisons: stop as soon as a recording
		// takes precedence.
		if i%256 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var best *acc
		bestCos := proposalJoinCosine
		for _, g := range groups {
			if cos := topicCosine(c.Vector, g.centroid); cos >= bestCos {
				best, bestCos = g, cos
			}
		}
		if best == nil {
			best = &acc{sum: make([]float64, len(c.Vector)), centroid: make([]float32, len(c.Vector))}
			groups = append(groups, best)
		}
		for d, x := range c.Vector {
			best.sum[d] += float64(x)
		}
		normalise(best.sum, best.centroid)
		best.members = append(best.members, i)
	}
	assigned := make([][]int, len(groups))
	for i, c := range candidates {
		if i%256 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		best, bestCos := -1, proposalJoinCosine
		for g := range groups {
			if cos := topicCosine(c.Vector, groups[g].centroid); cos > bestCos || (cos == bestCos && best < 0) {
				best, bestCos = g, cos
			}
		}
		if best >= 0 {
			assigned[best] = append(assigned[best], i)
		}
	}
	var out []proposalGroup
	for _, members := range assigned {
		if len(members) == 0 {
			continue
		}
		var g proposalGroup
		var vectors [][]float32
		for _, i := range members {
			g.Members = append(g.Members, candidates[i])
			vectors = append(vectors, candidates[i].Vector)
		}
		g.Centroid = normalizedSum(vectors)
		if g.recurs() {
			out = append(out, g)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		mi, mj := len(out[i].meetings()), len(out[j].meetings())
		if mi != mj {
			return mi > mj
		}
		if len(out[i].Members) != len(out[j].Members) {
			return len(out[i].Members) > len(out[j].Members)
		}
		return out[i].Members[0].key() < out[j].Members[0].key()
	})
	return out, nil
}

// recurs says whether a group is on enough meetings and days to propose.
func (g proposalGroup) recurs() bool {
	return len(g.meetings()) >= proposalMinMeetings && g.days() >= proposalMinDays
}

// proposalCandidates are the passages of a room's meetings that no active
// topic covers at the suggestion gate.
func (t *topicsService) proposalCandidates(ctx context.Context, meetings map[string]topicMeetingInfo, inputs topicScoringInputs) ([]proposalCandidate, error) {
	var out []proposalCandidate
	names := make([]string, 0, len(meetings))
	for name := range meetings {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		set, ok, err := t.vectors.meeting(ctx, name)
		if err != nil {
			return nil, err
		}
		if !ok || !set.versions().samePassages(inputs.Versions) {
			continue
		}
		var duration int64
		for _, p := range set.Passages {
			duration = max(duration, p.EndMS)
		}
		for _, p := range set.Passages {
			if p.WordCount < proposalMinWords || coveredByATopic(p.topicPassage, duration, inputs) {
				continue
			}
			out = append(out, proposalCandidate{Opus: name, At: meetings[name].At, StartMS: p.StartMS, EndMS: p.EndMS, Duration: duration, Vector: p.Vector})
		}
	}
	return out, nil
}

// coveredByATopic says whether a passage supports some active topic at the
// same gate suggestions use.
func coveredByATopic(passage topicPassage, duration int64, inputs topicScoringInputs) bool {
	vector := passage.Vector
	if len(inputs.Controls) == 0 {
		return false
	}
	control := bestControlCosine(vector, inputs.Controls)
	for _, topic := range inputs.Topics {
		score := topicCosine(vector, topic.Vector)
		if topic.Starter != nil {
			if starterMatch(topic.Starter, passage, duration, score, score-control) {
				return true
			}
			continue
		}
		if p := topic.params(); score >= p.Threshold && score-control >= p.Margin {
			return true
		}
	}
	return false
}

// storedProposal is a topic_proposal row with its members.
type storedProposal struct {
	ID, RoomID, State, Prior       string
	Centroid                       []float32
	ModelRevision, Recipe, Chunker string
	Members                        []proposalCandidate
	Linked, NearestTag             string
	DraftName                      string
	Hints                          []string
	Flags                          map[string]bool
	MeetingCount, DayCount         int
	PassageCount                   int
}

func loadProposals(ctx context.Context, q topicQuerier, where string, args ...any) ([]storedProposal, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,room_id,state,COALESCE(prior_state,''),centroid,model_revision,recipe_version,chunker_version,
 COALESCE(draft_name,''),COALESCE(hints_json,'[]'),flags_json,COALESCE(nearest_tag_id,''),COALESCE(linked_tag_id,''),meeting_count,day_count,passage_count
 FROM topic_proposal WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	var out []storedProposal
	for rows.Next() {
		var p storedProposal
		var centroid []byte
		var hints, flags string
		if err := rows.Scan(&p.ID, &p.RoomID, &p.State, &p.Prior, &centroid, &p.ModelRevision, &p.Recipe, &p.Chunker, &p.DraftName, &hints, &flags, &p.NearestTag, &p.Linked,
			&p.MeetingCount, &p.DayCount, &p.PassageCount); err != nil {
			rows.Close()
			return nil, err
		}
		if len(centroid) > 0 {
			p.Centroid, _ = decodeTopicVector(centroid)
		}
		_ = json.Unmarshal([]byte(hints), &p.Hints)
		_ = json.Unmarshal([]byte(flags), &p.Flags)
		out = append(out, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range out {
		members, err := q.QueryContext(ctx, `SELECT meeting_id,start_ms,end_ms,sim FROM topic_proposal_member WHERE proposal_id=? ORDER BY meeting_id,start_ms`, out[i].ID)
		if err != nil {
			return nil, err
		}
		for members.Next() {
			var m proposalCandidate
			if err := members.Scan(&m.Opus, &m.StartMS, &m.EndMS, &m.Sim); err != nil {
				members.Close()
				return nil, err
			}
			out[i].Members = append(out[i].Members, m)
		}
		if err := errors.Join(members.Err(), members.Close()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// proposalOverlap is the share of the smaller member set the two have in
// common: by passage, or for a stored proposal from another vector space
// (where passage starts moved), by meeting and time overlap.
func proposalOverlap(a, b []proposalCandidate, byTime bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	common := 0
	if !byTime {
		keys := map[string]bool{}
		for _, m := range b {
			keys[m.key()] = true
		}
		for _, m := range a {
			if keys[m.key()] {
				common++
			}
		}
	} else {
		for _, m := range a {
			for _, s := range b {
				if m.Opus != s.Opus {
					continue
				}
				shorter := min(m.EndMS-m.StartMS, s.EndMS-s.StartMS)
				overlap := min(m.EndMS, s.EndMS) - max(m.StartMS, s.StartMS)
				if shorter > 0 && float64(overlap) >= proposalSamePassage*float64(shorter) {
					common++
					break
				}
			}
		}
	}
	return float64(common) / float64(min(len(a), len(b)))
}

// proposalDecided says whether a state holds a person's decision, or waits
// for a recompute that will give one back: such a proposal is never opened
// by a pass.
func proposalDecided(state string) bool {
	switch state {
	case proposalDismissed, proposalApproved, proposalLinked, proposalRecompute:
		return true
	}
	return false
}

// matchProposals pairs new groups with stored proposals of the room. A group
// continues the stored proposal it shares most members with. Failing that it
// is part of a decided proposal whose members it shares: a decided theme
// split in two, and the other half continues the proposal. Failing that it
// continues the stored proposal with the nearest centroid, at cosine 0.90 or
// more (same vector space only). Every group is matched by members before
// any is matched by centroid, so a centroid never takes a proposal from the
// group that holds its members. match[g]
// is the index of the stored proposal group g continues, partOf[g] that of
// the decided proposal it is part of; -1 for none.
func matchProposals(groups []proposalGroup, stored []storedProposal, v topicVersions) (match, partOf []int) {
	match, partOf = make([]int, len(groups)), make([]int, len(groups))
	sameSpace := func(s int) bool {
		return stored[s].versions().samePassages(v)
	}
	used := map[int]bool{}
	for g := range groups {
		match[g], partOf[g] = -1, -1
		best, bestScore := -1, 0.0
		for s := range stored {
			if used[s] {
				continue
			}
			if score := proposalOverlap(groups[g].Members, stored[s].Members, !sameSpace(s)); score >= proposalMatchOverlap && score > bestScore {
				best, bestScore = s, score
			}
		}
		if best >= 0 {
			used[best] = true
			match[g] = best
		}
	}
	for g := range groups {
		if match[g] >= 0 {
			continue
		}
		bestScore := 0.0
		for s := range stored {
			if !proposalDecided(stored[s].State) {
				continue
			}
			if score := proposalOverlap(groups[g].Members, stored[s].Members, !sameSpace(s)); score >= proposalMatchOverlap && score > bestScore {
				partOf[g], bestScore = s, score
			}
		}
		if partOf[g] >= 0 {
			continue
		}
		// The nearest centroid, not the first near enough: stored proposals
		// come in the order of their random ids.
		best, bestCos := -1, proposalMatchCentroid
		for s := range stored {
			if used[s] || !sameSpace(s) || len(stored[s].Centroid) != len(groups[g].Centroid) {
				continue
			}
			if cos := topicCosine(groups[g].Centroid, stored[s].Centroid); cos > bestCos || (cos == bestCos && best < 0) {
				best, bestCos = s, cos
			}
		}
		if best >= 0 {
			used[best] = true
			match[g] = best
		}
	}
	return match, partOf
}

// withParts adds to a group's members those of the groups that are part of
// the same decided proposal, each passage once.
func withParts(members, parts []proposalCandidate) []proposalCandidate {
	if len(parts) == 0 {
		return members
	}
	out := append([]proposalCandidate(nil), members...)
	seen := map[string]bool{}
	for _, m := range members {
		seen[m.key()] = true
	}
	for _, m := range parts {
		if !seen[m.key()] {
			seen[m.key()] = true
			out = append(out, m)
		}
	}
	return out
}

// proposalPass reclusters the rooms that need it: dirty ones at most every
// six hours, every room once a night. Proposals left by a retirement are
// recomputed first. ctx is cancelled when a recording starts, and the pass
// starts again later. One room's failure is logged and the others go on: the
// room is tried again six hours later, as a dirty room, so a room that keeps
// failing does not make every pass a nightly one.
func (t *topicsService) proposalPass(ctx context.Context) error {
	// Marks set after this moment are about changes the pass may not have
	// read: clusterRoom leaves them for the next pass.
	start := t.store.unix()
	versions, err := t.currentVersions(ctx)
	if err != nil || versions.ModelRevision == "" {
		return err
	}
	inputs, ready, err := t.store.scoringInputs(ctx, versions)
	if err != nil || !ready {
		return err
	}
	if err := t.recomputeProposals(ctx, inputs); err != nil {
		return err
	}
	rooms, nightly, err := t.roomsDue(ctx)
	if err != nil || (len(rooms) == 0 && !nightly) {
		return err
	}
	byRoom, err := t.roomMeetings(ctx, versions)
	if err != nil {
		return err
	}
	if nightly {
		rooms = rooms[:0]
		for room := range byRoom {
			rooms = append(rooms, room)
		}
		sort.Strings(rooms)
	}
	speakers, err := t.roomSpeakerTerms(ctx)
	if err != nil {
		return err
	}
	for _, room := range rooms {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := t.clusterRoom(ctx, room, byRoom[room], inputs, speakers[room], start); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.logf("proposals: room %s: %v", room, err)
			if err := t.retryRoomLater(ctx, room); err != nil {
				return err
			}
		}
	}
	if !nightly {
		return nil
	}
	// Rooms with no meeting left in the window propose nothing any more.
	set, _ := json.Marshal(rooms)
	if _, err := t.store.db.ExecContext(ctx, `UPDATE topic_proposal SET state=?,updated_at=? WHERE state=? AND room_id NOT IN (SELECT value FROM json_each(?))`,
		proposalStale, t.store.unix(), proposalOpen, string(set)); err != nil {
		return err
	}
	if err := t.pruneStaleProposals(ctx); err != nil {
		return err
	}
	return t.store.setMeta(ctx, topicMetaNightly, fmt.Sprint(t.store.unix()))
}

// pruneStaleProposals deletes the proposals that have been stale for longer
// than the 90-day window: no group of the meetings in the window continued
// them, so they are only rows every pass reads again. A stale proposal kept
// within the window can still be continued by a theme that comes back.
func (t *topicsService) pruneStaleProposals(ctx context.Context) error {
	cutoff := t.store.now().Add(-proposalWindow).Unix()
	return t.store.inTx(ctx, func(tx *sql.Tx) error {
		// Members first: the delete does not rely on the foreign-key pragma.
		if _, err := tx.ExecContext(ctx, `DELETE FROM topic_proposal_member WHERE proposal_id IN (SELECT id FROM topic_proposal WHERE state=? AND updated_at<?)`, proposalStale, cutoff); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM topic_proposal WHERE state=? AND updated_at<?`, proposalStale, cutoff)
		return err
	})
}

// markRoomDirty records that a room's meetings changed.
func (t *topicsService) markRoomDirty(ctx context.Context, opusName string) {
	if t.rt.meetingMetadata == nil {
		return
	}
	info, err := t.rt.meetingMetadata.meetingInfo(ctx, []string{opusName})
	if err != nil || info[opusName].RoomID == "" {
		return
	}
	_, _ = t.store.db.ExecContext(ctx, `INSERT INTO topic_room_dirty(room_id,dirty_at) VALUES(?,?) ON CONFLICT(room_id) DO UPDATE SET dirty_at=excluded.dirty_at`, info[opusName].RoomID, t.store.unix())
}

// markProposalRoomsDirtyTx marks every room that holds an open proposal, or
// one waiting for its recompute, dirty, inside tx. A topic created, given a
// new definition, restored or retired changes which passages the library
// covers, so an open proposal a topic now covers leaves the inbox at the
// room's next pass rather than the nightly one. Rooms holding only decided
// or stale proposals have nothing in the inbox to update and wait for the
// nightly pass. The worker embeds the definition before it reclusters; a
// pass that runs before the vector exists keeps the mark (clusterRoom).
func markProposalRoomsDirtyTx(ctx context.Context, tx *sql.Tx, now int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO topic_room_dirty(room_id,dirty_at) SELECT DISTINCT room_id,? FROM topic_proposal WHERE room_id<>'' AND state IN (?,?)
 ON CONFLICT(room_id) DO UPDATE SET dirty_at=excluded.dirty_at`, now, proposalOpen, proposalRecompute)
	return err
}

// retryRoomLater leaves a room whose pass failed dirty, and stamps it as
// tried now: roomsDue offers it again six hours from now.
func (t *topicsService) retryRoomLater(ctx context.Context, room string) error {
	now := t.store.unix()
	return t.store.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_room_dirty(room_id,dirty_at) VALUES(?,?) ON CONFLICT(room_id) DO NOTHING`, room, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO topic_meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "proposals_room:"+room, fmt.Sprint(now))
		return err
	})
}

// roomsDue lists the dirty rooms to recluster now, and says whether the
// nightly pass over every room is due.
func (t *topicsService) roomsDue(ctx context.Context) ([]string, bool, error) {
	now := t.store.unix()
	nightly, _ := t.store.meta(ctx, topicMetaNightly)
	var last int64
	fmt.Sscan(nightly, &last)
	due := now-last >= int64(proposalNightly/time.Second)
	rows, err := t.store.db.QueryContext(ctx, `SELECT d.room_id FROM topic_room_dirty d LEFT JOIN topic_meta m ON m.key='proposals_room:'||d.room_id
 WHERE COALESCE(CAST(m.value AS INTEGER),0)<=? ORDER BY d.room_id`, now-int64(proposalRoomEvery/time.Second))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			return nil, false, err
		}
		out = append(out, room)
	}
	return out, due, rows.Err()
}

// speakerTerms reads the keyed hashes of the words of the speakers' names,
// for every meeting that has some.
func (s *topicsVectorStore) speakerTerms(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT meeting_id,speaker_terms FROM passage_set WHERE speaker_terms<>'[]'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var hashes []string
		if json.Unmarshal([]byte(raw), &hashes) == nil && len(hashes) > 0 {
			out[name] = hashes
		}
	}
	return out, rows.Err()
}

// roomSpeakerTerms gathers, per room, the speaker terms of every embedded
// meeting of the room, whatever its age or model. A person who speaks in a
// room is talked about in meetings of that room they are not in, so the
// speakers of a proposal's own meetings are not enough to keep names out of
// its draft name.
func (t *topicsService) roomSpeakerTerms(ctx context.Context) (map[string]map[string]bool, error) {
	byMeeting, err := t.vectors.speakerTerms(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(byMeeting))
	for name := range byMeeting {
		names = append(names, name)
	}
	info, err := t.rt.meetingMetadata.meetingInfo(ctx, names)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	for name, m := range info {
		if m.RoomID == "" {
			continue
		}
		if out[m.RoomID] == nil {
			out[m.RoomID] = map[string]bool{}
		}
		for _, h := range byMeeting[name] {
			out[m.RoomID][h] = true
		}
	}
	return out, nil
}

// roomMeetings maps each room to its checked meetings of the last 90 days,
// embedded under the current versions.
func (t *topicsService) roomMeetings(ctx context.Context, v topicVersions) (map[string]map[string]topicMeetingInfo, error) {
	rows, err := t.store.db.QueryContext(ctx, `SELECT meeting_id FROM topic_meeting WHERE state=? AND model_revision=? AND recipe_version=? AND chunker_version=?`,
		topicStateDone, v.ModelRevision, v.RecipeVersion, v.ChunkerVersion)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	info, err := t.rt.meetingMetadata.meetingInfo(ctx, names)
	if err != nil {
		return nil, err
	}
	cutoff := t.store.now().Add(-proposalWindow)
	out := map[string]map[string]topicMeetingInfo{}
	for name, m := range info {
		if m.RoomID == "" || m.At.IsZero() || m.At.Before(cutoff) {
			continue
		}
		if out[m.RoomID] == nil {
			out[m.RoomID] = map[string]topicMeetingInfo{}
		}
		out[m.RoomID][name] = m
	}
	return out, nil
}

// clusterRoom reclusters one room and stores the outcome. speakers are the
// room's speaker terms (roomSpeakerTerms), which no draft name uses. The
// room's dirty mark is cleared only when this pass saw what the mark is
// about: it was set no later than passStart, when the pass began reading,
// and the library is still the one inputs were read from.
func (t *topicsService) clusterRoom(ctx context.Context, room string, meetings map[string]topicMeetingInfo, inputs topicScoringInputs, speakers map[string]bool, passStart int64) error {
	candidates, err := t.proposalCandidates(ctx, meetings, inputs)
	if err != nil {
		return err
	}
	groups, err := clusterProposals(ctx, candidates)
	if err != nil {
		return err
	}
	// Every stored proposal of the room takes part in matching, those waiting
	// for a recompute included.
	stored, err := loadProposals(ctx, t.store.db, `room_id=?`, room)
	if err != nil {
		return err
	}
	match, partOf := matchProposals(groups, stored, inputs.Versions)
	plans, parts := planRoomProposals(groups, stored, match, partOf, t.maxOpenProposals())
	named := map[int]namedGroup{}
	for _, p := range plans {
		g := namedGroup{group: groups[p.group], nearest: nearestTopic(groups[p.group].Centroid, inputs)}
		// A failed read ends the room's pass with nothing written: proposals
		// keep the names they have, and the room is tried again later.
		var ready bool
		if g.name, g.hints, ready, err = t.nameGroup(ctx, groups[p.group].Members, speakers, t.vectors.meeting); err != nil {
			return fmt.Errorf("naming: %w", err)
		}
		g.ok = ready && g.name != ""
		named[p.group] = g
	}
	if t.proposalBeforeWrite != nil {
		t.proposalBeforeWrite()
	}
	now := t.store.unix()
	return t.store.inTx(ctx, func(tx *sql.Tx) error {
		kept := map[int]bool{}
		for _, p := range plans {
			g := named[p.group]
			id, state, insert := newProposalID(), proposalOpen, true
			if p.stored >= 0 {
				// Re-read inside the transaction: a retirement since the
				// group was built puts the proposal into recompute, which
				// only the recompute may take it out of.
				var current string
				if err := tx.QueryRowContext(ctx, `SELECT state FROM topic_proposal WHERE id=?`, stored[p.stored].ID).Scan(&current); err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						continue
					}
					return err
				}
				kept[p.stored] = true
				if current == proposalRecompute {
					continue
				}
				id, state, insert = stored[p.stored].ID, current, false
				// A decision made while the group was being named stands.
				if p.open && !proposalDecided(current) {
					state = proposalOpen
				}
			}
			members := g.group.Members
			if p.stored >= 0 && proposalDecided(state) {
				members = withParts(members, parts[p.stored])
			}
			// A meeting retired since the group was built: its words and
			// vectors are in the name and the centroid, so the group waits
			// for the next pass.
			if live := t.liveMembers(ctx, members); len(live) != len(members) {
				continue
			}
			if err := writeProposal(ctx, tx, id, room, state, g, members, inputs.Versions, now, insert); err != nil {
				return err
			}
		}
		for s, p := range stored {
			if !kept[s] && p.State == proposalOpen {
				if _, err := tx.ExecContext(ctx, `UPDATE topic_proposal SET state=?,updated_at=? WHERE id=? AND state=?`, proposalStale, now, p.ID, proposalOpen); err != nil {
					return err
				}
			}
		}
		current, err := libraryIsScoringInputs(ctx, tx, inputs)
		if err != nil {
			return err
		}
		if current {
			if _, err := tx.ExecContext(ctx, `DELETE FROM topic_room_dirty WHERE room_id=? AND dirty_at<=?`, room, passStart); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO topic_meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "proposals_room:"+room, fmt.Sprint(now))
		return err
	})
}

// roomProposalPlan is what a recluster does with one group: continue the
// stored proposal at index stored (-1: a new proposal), and whether it is
// open after the pass.
type roomProposalPlan struct {
	group  int
	stored int
	open   bool
}

// planRoomProposals decides, from matchProposals' match and partOf, which
// groups a recluster writes. A group continuing a decided proposal keeps it
// decided. A group that is part of a decided proposal is not proposed again
// under a new id: its passages are kept on that proposal (parts, by stored
// index), beside those of the group that continues it, since the proposal is
// all that says on a later pass that they were decided. The proposal then
// draws on the meetings of both halves, and the rule that a person sees a
// proposal only when they can read every meeting it draws on applies to all
// of them: someone who cannot read a meeting of the other half no longer sees
// it among the dismissed or linked ones, and cannot restore it. That is the
// same as for a proposal that grows by a meeting they cannot read; those who
// can read it all still can. Every other group is open, up to maxOpen open
// proposals, largest themes (the first groups) first.
func planRoomProposals(groups []proposalGroup, stored []storedProposal, match, partOf []int, maxOpen int) (plans []roomProposalPlan, parts map[int][]proposalCandidate) {
	parts = map[int][]proposalCandidate{}
	opened := 0
	for g := range groups {
		s := match[g]
		if s >= 0 {
			if proposalDecided(stored[s].State) {
				plans = append(plans, roomProposalPlan{g, s, false})
				continue
			}
		} else if partOf[g] >= 0 {
			parts[partOf[g]] = append(parts[partOf[g]], groups[g].Members...)
			continue
		}
		if opened >= maxOpen {
			continue
		}
		opened++
		plans = append(plans, roomProposalPlan{g, s, true})
	}
	return plans, parts
}

// libraryIsScoringInputs says whether the active library is the one inputs
// hold: the same topics with the same definitions, each with a vector for
// the inputs' versions. A topic created, redefined, restored or retired
// since inputs were read, or one whose definition is not embedded yet, is
// not in them, so a room clustered with them has not seen it and stays
// dirty. A definition that cannot be embedded keeps the proposal rooms
// dirty, so they are reclustered every six hours rather than nightly.
func libraryIsScoringInputs(ctx context.Context, tx *sql.Tx, inputs topicScoringInputs) (bool, error) {
	want := make(map[string]string, len(inputs.Topics))
	for _, topic := range inputs.Topics {
		want[topic.TagID] = topic.DefinitionSHA
	}
	rows, err := tx.QueryContext(ctx, `SELECT tag_id,definition_sha FROM topic_library WHERE status='active'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	n := 0
	same := true
	for rows.Next() {
		var id, sha string
		if err := rows.Scan(&id, &sha); err != nil {
			return false, err
		}
		n++
		if got, ok := want[id]; !ok || got != sha {
			same = false
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return same && n == len(want), nil
}

type namedGroup struct {
	group proposalGroup
	name  string
	hints []string
	// ok: the group has a draft name.
	ok      bool
	nearest string
}

// liveMembers drops members of meetings retired meanwhile.
func (t *topicsService) liveMembers(ctx context.Context, members []proposalCandidate) []proposalCandidate {
	var out []proposalCandidate
	for _, m := range members {
		if errors.Is(t.store.notRetired(ctx, m.Opus), errMeetingRetired) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func newProposalID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "tp_" + hex.EncodeToString(b[:])
}

// writeProposal stores a group as a proposal. A group that could not be
// named yet keeps no name, so it is not served until it has one.
func writeProposal(ctx context.Context, tx *sql.Tx, id, room, state string, g namedGroup, members []proposalCandidate, v topicVersions, now int64, insert bool) error {
	group := proposalGroup{Members: members, Centroid: g.group.Centroid}
	flags, _ := json.Marshal(map[string]bool{"edges": group.edges()})
	hints, _ := json.Marshal(g.hints)
	var name, hintsJSON any
	if g.ok {
		name, hintsJSON = g.name, string(hints)
	}
	var nearest any
	if g.nearest != "" {
		nearest = g.nearest
	}
	if insert {
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,nearest_tag_id,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, room, state, encodeTopicVector(group.Centroid), v.ModelRevision, v.RecipeVersion, v.ChunkerVersion,
			name, hintsJSON, string(flags), nearest, len(group.meetings()), group.days(), len(members), now, now); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE topic_proposal SET state=?,centroid=?,model_revision=?,recipe_version=?,chunker_version=?,draft_name=?,hints_json=?,flags_json=?,nearest_tag_id=?,
 meeting_count=?,day_count=?,passage_count=?,updated_at=? WHERE id=?`, state, encodeTopicVector(group.Centroid), v.ModelRevision, v.RecipeVersion, v.ChunkerVersion,
			name, hintsJSON, string(flags), nearest, len(group.meetings()), group.days(), len(members), now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM topic_proposal_member WHERE proposal_id=?`, id); err != nil {
			return err
		}
	}
	for _, m := range members {
		sim := topicCosine(m.Vector, group.Centroid)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO topic_proposal_member(proposal_id,meeting_id,start_ms,end_ms,sim) VALUES(?,?,?,?,?)`, id, m.Opus, m.StartMS, m.EndMS, sim); err != nil {
			return err
		}
	}
	return nil
}

// nearestTopic is the active topic whose definition is at least 0.78 from a
// centroid, as a hint; "" when none is.
func nearestTopic(centroid []float32, inputs topicScoringInputs) string {
	best, bestCos := "", proposalNearestCosine
	for _, topic := range inputs.Topics {
		if cos := topicCosine(centroid, topic.Vector); cos >= bestCos {
			best, bestCos = topic.TagID, cos
		}
	}
	return best
}

// nameGroup drafts a name from the text of the member meetings only, leaving
// out the words of the names of their speakers and of the room's other
// speakers (roomSpeakers). Only names as their labels spell them are known:
// a person who never speaks in the room, or a name the recognizer spelled
// another way, is a word like any other. A naming document is one stored
// passage of a member meeting (its search text in that time range), so the
// common-word cut works over passages as the design says, not over short
// utterances. ready is false while search or the vectors file does not hold
// a member: naming waits rather than name from part of the evidence. With
// ready true, a name of "" says that no word stands out. An error is a read
// that failed; the caller logs it. load reads a meeting's stored passages.
func (t *topicsService) nameGroup(ctx context.Context, members []proposalCandidate, roomSpeakers map[string]bool, load func(context.Context, string) (topicPassageSet, bool, error)) (name string, hints []string, ready bool, err error) {
	search := t.rt.searchStore
	if search == nil {
		return "", nil, false, nil
	}
	key, err := t.store.speakerKey(ctx)
	if err != nil {
		return "", nil, false, fmt.Errorf("speaker key: %w", err)
	}
	byMeeting := map[string]map[int64]bool{}
	for _, m := range members {
		if byMeeting[m.Opus] == nil {
			byMeeting[m.Opus] = map[int64]bool{}
		}
		byMeeting[m.Opus][m.StartMS] = true
	}
	var texts []topicNameText
	names := map[string]bool{}
	for h := range roomSpeakers {
		names[h] = true
	}
	ids := map[string]bool{}
	meetingsSorted := make([]string, 0, len(byMeeting))
	for opus := range byMeeting {
		meetingsSorted = append(meetingsSorted, opus)
	}
	sort.Strings(meetingsSorted)
	for _, opus := range meetingsSorted {
		set, ok, err := load(ctx, opus)
		if err != nil {
			return "", nil, false, err
		}
		if !ok {
			return "", nil, false, nil
		}
		for _, h := range set.SpeakerTermHashes {
			names[h] = true
		}
		segments, err := search.SegmentsInRange(ctx, opus, math.MinInt64, math.MaxInt64, 0)
		if err != nil {
			return "", nil, false, err
		}
		if len(segments) == 0 {
			return "", nil, false, nil
		}
		for _, sg := range segments {
			for _, term := range topicTerms(sg.SpeakerID) {
				ids[term] = true
			}
		}
		for _, p := range set.Passages {
			var b strings.Builder
			for _, sg := range segments {
				if sg.EndMS > p.StartMS && sg.StartMS < p.EndMS {
					b.WriteString(sg.Text)
					b.WriteString(" ")
				}
			}
			texts = append(texts, topicNameText{Meeting: opus, Text: b.String(), InGroup: byMeeting[opus][p.StartMS]})
		}
	}
	isName := speakerTermExcluder(key, names)
	name, hints = draftTopicName(texts, func(term string) bool { return ids[term] || isName(term) })
	return name, hints, true, nil
}

// meetingSets reads each meeting's stored passages once, for the work on one
// proposal: a meeting's vectors are large, and a proposal has many passages
// of the same meeting.
type meetingSets struct {
	vectors *topicsVectorStore
	loaded  map[string]loadedMeetingSet
}

type loadedMeetingSet struct {
	set topicPassageSet
	ok  bool
}

func (m *meetingSets) get(ctx context.Context, opus string) (topicPassageSet, bool, error) {
	if l, done := m.loaded[opus]; done {
		return l.set, l.ok, nil
	}
	set, ok, err := m.vectors.meeting(ctx, opus)
	if err != nil {
		return set, false, err
	}
	if m.loaded == nil {
		m.loaded = map[string]loadedMeetingSet{}
	}
	m.loaded[opus] = loadedMeetingSet{set, ok}
	return set, ok, nil
}

// recomputeProposals rebuilds proposals a retirement left in recompute, from
// live members only and only from vectors of the current model, recipe and
// chunker. A member whose passages moved (a rerun, a new chunker) is mapped
// to the passage of its meeting it overlaps by half or more, and dropped when
// none does; a member whose meeting has no vectors any more is dropped. While
// a member still waits to be embedded under the current versions, or search
// does not hold its text yet, the proposal stays in recompute, and so stays
// hidden: it is tried again every ten minutes, and as soon as a meeting of
// its room is embedded. A proposal whose rebuild fails (a read error) is
// logged and waits the same way. A decided proposal (approved, linked, dismissed) and
// a stale one keep their state; an open one that no longer recurs turns
// stale; one with no member left is deleted. A proposal whose text gives no
// name is written without one, as a pass writes it.
func (t *topicsService) recomputeProposals(ctx context.Context, inputs topicScoringInputs) error {
	stored, err := loadProposals(ctx, t.store.db, `state=?`, proposalRecompute)
	if err != nil {
		return err
	}
	waited := map[string]int64{}
	for _, p := range stored {
		if at, ok := t.recomputeWaited[p.ID]; ok {
			waited[p.ID] = at
		}
	}
	t.recomputeWaited = waited
	var speakers map[string]map[string]bool
	for _, p := range stored {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now := t.store.unix()
		if at, ok := waited[p.ID]; ok && now-at < int64(proposalRecomputeEvery/time.Second) {
			// Nothing a recompute reads changed, unless a meeting of the room
			// was embedded since: that marks the room dirty.
			var dirty int64
			if err := t.store.db.QueryRowContext(ctx, `SELECT dirty_at FROM topic_room_dirty WHERE room_id=?`, p.RoomID).Scan(&dirty); err != nil || dirty < at {
				continue
			}
		}
		done, err := t.recomputeProposal(ctx, p, inputs, &speakers)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// A read that fails (an unreadable vector, say) may fail on every
			// pass: the proposal waits as one that cannot be rebuilt yet, and
			// the other proposals and the room pass go on.
			t.logf("proposals: recompute %s: %v", p.ID, err)
			waited[p.ID] = now
			continue
		}
		if done {
			delete(waited, p.ID)
		} else {
			waited[p.ID] = now
		}
	}
	return nil
}

// recomputeProposal rebuilds one proposal. done is false when it has to wait
// in recompute. speakers holds the rooms' speaker terms, read when the first
// proposal needs them.
func (t *topicsService) recomputeProposal(ctx context.Context, p storedProposal, inputs topicScoringInputs, speakers *map[string]map[string]bool) (done bool, err error) {
	v := inputs.Versions
	members := t.liveMembers(ctx, p.Members)
	info, err := t.rt.meetingMetadata.meetingInfo(ctx, memberNames(members))
	if err != nil {
		return false, err
	}
	sets := &meetingSets{vectors: t.vectors}
	durations := map[string]int64{}
	var full []proposalCandidate
	var vectors [][]float32
	seen := map[string]bool{}
	for _, m := range members {
		set, ok, err := sets.get(ctx, m.Opus)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		if !set.versions().samePassages(v) {
			return false, nil
		}
		duration, ok := durations[m.Opus]
		if !ok {
			for _, q := range set.Passages {
				duration = max(duration, q.EndMS)
			}
			durations[m.Opus] = duration
		}
		for _, passage := range set.Passages {
			shorter := min(m.EndMS-m.StartMS, passage.EndMS-passage.StartMS)
			overlap := min(m.EndMS, passage.EndMS) - max(m.StartMS, passage.StartMS)
			if passage.StartMS != m.StartMS && (shorter <= 0 || float64(overlap) < proposalSamePassage*float64(shorter)) {
				continue
			}
			key := fmt.Sprintf("%s\x00%d", m.Opus, passage.StartMS)
			if seen[key] {
				break
			}
			seen[key] = true
			full = append(full, proposalCandidate{Opus: m.Opus, At: info[m.Opus].At, StartMS: passage.StartMS, EndMS: passage.EndMS, Duration: duration, Vector: passage.Vector})
			vectors = append(vectors, passage.Vector)
			break
		}
	}
	now := t.store.unix()
	if len(full) == 0 {
		_, err := t.store.db.ExecContext(ctx, `DELETE FROM topic_proposal WHERE id=? AND state=?`, p.ID, proposalRecompute)
		return true, err
	}
	group := proposalGroup{Members: full, Centroid: normalizedSum(vectors)}
	if *speakers == nil {
		if *speakers, err = t.roomSpeakerTerms(ctx); err != nil {
			return false, err
		}
	}
	name, hints, ready, err := t.nameGroup(ctx, full, (*speakers)[p.RoomID], sets.get)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// The proposal stays hidden, in recompute, and the others go on.
		t.logf("proposals: recompute %s: naming: %v", p.ID, err)
		return false, nil
	}
	if !ready {
		return false, nil
	}
	state := p.Prior
	switch state {
	case proposalApproved, proposalLinked, proposalDismissed, proposalStale:
	default:
		state = proposalOpen
		if !group.recurs() {
			state = proposalStale
		}
	}
	g := namedGroup{group: group, name: name, hints: hints, ok: name != "", nearest: nearestTopic(group.Centroid, inputs)}
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM topic_proposal WHERE id=?`, p.ID).Scan(&current); err != nil || current != proposalRecompute {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if live := t.liveMembers(ctx, full); len(live) != len(full) {
			// Another retirement meanwhile: the next pass recomputes again.
			return nil
		}
		return writeProposal(ctx, tx, p.ID, "", state, g, full, v, now, false)
	})
	return err == nil, err
}

func memberNames(members []proposalCandidate) []string {
	var out []string
	for _, m := range members {
		out = append(out, m.Opus)
	}
	return uniqueNames(out)
}
