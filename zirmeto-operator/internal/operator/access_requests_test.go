package operator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// accessFixture is an archive where alice can read JOB1 (content a) only.
// JOB2 (content b) was imported by bob; JOB3 (content c) is a Talk
// recording carol started; JOB4 (content d) has no one to ask. Its Nextcloud
// records the notifications it is asked to send.
type accessFixture struct {
	s    *importService
	mu   sync.Mutex
	sent []map[string]any
	off  bool
}

func newAccessFixture(t *testing.T) *accessFixture {
	t.Helper()
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	f := &accessFixture{s: importHandlerService(t)}
	store := f.s.rt.store
	ctx := context.Background()
	for id, c := range map[string]byte{"JOB1": 'a', "JOB2": 'b', "JOB3": 'c', "JOB4": 'd'} {
		if err := store.recordMeetingContent(ctx, id, contentID(c)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateImportJobs(ctx, []ImportJob{queueTestJob("JOB2", "bob")}); err != nil {
		t.Fatal(err)
	}
	seedJobRow(t, store.db, seededJobRow{ID: "JOB3", Stage: "publish", State: "done", CreatedAt: "2026-12-01T10:00:00.000000000Z"})
	if err := store.SetJobTalkBinding(ctx, "JOB3", `{"backend_url":"https://nc.test","room_token":"tok-1","owner":"carol"}`); err != nil {
		t.Fatal(err)
	}
	upstream := searchUpstream{catalog: searchTestCatalog, visible: []string{"JOB1"}}.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != appAPINotificationPath {
			upstream(w, r)
			return
		}
		auth, _ := base64.StdEncoding.DecodeString(r.Header.Get("AUTHORIZATION-APP-API"))
		user, _, _ := strings.Cut(string(auth), ":")
		var body struct {
			Params struct {
				SubjectParams map[string]any `json:"subject_params"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.off {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ocs":{"meta":{"message":"The notifications app is not enabled"}}}`))
			return
		}
		body.Params.SubjectParams["to"] = user
		f.sent = append(f.sent, body.Params.SubjectParams)
		_, _ = w.Write([]byte(`{"ocs":{"meta":{"statuscode":200},"data":{}}}`))
	}))
	t.Cleanup(srv.Close)
	registerTestCatalog(t, srv.URL, searchTestCatalog)
	f.s.exapp, f.s.client = searchTestConfig(srv.URL), srv.Client()
	f.s.rt.cfg.TalkBackendURL = "https://cloud.example"
	return f
}

func (f *accessFixture) ask(t *testing.T, caller, content string) (int, string) {
	t.Helper()
	w := importDo(t, f.s, http.MethodPost, importsURLPath+"/ask-access", caller, `{"contentId":"`+content+`"}`)
	var got struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	return w.Code, got.State
}

func (f *accessFixture) notifications() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sent...)
}

// Asking for a meeting someone else imported, or recorded, notifies them,
// with a link to the meeting; the requester's answer names nothing.
func TestAskingForAccessNotifiesTheOwner(t *testing.T) {
	f := newAccessFixture(t)
	for _, tc := range []struct {
		content byte
		owner   string
		meeting string
	}{{'b', "bob", "JOB2"}, {'c', "carol", "JOB3"}} {
		code, state := f.ask(t, "alice", contentID(tc.content))
		if code != http.StatusOK || state != accessAsked {
			t.Fatalf("%s: %d %q; want 200 asked", tc.meeting, code, state)
		}
		sent := f.notifications()
		got := sent[len(sent)-1]
		if got["to"] != tc.owner || got["rich_subject"] != "{user} asked for access to {meeting}" ||
			!strings.Contains(got["link"].(string), "meeting="+tc.meeting) || got["rich_message"] == "" {
			t.Fatalf("%s: notification = %+v", tc.meeting, got)
		}
		params := got["rich_subject_params"].(map[string]any)
		if params["user"].(map[string]any)["id"] != "alice" {
			t.Fatalf("%s: the notification does not name the requester: %+v", tc.meeting, params)
		}
	}
	if n := len(f.notifications()); n != 2 {
		t.Fatalf("%d notifications; want 2", n)
	}
}

// Every other answer sends nothing: a meeting the requester can read, one no
// meeting holds, one with no one to ask, the requester's own.
func TestAccessRequestsThatSendNothing(t *testing.T) {
	f := newAccessFixture(t)
	for _, tc := range []struct {
		caller  string
		content string
		code    int
		state   string
	}{
		{"alice", contentID('a'), http.StatusOK, accessVisible},
		{"alice", contentID('e'), http.StatusOK, accessGone},
		{"alice", contentID('d'), http.StatusOK, accessNoOne},
		{"bob", contentID('b'), http.StatusOK, accessNoOne},
		{"alice", "JOB2", http.StatusBadRequest, ""},
	} {
		if code, state := f.ask(t, tc.caller, tc.content); code != tc.code || state != tc.state {
			t.Fatalf("%s asking for %s: %d %q; want %d %q", tc.caller, tc.content, code, state, tc.code, tc.state)
		}
	}
	if sent := f.notifications(); len(sent) != 0 {
		t.Fatalf("sent %+v", sent)
	}
	if w := importDo(t, f.s, http.MethodGet, importsURLPath+"/ask-access", "alice", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET -> %d", w.Code)
	}
	if w := importDo(t, f.s, http.MethodPost, importsURLPath+"/ask-access", "", `{"contentId":"`+contentID('b')+`"}`); w.Code == http.StatusOK {
		t.Fatal("an anonymous caller was answered")
	}
}

// One person asks one owner once a week, and at most ten owners a day.
func TestAccessRequestsAreLimited(t *testing.T) {
	f := newAccessFixture(t)
	if _, state := f.ask(t, "alice", contentID('b')); state != accessAsked {
		t.Fatalf("first request: %q", state)
	}
	if code, state := f.ask(t, "alice", contentID('b')); code != http.StatusOK || state != accessAlreadyAsked {
		t.Fatalf("second request: %d %q; want already asked", code, state)
	}
	ctx := context.Background()
	if err := f.s.rt.store.recordAccessRequest(ctx, "alice", "JOB2", time.Now().Add(-accessRequestCooldown-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, state := f.ask(t, "alice", contentID('b')); state != accessAsked {
		t.Fatalf("a request after the cooldown: %q", state)
	}
	for i := 0; i < accessRequestDailyLimit; i++ {
		if err := f.s.rt.store.recordAccessRequest(ctx, "alice", "OTHER"+string(rune('A'+i)), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if code, state := f.ask(t, "alice", contentID('c')); code != http.StatusOK || state != accessLimited {
		t.Fatalf("over the daily limit: %d %q", code, state)
	}
	if n := len(f.notifications()); n != 2 {
		t.Fatalf("%d notifications; want 2", n)
	}
}

// With the Notifications app off nothing can be sent: the requester is told,
// and may ask again once it is on.
func TestAccessRequestWithNotificationsOff(t *testing.T) {
	f := newAccessFixture(t)
	f.mu.Lock()
	f.off = true
	f.mu.Unlock()
	if code, state := f.ask(t, "alice", contentID('b')); code != http.StatusOK || state != accessUnavailable {
		t.Fatalf("%d %q; want 200 unavailable", code, state)
	}
	f.mu.Lock()
	f.off = false
	f.mu.Unlock()
	if _, state := f.ask(t, "alice", contentID('b')); state != accessAsked {
		t.Fatalf("after the app is back: %q", state)
	}
}

// Retiring a meeting forgets the requests for it.
func TestRetiringAMeetingForgetsItsAccessRequests(t *testing.T) {
	f := newAccessFixture(t)
	ctx := context.Background()
	store := f.s.rt.store
	if err := store.recordAccessRequest(ctx, "alice", "JOB2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.forgetMeetingContent(ctx, "JOB2"); err != nil {
		t.Fatal(err)
	}
	if _, asked, err := store.accessRequestedAt(ctx, "alice", "JOB2"); err != nil || asked {
		t.Fatalf("request kept after retirement: asked=%v err=%v", asked, err)
	}
}
