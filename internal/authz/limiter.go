package authz

import (
	"sync"
	"time"
)

// Login limiter tuning: per client IP per window.
const (
	loginMaxFails = 20
	loginWindow   = 15 * time.Minute
)

type loginFail struct {
	count int
	start time.Time
}

// LoginLimiter throttles password guesses per client IP.
type LoginLimiter struct {
	mu    sync.Mutex
	fails map[string]loginFail
}

// NewLoginLimiter builds the limiter.
func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{fails: map[string]loginFail{}}
}

// Allow reports whether the IP may attempt a login now.
func (l *LoginLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if f, ok := l.fails[ip]; ok && now.Sub(f.start) < loginWindow && f.count >= loginMaxFails {
		return false
	}
	return true
}

// Fail records a failed attempt for the IP.
func (l *LoginLimiter) Fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	f, ok := l.fails[ip]
	if !ok || now.Sub(f.start) >= loginWindow {
		l.fails[ip] = loginFail{count: 1, start: now}
		return
	}
	f.count++
	l.fails[ip] = f
}
