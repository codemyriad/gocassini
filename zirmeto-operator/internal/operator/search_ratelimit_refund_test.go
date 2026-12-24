package operator

import (
	"testing"
	"time"
)

// A refund gives back the token an admitted call took, and never more than the
// burst.
func TestARefundGivesBackOneTokenUpToTheBurst(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &searchRateLimiter{buckets: map[string]*searchBucket{}, now: func() time.Time { return now }, burst: 1, refill: time.Hour}
	if ok, _ := l.allow("alice"); !ok {
		t.Fatal("the first call is admitted")
	}
	if ok, _ := l.allow("alice"); ok {
		t.Fatal("a burst of one is spent")
	}
	l.refund(" alice ")
	if ok, _ := l.allow("alice"); !ok {
		t.Fatal("the refunded token was not given back")
	}
	l.refund("alice")
	l.refund("alice")
	if got := l.buckets["alice"].tokens; got != 1 {
		t.Fatalf("refunds filled the bucket to %d, past a burst of 1", got)
	}
	l.refund("")
	l.refund("nobody")
	if _, ok := l.buckets["nobody"]; ok {
		t.Fatal("a refund made a bucket")
	}
	var none *searchRateLimiter
	none.refund("alice")
}
