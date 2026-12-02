package operator

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"cassini-annotations/startertopics"
)

func dirtyProposalRooms(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT room_id FROM topic_room_dirty ORDER BY room_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			t.Fatal(err)
		}
		out = append(out, room)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func seedProposalInRoom(t *testing.T, db *sql.DB, id, room, state string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,?,?,x'00','m','r1','natural-1','plans / quarter','["plans"]','{}',3,3,3,1,1)`, id, room, state); err != nil {
		t.Fatal(err)
	}
}

// Only a room with something in the inbox, or a proposal waiting to be
// rebuilt, is reclustered early when the library changes. Rooms that hold
// only decided or stale proposals wait for the nightly pass.
func TestALibraryChangeMarksOnlyRoomsWithAnOpenProposal(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	for room, state := range map[string]string{"r-open": proposalOpen, "r-recompute": proposalRecompute, "r-dismissed": proposalDismissed, "r-stale": proposalStale, "r-approved": proposalApproved} {
		seedProposalInRoom(t, db, "tp_"+room, room, state)
	}
	decodeTopic(t, topicCall(h, "POST", "/library", "alice", createTopicBody("c1", "Roadmap", "What we plan to build.")))
	if got, want := dirtyProposalRooms(t, db), []string{"r-open", "r-recompute"}; !slices.Equal(got, want) {
		t.Fatalf("dirty rooms %v, want %v", got, want)
	}
}

// A Tag manager merge retires the source topic: the proposal rooms are
// reclustered at their next pass, as for a retirement in the topic editor.
func TestATagManagerMergeOfATopicMarksTheProposalRoomsDirty(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	seedProposalInRoom(t, db, "tp_r1", "r1", proposalOpen)
	seedProposalInRoom(t, db, "tp_r2", "r2", proposalOpen)
	topic := decodeTopic(t, topicCall(h, "POST", "/library", "alice", createTopicBody("c1", "Roadmap", "What we plan to build.")))
	if _, err := db.Exec(`DELETE FROM topic_room_dirty`); err != nil {
		t.Fatal(err)
	}
	if err := topics.libraryFollowMerge(context.Background(), topic.TagID, "tag_plain", "plain", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM topic_library WHERE tag_id=?`, topic.TagID).Scan(&status); err != nil || status != topicStatusRetired {
		t.Fatalf("source after the merge: %q %v", status, err)
	}
	if got := dirtyProposalRooms(t, db); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("after a merge, dirty rooms %v", got)
	}
}

// A release that rewords a starter changes what it covers, as an edit of the
// definition does.
func TestARewordedStarterMarksTheProposalRoomsDirty(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	db := s.store.db
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var key, earlier string
	for _, starter := range startertopics.Catalog {
		if len(starter.Earlier) > 0 {
			key, earlier = starter.Key, starter.Earlier[0]
			break
		}
	}
	if key == "" {
		t.Skip("the catalogue rewords no starter")
	}
	if _, err := db.Exec(`UPDATE topic_library SET definition=?,definition_sha=?,status='active' WHERE origin=?`, earlier, topicDefinitionSHA(earlier), starterOrigin+key); err != nil {
		t.Fatal(err)
	}
	seedProposalInRoom(t, db, "tp_r1", "r1", proposalOpen)
	if _, err := db.Exec(`DELETE FROM topic_room_dirty`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return rewordStarters(ctx, tx, s.store.unix()) }); err != nil {
		t.Fatal(err)
	}
	if got := dirtyProposalRooms(t, db); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("after a reword, dirty rooms %v", got)
	}
}

// A topic created while a room is being clustered is not in the inputs the
// pass read, so the room stays dirty for the next pass.
func TestALibraryChangeDuringAPassKeepsTheRoomDirty(t *testing.T) {
	s, v, _ := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	t.Cleanup(func() { proposalBeforeWrite = nil })
	proposalBeforeWrite = func() {
		if err := s.store.inTx(ctx, func(tx *sql.Tx) error {
			return insertLibraryTopic(ctx, tx, "alice", s.store.unix(), libraryInsert{TagID: "tag_garage", Label: "garage", Definition: "Parking at the garage.", Origin: "manual"})
		}); err != nil {
			t.Error(err)
		}
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	meetings, _ := s.roomMeetings(ctx, v)
	if err := s.clusterRoom(ctx, "room-a", meetings["room-a"], inputs, nil, s.store.unix()); err != nil {
		t.Fatal(err)
	}
	if got := dirtyProposalRooms(t, s.store.db); !slices.Equal(got, []string{"room-a"}) {
		t.Fatalf("a topic created during the pass: dirty rooms %v", got)
	}
}

// A topic whose definition has no vector yet is left out of the inputs: the
// room keeps its mark until a pass that sees the topic.
func TestARoomStaysDirtyUntilTheNewTopicIsEmbedded(t *testing.T) {
	s, v, _ := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error {
		return insertLibraryTopic(ctx, tx, "alice", s.store.unix(), libraryInsert{TagID: "tag_garage", Label: "garage", Definition: "Parking at the garage.", Origin: "manual"})
	}); err != nil {
		t.Fatal(err)
	}
	cluster := func() {
		t.Helper()
		inputs, _, _ := s.store.scoringInputs(ctx, v)
		meetings, _ := s.roomMeetings(ctx, v)
		if err := s.clusterRoom(ctx, "room-a", meetings["room-a"], inputs, nil, s.store.unix()); err != nil {
			t.Fatal(err)
		}
	}
	cluster()
	if got := dirtyProposalRooms(t, s.store.db); !slices.Equal(got, []string{"room-a"}) {
		t.Fatalf("before the definition is embedded: dirty rooms %v", got)
	}
	embedTopicTestControls(t, s)
	cluster()
	if got := dirtyProposalRooms(t, s.store.db); len(got) != 0 {
		t.Fatalf("after a pass that saw the topic: dirty rooms %v", got)
	}
}
