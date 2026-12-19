package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func resetMiniReelTabRotationGate() {
	miniReelTabRotationGate.Lock()
	miniReelTabRotationGate.until = time.Time{}
	miniReelTabRotationGate.now = time.Now
	miniReelTabRotationGate.Unlock()
}

// The production failure this fixes: once the upstream flags the anonymous
// identity, video_tab answers HTTP 200 with an empty body for every episode and
// nothing ever replaced that identity.
func TestMiniReelTabIdentityRotationRecoversBurnedIdentity(t *testing.T) {
	resetMiniReelTabRotationGate()
	var mu sync.Mutex
	seen := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("device_id")
		mu.Lock()
		seen = append(seen, id)
		mu.Unlock()
		if id != "fresh" {
			return // burned identity: HTTP 200 with an empty body
		}
		io.WriteString(w, strings.Replace(miniReelRecoveryModel, `"data":`, `"data":{"video_model_data":`, 1)+"}")
	}))
	defer server.Close()
	registrations := 0
	identity := newMiniReelPlaybackDeviceCache(func() (miniReelDevice, error) {
		registrations++
		return miniReelRecoveryDevice("fresh"), nil
	})
	identity.adopt(miniReelRecoveryDevice("burned"))
	sources := miniReelPlaybackSources{tabEndpoint: server.URL + "/tab", tabIdentity: identity, memory: newMiniReelSourceMemory(), breaker: newMiniReelEmptyBreaker()}
	options, err := miniReelNativeOptionsWithSources(context.Background(), "123", "default", "1004", sources)
	if err != nil || len(options) != 1 {
		t.Fatalf("rotation did not recover playback: options=%d error=%v", len(options), err)
	}
	if registrations != 1 {
		t.Fatalf("expected exactly one fresh identity, got %d", registrations)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "burned" || seen[1] != "fresh" {
		t.Fatalf("unexpected identity sequence: %v", seen)
	}
	// The working identity must be published for the next episodes.
	if device, err := identity.get(context.Background()); err != nil || device.deviceID != "fresh" {
		t.Fatalf("fresh identity was not adopted: %v %v", device.deviceID, err)
	}
}

func TestMiniReelTabRotationCooldownStopsRegistrationStorm(t *testing.T) {
	resetMiniReelTabRotationGate()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		return // every identity is refused: blocked network, not a burned device
	}))
	defer server.Close()
	registrations := 0
	identity := newMiniReelPlaybackDeviceCache(func() (miniReelDevice, error) {
		registrations++
		return miniReelRecoveryDevice("fresh"), nil
	})
	identity.adopt(miniReelRecoveryDevice("burned"))
	sources := miniReelPlaybackSources{tabEndpoint: server.URL + "/tab", tabIdentity: identity, memory: newMiniReelSourceMemory(), breaker: newMiniReelEmptyBreaker()}
	if _, err := miniReelNativeOptionsWithSources(context.Background(), "123", "default", "1004", sources); err == nil {
		t.Fatal("empty upstream unexpectedly resolved")
	}
	if registrations != miniReelTabRotationCandidates {
		t.Fatalf("first episode must try every candidate: %d", registrations)
	}
	if _, err := miniReelNativeOptionsWithSources(context.Background(), "123", "default", "1004", sources); err == nil {
		t.Fatal("empty upstream unexpectedly resolved")
	}
	if registrations != miniReelTabRotationCandidates {
		t.Fatalf("cooldown did not stop the registration storm: %d", registrations)
	}
	resetMiniReelTabRotationGate()
}

func TestMiniReelTabRotationSkipsNonEmptyFailures(t *testing.T) {
	resetMiniReelTabRotationGate()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	registrations := 0
	identity := newMiniReelPlaybackDeviceCache(func() (miniReelDevice, error) {
		registrations++
		return miniReelRecoveryDevice("fresh"), nil
	})
	identity.adopt(miniReelRecoveryDevice("burned"))
	sources := miniReelPlaybackSources{tabEndpoint: server.URL + "/tab", tabIdentity: identity, memory: newMiniReelSourceMemory(), breaker: newMiniReelEmptyBreaker()}
	if _, err := miniReelNativeOptionsWithSources(context.Background(), "123", "default", "1004", sources); err == nil {
		t.Fatal("failing upstream unexpectedly resolved")
	}
	if registrations != 0 {
		t.Fatalf("transport failure must not rotate identities: %d", registrations)
	}
	resetMiniReelTabRotationGate()
}
