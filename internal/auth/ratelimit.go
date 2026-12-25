package auth

import (
	"strings"
	"sync"
	"time"
)

const (
	maxAttemptsPerWindow = 10
	rateWindow           = 5 * time.Minute
	maxRateBuckets       = 2048
)

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string][]time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{buckets: map[string][]time.Time{}}
}

// reserve counts a sign-in attempt for ip and email, if it is within the
// limit, and reports whether it is. The check and the count are one step
// under one lock, and the attempt is counted before its password is
// checked, so attempts sent at once are limited like attempts sent in a
// row. An attempt over the limit is not counted; retryAfter
// is then how long until the oldest attempt in the window expires. An
// attempt that turns out not to be a wrong guess is given back with
// release.
func (l *rateLimiter) reserve(now time.Time, ip, email string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-rateWindow)
	var wait time.Duration
	for _, k := range keysFor(ip, email) {
		kept := prune(l.buckets[k], cutoff)
		if len(kept) == 0 {
			delete(l.buckets, k)
			continue
		}
		l.buckets[k] = kept
		if len(kept) >= maxAttemptsPerWindow {
			w := kept[0].Add(rateWindow).Sub(now)
			if w > wait {
				wait = w
			}
		}
	}
	if wait > 0 {
		return false, max(wait, time.Second)
	}
	l.makeRoom(now)
	for _, k := range keysFor(ip, email) {
		l.buckets[k] = append(l.buckets[k], now)
	}
	return true, 0
}

// release gives back an attempt reserve counted at now for ip and email:
// it signed in, or failed for a reason that is not a wrong guess. A bucket
// emptied or evicted since has nothing to give back.
func (l *rateLimiter) release(now time.Time, ip, email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keysFor(ip, email) {
		times := l.buckets[k]
		for i := len(times) - 1; i >= 0; i-- {
			if times[i].Equal(now) {
				times = append(times[:i], times[i+1:]...)
				break
			}
		}
		if len(times) == 0 {
			delete(l.buckets, k)
		} else {
			l.buckets[k] = times
		}
	}
}

// makeRoom keeps the number of buckets bounded before reserve adds to
// them. l.mu must be held.
func (l *rateLimiter) makeRoom(now time.Time) {
	if len(l.buckets) < maxRateBuckets {
		return
	}
	cutoff := now.Add(-rateWindow)
	for k, times := range l.buckets {
		kept := prune(times, cutoff)
		if len(kept) == 0 {
			delete(l.buckets, k)
		} else {
			l.buckets[k] = kept
		}
	}
	// Evict email buckets before ip buckets so flooding distinct emails
	// cannot clear the caller's own per-IP limit.
	if len(l.buckets) >= maxRateBuckets {
		for k := range l.buckets {
			if strings.HasPrefix(k, "email:") {
				delete(l.buckets, k)
				if len(l.buckets) < maxRateBuckets-128 {
					break
				}
			}
		}
	}
	if len(l.buckets) >= maxRateBuckets {
		for k := range l.buckets {
			delete(l.buckets, k)
			if len(l.buckets) < maxRateBuckets-128 {
				break
			}
		}
	}
}

// clearEmail resets the per-email counter after a successful login.
func (l *rateLimiter) clearEmail(email string) {
	if email == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, "email:"+email)
}

func keysFor(ip, email string) []string {
	var keys []string
	if ip != "" {
		keys = append(keys, "ip:"+ip)
	}
	if email != "" {
		keys = append(keys, "email:"+email)
	}
	return keys
}

func prune(times []time.Time, cutoff time.Time) []time.Time {
	if len(times) == 0 {
		return nil
	}
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}
