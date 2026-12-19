package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestMiniReelEmptyBreakerThresholdCooldownAndReset(t *testing.T) {
	b := newMiniReelEmptyBreaker()
	now := time.Now()
	b.now = func() time.Time { return now }
	for i := 1; i < miniReelEmptyBreakerThreshold; i++ {
		b.record(miniReelLegacyProvider, true, false)
		if !b.allow(miniReelLegacyProvider) {
			t.Fatalf("opened after %d confirmed empties", i)
		}
	}
	// Unrelated failures and successes of other channels never trip this one.
	b.record(miniReelLegacyProvider, false, false)
	b.record(miniReelSingleProvider, true, false)
	if !b.allow(miniReelLegacyProvider) {
		t.Fatal("non-empty failure opened the circuit")
	}
	b.record(miniReelLegacyProvider, true, false)
	if b.allow(miniReelLegacyProvider) {
		t.Fatal("circuit stayed closed after the confirmed run")
	}
	if !b.allow(miniReelTabProvider) || !b.allow(miniReelSingleProvider) {
		t.Fatal("one channel's circuit leaked into another")
	}
	b.record(miniReelLegacyProvider, false, true)
	if !b.allow(miniReelLegacyProvider) {
		t.Fatal("success did not close the circuit")
	}
	for i := 0; i < miniReelEmptyBreakerThreshold; i++ {
		b.record(miniReelLegacyProvider, true, false)
	}
	if b.allow(miniReelLegacyProvider) {
		t.Fatal("reopened circuit missing")
	}
	now = now.Add(miniReelEmptyBreakerCooldown + time.Second)
	if !b.allow(miniReelLegacyProvider) {
		t.Fatal("cooldown never released the channel")
	}
	b.record(miniReelLegacyProvider, true, false)
	if b.allow(miniReelLegacyProvider) {
		t.Fatal("failed probe after cooldown did not reopen the circuit")
	}
}

// The measured production waste: every failed episode re-ran the legacy POST
// group (four HTTP 200 empty responses) and rotated identities again.
func TestMiniReelSequenceSkipsCoolingChannels(t *testing.T) {
	resetMiniReelTabRotationGate()
	var mu sync.Mutex
	calls := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.URL.Path]++
		mu.Unlock()
		// HTTP 200 with a zero-length body: the rejection this circuit guards.
	}))
	defer server.Close()
	breaker := newMiniReelEmptyBreaker()
	now := time.Now()
	breaker.now = func() time.Time { return now }
	sources := miniReelPlaybackSources{
		tabEndpoint:     server.URL + "/tab",
		tabIdentity:     newMiniReelPlaybackDeviceCache(func() (miniReelDevice, error) { return miniReelRecoveryDevice("tab"), nil }),
		legacyEndpoints: []string{server.URL + "/legacy"},
		register:        func(context.Context) (miniReelDevice, error) { return miniReelRecoveryDevice("legacy"), nil },
		singleEndpoint:  server.URL + "/single",
		registerSingle:  func(context.Context) (miniReelDevice, error) { return miniReelRecoveryDevice("single"), nil },
		memory:          newMiniReelSourceMemory(),
		breaker:         breaker,
	}
	run := func() map[string]int {
		mu.Lock()
		calls = map[string]int{}
		mu.Unlock()
		if _, err := miniReelNativeOptionsWithSources(context.Background(), "123", "default", "1004", sources); err == nil {
			t.Fatal("empty upstream unexpectedly resolved")
		}
		mu.Lock()
		defer mu.Unlock()
		snapshot := map[string]int{}
		for path, count := range calls {
			snapshot[path] = count
		}
		return snapshot
	}
	first := run()
	if first["/tab"] == 0 || first["/legacy"] == 0 || first["/single"] == 0 {
		t.Fatalf("first episode must probe every channel: %v", first)
	}
	second := run()
	if second["/tab"] == 0 {
		t.Fatalf("video_tab must always be attempted: %v", second)
	}
	if second["/legacy"] != 0 || second["/single"] != 0 {
		t.Fatalf("cooling channels were retried: %v", second)
	}
	now = now.Add(miniReelEmptyBreakerCooldown + time.Second)
	third := run()
	if third["/legacy"] == 0 || third["/single"] == 0 {
		t.Fatalf("channels never came back after the cooldown: %v", third)
	}
	resetMiniReelTabRotationGate()
}

func TestMiniReelCachedPlayResidentRejectsDeadProxyPath(t *testing.T) {
	token := miniReelToken("123", "456")
	path := "/minireel-proxy/media/" + token + ".mp4"
	if miniReelMediaPathResident(path) {
		t.Fatal("unknown token reported resident")
	}
	if !miniReelMediaPathResident("https://cdn.example/video.mp4") {
		t.Fatal("external path must stay usable")
	}
	if miniReelCachedPlayResident([]byte(`{"path":"` + path + `"}`)) {
		t.Fatal("dead cached entry accepted")
	}
	ready := make(chan struct{})
	close(ready)
	miniReelState.Lock()
	miniReelState.jobs[token] = &miniReelMediaJob{Ready: ready, Accessed: time.Now()}
	miniReelState.Unlock()
	defer func() {
		miniReelState.Lock()
		delete(miniReelState.jobs, token)
		miniReelState.Unlock()
	}()
	if !miniReelMediaPathResident(path) || !miniReelCachedPlayResident([]byte(`{"path":"` + path + `"}`)) {
		t.Fatal("resident job rejected")
	}
	if miniReelCachedPlayResident([]byte(`not json`)) {
		t.Fatal("corrupt entry accepted")
	}
}
