package server

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	adminAuthMaxFailures = 5
	adminAuthBaseBackoff = 2 * time.Second
	adminAuthMaxBackoff  = 5 * time.Minute
	adminAuthStateTTL    = 30 * time.Minute
	adminAuthMaxEntries  = 4096
)

type adminAuthState struct {
	failures     int
	blockedUntil time.Time
	lastSeen     time.Time
}

// adminAuthLimiter tracks failed admin authentications per source IP. Every
// source, including loopback, is subject to the same budget so a local process
// cannot brute-force the console password either. A successful authentication
// clears the entry.
type adminAuthLimiter struct {
	mu      sync.Mutex
	entries map[string]*adminAuthState
	now     func() time.Time
}

func (l *adminAuthLimiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func adminAuthBackoff(failures int) time.Duration {
	backoff := adminAuthBaseBackoff
	for i := adminAuthMaxFailures; i < failures && backoff < adminAuthMaxBackoff; i++ {
		backoff *= 2
	}
	if backoff > adminAuthMaxBackoff {
		backoff = adminAuthMaxBackoff
	}
	return backoff
}

// blocked reports whether key is currently serving a cooldown.
func (l *adminAuthLimiter) blocked(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.entries[key]
	if st == nil {
		return 0, false
	}
	now := l.clock()
	if now.Before(st.blockedUntil) {
		return st.blockedUntil.Sub(now), true
	}
	return 0, false
}

// fail records one failed authentication and arms exponential backoff once
// the consecutive failure budget is exhausted.
func (l *adminAuthLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if l.entries == nil {
		l.entries = make(map[string]*adminAuthState)
	}
	st := l.entries[key]
	if st == nil || now.Sub(st.lastSeen) > adminAuthStateTTL {
		st = &adminAuthState{}
		l.entries[key] = st
	}
	st.failures++
	st.lastSeen = now
	if st.failures >= adminAuthMaxFailures {
		st.blockedUntil = now.Add(adminAuthBackoff(st.failures))
	}
	if len(l.entries) > adminAuthMaxEntries {
		l.pruneLocked(now)
	}
}

func (l *adminAuthLimiter) succeed(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *adminAuthLimiter) pruneLocked(now time.Time) {
	for key, st := range l.entries {
		if now.After(st.blockedUntil) && now.Sub(st.lastSeen) > adminAuthStateTTL {
			delete(l.entries, key)
		}
	}
	for len(l.entries) > adminAuthMaxEntries {
		var oldestKey string
		var oldest time.Time
		for key, st := range l.entries {
			if oldestKey == "" || st.lastSeen.Before(oldest) {
				oldestKey, oldest = key, st.lastSeen
			}
		}
		delete(l.entries, oldestKey)
	}
}

func adminClientIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return "unknown"
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

func retryAfterSeconds(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}
