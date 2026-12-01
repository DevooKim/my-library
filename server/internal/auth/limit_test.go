package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestLimiterKeepsClientTrackingBounded(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now })
	if d := l.blocked("not-a-failure"); d != 0 || len(l.clients) != 0 {
		t.Fatal("checking an untracked client must not allocate")
	}
	for i := range limitGlobal {
		l.fail(strconv.Itoa(i))
	}
	if d := l.blocked("blocked"); d <= 0 || len(l.clients) != limitGlobal {
		t.Fatal("global limit must reject without tracking new clients")
	}
	if d := l.fail("in flight"); d <= 0 || len(l.clients) != limitGlobal {
		t.Fatal("in-flight failure after the global limit must not add an entry")
	}

	now = now.Add(limitWindow)
	for i := range limitMaxClients {
		l.clients[strconv.Itoa(i)] = &failures{start: now}
	}
	if d := l.fail("overflow"); d <= 0 || len(l.clients) != limitMaxClients {
		t.Fatal("client tracking must be capped even if all entries are unexpired")
	}
	now = now.Add(limitWindow)
	if d := l.fail("after expiry"); d != 0 || len(l.clients) != 1 {
		t.Fatal("expired entries should be removed when capacity is needed")
	}
}
