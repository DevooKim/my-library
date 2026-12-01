package auth

import (
	"sync"
	"time"
)

const (
	limitWindow     = 15 * time.Minute
	limitPerClient  = 5
	limitGlobal     = 50
	limitMaxClients = 4096
)

type failures struct {
	count int
	start time.Time
}

// limiter counts failed logins per client address and globally in fixed windows.
type limiter struct {
	now     func() time.Time
	mu      sync.Mutex
	global  failures
	clients map[string]*failures
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, clients: map[string]*failures{}}
}

func (l *limiter) entry(key string, now time.Time) *failures {
	f := l.clients[key]
	if f == nil || now.Sub(f.start) >= limitWindow {
		if f == nil && len(l.clients) >= limitMaxClients {
			l.prune(now)
			if len(l.clients) >= limitMaxClients {
				return nil
			}
		}
		f = &failures{start: now}
		l.clients[key] = f
	}
	return f
}

func (l *limiter) prune(now time.Time) {
	for k, f := range l.clients {
		if now.Sub(f.start) >= limitWindow {
			delete(l.clients, k)
		}
	}
}

func wait(f *failures, max int, now time.Time) time.Duration {
	if f == nil || f.count < max {
		return 0
	}
	if d := f.start.Add(limitWindow).Sub(now); d > 0 {
		return d
	}
	return 0
}

// blocked reports how long the client must wait before trying again.
func (l *limiter) blocked(client string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	return max(wait(&l.global, limitGlobal, now), wait(l.clients[client], limitPerClient, now))
}

// fail records a failure and returns the wait if this failure hit a limit.
func (l *limiter) fail(client string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if d := wait(&l.global, limitGlobal, now); d > 0 {
		return d
	}
	if l.global.start.IsZero() || now.Sub(l.global.start) >= limitWindow {
		l.global = failures{start: now}
	}
	l.global.count++
	c := l.entry(client, now)
	if c == nil {
		return limitWindow
	}
	c.count++
	return max(wait(&l.global, limitGlobal, now), wait(c, limitPerClient, now))
}

func (l *limiter) succeed(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.clients, client)
}
