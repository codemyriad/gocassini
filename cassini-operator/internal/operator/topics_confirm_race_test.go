package operator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// waitForLockWaiters waits until key's mutation lock is held or awaited by n
// callers.
func waitForLockWaiters(t *testing.T, key string, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		annotationMutationLocks.mu.Lock()
		refs := 0
		if lock := annotationMutationLocks.locks[key]; lock != nil {
			refs = lock.refs
		}
		annotationMutationLocks.mu.Unlock()
		if refs >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d callers never reached the mutation lock", n)
}

// Two tries of one confirm that read the topic with different colours both
// pass the replay check before either writes. The second to write finds the
// first's annotation receipt under another hash; it answers the first
// confirm, which stands, rather than a request collision.
func TestTwoTriesOfAConfirmAcrossAColourChangeAnswerTheFirst(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	key := s.rt.annotationReads().path
	release, err := annotationMutationLocks.acquire(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"requestId":"c1","decision":"confirm"}`
	answers := make(chan *httptest.ResponseRecorder, 2)
	try := func() { answers <- reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", body) }
	go try()
	waitForLockWaiters(t, key, 2)
	mustExec(t, topics.store.db, `UPDATE topic_library SET color='red' WHERE tag_id='tag_release'`)
	go try()
	waitForLockWaiters(t, key, 3)
	release()
	first, second := <-answers, <-answers
	for _, rec := range []*httptest.ResponseRecorder{first, second} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"verdict":"confirmed"`) {
			t.Fatalf("a try: %d %s", rec.Code, rec.Body)
		}
	}
	if strings.Contains(first.Body.String(), `"replayed":true`) == strings.Contains(second.Body.String(), `"replayed":true`) {
		t.Fatalf("one try writes, the other replays it:\n%s\n%s", first.Body, second.Body)
	}
	var verdicts int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_verdict WHERE tag_id='tag_release'`), &verdicts)
	if verdicts != 1 {
		t.Fatalf("%d verdicts", verdicts)
	}
}
