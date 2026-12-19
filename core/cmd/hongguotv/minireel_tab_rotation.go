package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// A burned anonymous identity makes video_tab answer HTTP 200 with an empty
// body for every episode, and the production sequence reused that identity
// forever: once the upstream flagged it, every later drama failed until the
// app was restarted. Rotation registers a fresh device and only adopts it after
// the same episode resolves, so a working identity is never replaced by a
// broken one.
const (
	miniReelTabRotationCandidates = 2
	miniReelTabRotationCooldown   = 10 * time.Minute
)

var errMiniReelTabRotationCooling = errors.New("playback identity rotation is cooling down")

var miniReelTabRotationGate = struct {
	sync.Mutex
	until time.Time
	now   func() time.Time
}{now: time.Now}

func miniReelTabRotationAllowed() bool {
	miniReelTabRotationGate.Lock()
	defer miniReelTabRotationGate.Unlock()
	return !miniReelTabRotationGate.now().Before(miniReelTabRotationGate.until)
}

func miniReelTabRotationTrip() {
	miniReelTabRotationGate.Lock()
	defer miniReelTabRotationGate.Unlock()
	miniReelTabRotationGate.until = miniReelTabRotationGate.now().Add(miniReelTabRotationCooldown)
}

// Only a confirmed empty response rotates: transport errors, throttling and
// parsed-but-unusable models mean the identity is not the problem, and burning
// registrations on them would make an outage worse.
func miniReelRotateTabIdentity(ctx context.Context, identity *miniReelPlaybackDeviceCache, vid, endpoint, codecMode string, client *http.Client) ([]miniReelOption, error) {
	if identity == nil || endpoint == "" {
		return nil, errMiniReelTabRotationCooling
	}
	if !miniReelTabRotationAllowed() {
		return nil, errMiniReelTabRotationCooling
	}
	var lastErr error
	for i := 0; i < miniReelTabRotationCandidates; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidate, err := identity.register()
		if err != nil {
			lastErr = err
			continue
		}
		options, err := miniReelVideoTabOptionsWithClient(ctx, vid, endpoint, candidate, codecMode, client)
		if err == nil && len(options) > 0 {
			identity.adopt(candidate)
			log.Printf("[minireel] video_tab identity rotated after confirmed empty responses")
			return options, nil
		}
		lastErr = err
		if !miniReelConfirmedEmptyResponse(err) {
			return nil, err
		}
	}
	// Every candidate failed the same way: this is not an identity problem
	// (blocked network or a protocol change), so stop registering for a while.
	miniReelTabRotationTrip()
	if lastErr == nil {
		lastErr = errMiniReelVideoModelEmpty
	}
	return nil, lastErr
}
