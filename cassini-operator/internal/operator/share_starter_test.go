package operator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The option to stop always sharing with the person who started a recording
// (#505, first proposed in #504): frozen on the recording when it starts.

// starterFixture is an attendee-mode recording started by alice, with the
// starter option as given (nil: a recording from before the option).
func starterFixture(t *testing.T, shareWithStarter *bool, audience []sharePrincipal, refuse ...string) *directPublishFixture {
	t.Helper()
	f := newDirectPublishFixture(t, audience, refuse...)
	ctx := context.Background()
	if _, err := f.rt.store.db.Exec(`UPDATE jobs SET audience_mode = 'attendees' WHERE id = ?`, directPublishJob); err != nil {
		t.Fatal(err)
	}
	binding := &talkRoomState{BackendURL: "https://talk.example", RoomToken: "room1", Owner: "alice", ShareWithStarter: shareWithStarter}
	raw, err := encodeTalkBinding(binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.rt.store.SetJobTalkBinding(ctx, directPublishJob, raw); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestTheStarterCanBeLeftOutOfARecordingsAudience(t *testing.T) {
	f := starterFixture(t, boolPtr(false), []sharePrincipal{{Type: "user", ID: "olga"}})
	if err := f.deliver(); err != nil {
		t.Fatal(err)
	}
	if f.shared("0/alice") || !f.shared("0/olga") {
		t.Fatalf("shares: %v", f.posted)
	}
	// The run counts who it was shared with: olga alone.
	job, err := f.rt.store.GetJob(context.Background(), directPublishJob)
	if err != nil || capturedAudienceCount(job) != 1 {
		t.Fatalf("audience count %d %v", capturedAudienceCount(job), err)
	}
}

// Everyone else held back by Nextcloud's limit on new shares: the starter is
// tried too, and waits with them rather than the recording reaching nobody.
func TestTheStarterIsTriedWhenTheShareLimitHoldsEveryoneElse(t *testing.T) {
	f := starterFixture(t, boolPtr(false), []sharePrincipal{{Type: "user", ID: "olga"}})
	f.allow = 0
	if err := f.deliver(); err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 2 || f.posted[1] != "alice" {
		t.Fatalf("asked for: %v", f.posted)
	}
}

func TestTheStarterIsSharedWithByDefaultAndOnOlderRecordings(t *testing.T) {
	for name, option := range map[string]*bool{"on": boolPtr(true), "older recording": nil} {
		f := starterFixture(t, option, []sharePrincipal{{Type: "user", ID: "olga"}})
		if err := f.deliver(); err != nil {
			t.Fatal(err)
		}
		if !f.shared("0/alice") || !f.shared("0/olga") {
			t.Fatalf("%s: shares %v", name, f.posted)
		}
	}
}

// A starter who was in the call is in the audience like anyone else.
func TestAStarterInTheCallStillReceivesTheRecording(t *testing.T) {
	f := starterFixture(t, boolPtr(false), []sharePrincipal{{Type: "user", ID: "olga"}, {Type: "user", ID: "alice"}})
	if err := f.deliver(); err != nil {
		t.Fatal(err)
	}
	if !f.shared("0/alice") || !f.shared("0/olga") {
		t.Fatalf("shares: %v", f.posted)
	}
}

// Nobody else to give it to: the starter receives it, so a recording is
// never left with nobody.
func TestTheStarterIsTheFallbackForARecordingWithNobodyElse(t *testing.T) {
	f := starterFixture(t, boolPtr(false), nil)
	if err := f.deliver(); err != nil {
		t.Fatal(err)
	}
	if !f.shared("0/alice") || len(f.posted) != 1 {
		t.Fatalf("shares: %v", f.posted)
	}
	// Everyone else refused: the same.
	g := starterFixture(t, boolPtr(false), []sharePrincipal{{Type: "user", ID: "olga"}}, "olga")
	if err := g.deliver(); err != nil {
		t.Fatal(err)
	}
	if !g.shared("0/alice") {
		t.Fatalf("shares: %v", g.posted)
	}
}

// With the starter left out, the first of the others is not taken for the
// starter: a group first is shared like any group, and a refused attendee
// is skipped and named rather than stopping the publish.
func TestWithoutTheStarterNoAttendeeIsTakenForThem(t *testing.T) {
	f := starterFixture(t, boolPtr(false), []sharePrincipal{{Type: "group", ID: "design"}, {Type: "user", ID: "olga"}}, "olga")
	if err := f.deliver(); err != nil {
		t.Fatal(err)
	}
	if !f.shared("1/design") || f.shared("0/alice") {
		t.Fatalf("shares: %v", f.posted)
	}
	outcome, err := f.rt.store.JobShareOutcome(context.Background(), directPublishJob)
	if err != nil || outcome == nil || len(outcome.Skipped) != 1 || outcome.Skipped[0].ID != "olga" {
		t.Fatalf("outcome: %+v %v", outcome, err)
	}
}

func TestTheStarterOptionIsFrozenOnTheBinding(t *testing.T) {
	raw, err := encodeTalkBinding(&talkRoomState{BackendURL: "https://talk.example", RoomToken: "room1", Owner: "alice", ShareWithStarter: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeTalkBinding(raw)
	if err != nil || state.ShareWithStarter == nil || *state.ShareWithStarter {
		t.Fatalf("decoded %+v %v", state.ShareWithStarter, err)
	}
	binding, ok := talkRecordingBindingFrom(state)
	if !ok || binding.ShareWithStarter == nil || *binding.ShareWithStarter {
		t.Fatalf("binding %+v", binding)
	}
}

// The setting: absent is on, an explicit false survives unrelated saves.
func TestPutSettingsAcceptsShareWithStarter(t *testing.T) {
	rt := newSettingsTestRuntime(t)
	if !rt.currentSettings().SharesWithStarter() {
		t.Fatal("off by default")
	}
	put := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	put(`{"share_with_starter":false}`)
	saved, err := LoadOrInitSettings(rt.settingsPath)
	if err != nil || saved.SharesWithStarter() {
		t.Fatalf("saved: %v %v", saved.ShareWithStarter, err)
	}
	put(`{"quality":"fast"}`)
	if rt.currentSettings().SharesWithStarter() {
		t.Fatal("an unrelated save turned it back on")
	}
	put(`{"share_with_starter":true}`)
	if !rt.currentSettings().SharesWithStarter() {
		t.Fatal("not turned back on")
	}
}
