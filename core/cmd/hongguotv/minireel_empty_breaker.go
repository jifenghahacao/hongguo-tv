package main

import (
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// A rejected anonymous identity is answered with HTTP 200 and an empty body.
// Repeating that POST group for every episode only burns seconds and rotates
// identities, so a confirmed run of empty responses opens a short circuit and
// the resolver moves straight to the next provider. video_tab is never
// guarded: it is the only channel that currently answers anonymous requests.
const (
	miniReelEmptyBreakerThreshold = 3
	miniReelEmptyBreakerCooldown  = 10 * time.Minute
)

var errMiniReelEmptyBreakerOpen = errors.New("playback provider cooling down after repeated empty responses")

type miniReelEmptyBreaker struct {
	mu      sync.Mutex
	now     func() time.Time
	empties map[miniReelProvider]int
	open    map[miniReelProvider]time.Time
}

func newMiniReelEmptyBreaker() *miniReelEmptyBreaker {
	return &miniReelEmptyBreaker{now: time.Now, empties: make(map[miniReelProvider]int), open: make(map[miniReelProvider]time.Time)}
}

var miniReelProductionEmptyBreaker = newMiniReelEmptyBreaker()

// Only an HTTP 200 with a zero-length body proves the channel rejects this
// identity. Transport errors, throttling and parsed-but-unusable models stay
// outside the breaker so a flaky network never disables a working route.
func miniReelConfirmedEmptyResponse(err error) bool {
	if err == nil || !errors.Is(err, errMiniReelVideoModelEmpty) {
		return false
	}
	d := playbackPreparationDetails(err)
	return d.HTTPStatus != nil && *d.HTTPStatus == http.StatusOK
}

func (b *miniReelEmptyBreaker) allow(provider miniReelProvider) bool {
	if b == nil || provider == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	until, opened := b.open[provider]
	return !opened || !b.now().Before(until)
}

func (b *miniReelEmptyBreaker) record(provider miniReelProvider, confirmedEmpty, success bool) {
	if b == nil || provider == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if success {
		delete(b.open, provider)
		delete(b.empties, provider)
		return
	}
	if !confirmedEmpty {
		return
	}
	b.empties[provider]++
	if b.empties[provider] < miniReelEmptyBreakerThreshold {
		return
	}
	b.open[provider] = b.now().Add(miniReelEmptyBreakerCooldown)
	log.Printf("[minireel] %s channel cooling down for %s after %d confirmed empty responses", provider, miniReelEmptyBreakerCooldown, b.empties[provider])
}
