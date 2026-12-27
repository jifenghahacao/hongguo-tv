package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultDirectoryChainValid(t *testing.T) {
	list, err := validateDirectoryEndpoints(defaultDirectoryEndpoints())
	if err != nil || len(list) != 7 || list[0].ID != "multi_video_detail_preload" || list[1].ID != "multi_video_detail" || list[6].Parser != "items" {
		t.Fatalf("default chain invalid: %+v err=%v", list, err)
	}
	body := directoryEndpointBody(list[0], "12345")
	if asString(body["series_id"]) != "12345" || asString(body["dr_scene"]) != "preload" {
		t.Fatalf("placeholder substitution failed: %+v", body)
	}
	if _, ok := body["biz_param"].(map[string]any); !ok {
		t.Fatal("nested biz_param lost")
	}
	query := directoryEndpointQuery(list[6], "12345")
	if query["book_id"] != "12345" || query["need_version"] != "true" {
		t.Fatalf("query substitution failed: %+v", query)
	}
}

func TestValidateDirectoryEndpointsRejectsBadConfigs(t *testing.T) {
	enabled := true
	disabled := false
	for _, tc := range []struct {
		name string
		list []directoryEndpoint
	}{
		{"empty", nil},
		{"scheme-path", []directoryEndpoint{{ID: "x", Host: "api", Method: "GET", Path: "https://evil.example/dir", Parser: "app"}}},
		{"unknown-host", []directoryEndpoint{{ID: "x", Host: "web", Method: "GET", Path: "/dir", Parser: "app"}}},
		{"unknown-parser", []directoryEndpoint{{ID: "x", Host: "api", Method: "GET", Path: "/dir", Parser: "magic"}}},
		{"duplicate-id", []directoryEndpoint{{ID: "x", Host: "api", Method: "GET", Path: "/a", Parser: "app"}, {ID: "x", Host: "api", Method: "GET", Path: "/b", Parser: "app"}}},
		{"all-disabled", []directoryEndpoint{{ID: "x", Host: "api", Method: "GET", Path: "/a", Parser: "app", Enabled: &disabled}, {ID: "y", Host: "api", Method: "GET", Path: "/b", Parser: "app", Enabled: &disabled}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateDirectoryEndpoints(tc.list); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	list, err := validateDirectoryEndpoints([]directoryEndpoint{
		{ID: "off", Host: "api", Method: "GET", Path: "/a", Parser: "app", Enabled: &disabled, Order: 1},
		{ID: "on", Host: "api", Method: "GET", Path: "/b", Parser: "app", Enabled: &enabled, Order: 2},
	})
	if err != nil || len(list) != 1 || list[0].ID != "on" {
		t.Fatalf("enabled filter failed: %+v err=%v", list, err)
	}
}

func TestProtocolServiceRemoteOverrideAndCache(t *testing.T) {
	document := `{"schema":1,"directory":[{"id":"remote","host":"api","method":"GET","path":"/remote/dir","parser":"items","query":{"book_id":"{{series_id}}"}}]}`
	var hits int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/protocol.json" {
			t.Errorf("unexpected manifest path %s", r.URL.Path)
		}
		io.WriteString(w, document)
	}))
	defer s.Close()
	dir := t.TempDir()
	service := newProtocolService(dir, s.Client())
	service.mirrors = []string{s.URL + "/protocol.json"}
	list := service.endpointsFor(context.Background())
	if len(list) != 1 || list[0].ID != "remote" || list[0].Query["book_id"] != "{{series_id}}" {
		t.Fatalf("remote override failed: %+v", list)
	}
	if hits != 1 {
		t.Fatalf("expected one fetch, got %d", hits)
	}
	service.endpointsFor(context.Background())
	if hits != 1 {
		t.Fatal("TTL cache refetched too early")
	}
	cached, err := os.ReadFile(filepath.Join(dir, protocolCacheName))
	if err != nil || string(cached) != document {
		t.Fatalf("disk cache not persisted: %q err=%v", cached, err)
	}
	// A restart must reuse the last known good remote configuration.
	restarted := newProtocolService(dir, s.Client())
	restarted.mirrors = nil
	list = restarted.endpointsFor(context.Background())
	if len(list) != 1 || list[0].ID != "remote" {
		t.Fatalf("disk cache reload failed: %+v", list)
	}
}

func TestProtocolServiceKeepsDefaultsOnBadManifest(t *testing.T) {
	for _, body := range []string{`{"schema":2,"directory":[]}`, `not json`, `{"schema":1,"directory":[{"id":"x","host":"web","method":"GET","path":"/a","parser":"app"}]}`} {
		var attempts int
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts++
			io.WriteString(w, body)
		}))
		service := newProtocolService(t.TempDir(), s.Client())
		service.mirrors = []string{s.URL}
		list := service.endpointsFor(context.Background())
		s.Close()
		if len(list) != 7 || list[0].ID != "multi_video_detail_preload" {
			t.Fatalf("bad manifest replaced defaults: %q -> %+v", body, list)
		}
		if attempts == 0 {
			t.Fatal("manifest never fetched")
		}
	}
}

func TestProtocolJSONRepoFileMatchesDefaults(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "protocol.json"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := parseProtocolDocument(raw)
	if err != nil {
		t.Fatalf("repo protocol.json invalid: %v", err)
	}
	defaults := defaultDirectoryEndpoints()
	if len(list) != len(defaults) {
		t.Fatalf("protocol.json has %d endpoints, defaults have %d", len(list), len(defaults))
	}
	for i := range list {
		if list[i].ID != defaults[i].ID || list[i].Path != defaults[i].Path || list[i].Parser != defaults[i].Parser || list[i].Host != defaults[i].Host {
			t.Fatalf("protocol.json endpoint %d drifted from defaults", i)
		}
	}
	// Body templates must round-trip through JSON unchanged.
	for i := range list {
		a, _ := json.Marshal(directoryEndpointBody(list[i], "S"))
		b, _ := json.Marshal(directoryEndpointBody(defaults[i], "S"))
		if string(a) != string(b) {
			t.Fatalf("protocol.json body differs from default for %s", list[i].ID)
		}
	}
}
