package security

import (
	"net"
	"sync"
	"time"
)

type VisibilityMode string

const (
	VisibilityEveryone    VisibilityMode = "everyone"
	VisibilityTrustedOnly VisibilityMode = "trusted_only"
	VisibilityHidden      VisibilityMode = "hidden"
)

// InboundLimiter enforces concurrent connection caps and per-IP rate limiting.
type InboundLimiter struct {
	mu           sync.Mutex
	maxTotal     int
	maxPerIP     int
	totalActive  int
	perIPActive  map[string]int
	rejectCounts map[string]rejectState
	nowFn        func() time.Time
}

type rejectState struct {
	count      int
	blockedTil time.Time
}

func NewInboundLimiter(maxTotal, maxPerIP int) *InboundLimiter {
	if maxTotal <= 0 {
		maxTotal = 16
	}
	if maxPerIP <= 0 {
		maxPerIP = 4
	}
	return &InboundLimiter{
		maxTotal:     maxTotal,
		maxPerIP:     maxPerIP,
		perIPActive:  make(map[string]int),
		rejectCounts: make(map[string]rejectState),
		nowFn:        time.Now,
	}
}

func (l *InboundLimiter) Acquire(remoteAddr net.Addr) (release func(), ok bool) {
	ip := extractIP(remoteAddr)
	now := l.nowFn()

	l.mu.Lock()
	defer l.mu.Unlock()

	if st, blocked := l.rejectCounts[ip]; blocked && now.Before(st.blockedTil) {
		return nil, false
	}
	if l.totalActive >= l.maxTotal || l.perIPActive[ip] >= l.maxPerIP {
		return nil, false
	}
	l.totalActive++
	l.perIPActive[ip]++

	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.totalActive--
			l.perIPActive[ip]--
			if l.perIPActive[ip] <= 0 {
				delete(l.perIPActive, ip)
			}
		})
	}, true
}

func (l *InboundLimiter) RecordRejection(remoteAddr net.Addr) {
	ip := extractIP(remoteAddr)
	now := l.nowFn()
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.rejectCounts[ip]
	st.count++
	if st.count >= 5 {
		shift := st.count - 5
		if shift > 5 {
			shift = 5
		}
		st.blockedTil = now.Add(time.Duration(2<<shift) * time.Second)
	}
	l.rejectCounts[ip] = st
}

func (l *InboundLimiter) ClearRejections(remoteAddr net.Addr) {
	ip := extractIP(remoteAddr)
	l.mu.Lock()
	delete(l.rejectCounts, ip)
	l.mu.Unlock()
}

func extractIP(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}
