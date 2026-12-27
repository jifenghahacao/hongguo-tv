package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The series directory chain is remotely reconfigurable so a Hongguo API
// change can be answered with a commit to protocol.json instead of a new APK
// release. The manifest ships next to update.json in the distribution repo and
// is fetched through the same mainland-reachable mirrors.
const (
	protocolRawOrigin  = "https://raw.githubusercontent.com/jifenghahacao/hongguo-tv/main/protocol.json"
	protocolMaxPayload = 64 << 10
	protocolCacheTTL   = 30 * time.Minute
	protocolCacheName  = "protocol.json"
)

var protocolMirrors = []string{
	"https://gh-proxy.com/" + protocolRawOrigin,
	"https://ghfast.top/" + protocolRawOrigin,
	protocolRawOrigin,
}

// directoryEndpoint is one candidate for fetching the complete episode
// directory. Host selects the base URL ("passport" = c.passportBase,
// "api" = c.apiBase). Body/Query values may contain the {{series_id}}
// placeholder. Parser chooses the response shape validator.
type directoryEndpoint struct {
	ID      string            `json:"id"`
	Host    string            `json:"host"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Body    map[string]any    `json:"body,omitempty"`
	Query   map[string]string `json:"query,omitempty"`
	Parser  string            `json:"parser"`
	Enabled *bool             `json:"enabled,omitempty"`
	Order   int               `json:"order,omitempty"`
}

func directoryEndpointEnabled(ep directoryEndpoint) bool {
	return ep.Enabled == nil || *ep.Enabled
}

func defaultDirectoryEndpoints() []directoryEndpoint {
	preloadBody := map[string]any{
		"dr_scene": "preload", "series_id": "{{series_id}}",
		"biz_param": map[string]any{"detail_page_version": 0, "disable_digg_stat": false, "disable_video_relate_book": false, "need_all_video_definition": false, "need_mp4_align": false, "source": 7, "use_os_player": false, "use_server_dns": false},
	}
	playerBody := map[string]any{
		"dr_scene": "player", "series_id": "{{series_id}}",
		"biz_param": map[string]any{"detail_page_version": 0, "disable_digg_stat": false, "disable_video_relate_book": false, "need_all_video_definition": false, "need_mp4_align": false, "source": 7, "use_os_player": false, "use_server_dns": false},
	}
	singleBody := map[string]any{
		"series_id": "{{series_id}}",
		"biz_param": map[string]any{"caller_scene": "single_col", "detail_page_version": 0, "from_video_id": "", "need_all_video_definition": false, "need_mp4_align": false, "source": 4, "video_id_type": 1},
	}
	return []directoryEndpoint{
		{ID: "multi_video_detail_preload", Host: "passport", Method: http.MethodPost, Path: seriesDetailPreloadPath, Body: preloadBody, Parser: "app"},
		{ID: "multi_video_detail", Host: "passport", Method: http.MethodPost, Path: "/novel/player/multi_video_detail/v1", Body: preloadBody, Parser: "app"},
		{ID: "multi_video_detail_api", Host: "api", Method: http.MethodPost, Path: "/novel/player/multi_video_detail/v1", Body: preloadBody, Parser: "app"},
		{ID: "multi_video_detail_player", Host: "passport", Method: http.MethodPost, Path: seriesDetailPlayerPath, Body: playerBody, Parser: "app"},
		{ID: "video_detail", Host: "passport", Method: http.MethodPost, Path: "/novel/player/video_detail/v1", Body: singleBody, Parser: "vidlist"},
		{ID: "video_detail_signed", Host: "passport", Method: http.MethodPost, Path: seriesDetailSinglePath, Body: singleBody, Parser: "vidlist"},
		{ID: "all_items", Host: "api", Method: http.MethodGet, Path: "/reading/bookapi/directory/all_items/v/", Query: map[string]string{"book_id": "{{series_id}}", "need_version": "true"}, Parser: "items"},
	}
}

var directoryPathRE = regexp.MustCompile(`^/[A-Za-z0-9._/~%-]{1,200}$`)

func validateDirectoryEndpoints(list []directoryEndpoint) ([]directoryEndpoint, error) {
	if len(list) == 0 || len(list) > 16 {
		return nil, fmt.Errorf("目录端点数量无效")
	}
	seen := map[string]bool{}
	for i := range list {
		ep := &list[i]
		ep.ID = strings.TrimSpace(ep.ID)
		ep.Host = strings.ToLower(strings.TrimSpace(ep.Host))
		ep.Method = strings.ToUpper(strings.TrimSpace(ep.Method))
		ep.Path = strings.TrimSpace(ep.Path)
		ep.Parser = strings.ToLower(strings.TrimSpace(ep.Parser))
		if ep.ID == "" || seen[ep.ID] || !directoryPathRE.MatchString(ep.Path) {
			return nil, fmt.Errorf("目录端点 %d 的 id 或 path 无效", i)
		}
		seen[ep.ID] = true
		if ep.Host != "passport" && ep.Host != "api" {
			return nil, fmt.Errorf("目录端点 %s 的 host 无效", ep.ID)
		}
		if ep.Method != http.MethodGet && ep.Method != http.MethodPost {
			return nil, fmt.Errorf("目录端点 %s 的 method 无效", ep.ID)
		}
		if ep.Method == http.MethodGet && len(ep.Body) > 0 {
			return nil, fmt.Errorf("目录端点 %s 的 GET 请求不允许 body", ep.ID)
		}
		if directoryParserFor(ep.Parser) == nil {
			return nil, fmt.Errorf("目录端点 %s 的 parser 无效", ep.ID)
		}
		for _, value := range ep.Query {
			if strings.ContainsAny(value, "\r\n") {
				return nil, fmt.Errorf("目录端点 %s 的 query 无效", ep.ID)
			}
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Order < list[j].Order })
	enabled := make([]directoryEndpoint, 0, len(list))
	for _, ep := range list {
		if directoryEndpointEnabled(ep) {
			enabled = append(enabled, ep)
		}
	}
	if len(enabled) == 0 {
		return nil, fmt.Errorf("目录端点全部被禁用")
	}
	return enabled, nil
}

type protocolDocument struct {
	Schema    int                 `json:"schema"`
	Directory []directoryEndpoint `json:"directory"`
}

type protocolService struct {
	mu        sync.Mutex
	client    *http.Client
	mirrors   []string
	cacheFile string
	endpoints []directoryEndpoint
	fetchedAt time.Time
}

func newProtocolService(dataDir string, client *http.Client) *protocolService {
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	s := &protocolService{client: client, mirrors: append([]string(nil), protocolMirrors...), endpoints: defaultDirectoryEndpoints()}
	if strings.TrimSpace(dataDir) != "" {
		s.cacheFile = filepath.Join(dataDir, protocolCacheName)
		if raw, err := os.ReadFile(s.cacheFile); err == nil {
			if list, e := parseProtocolDocument(raw); e == nil {
				s.endpoints = list
			}
		}
	}
	return s
}

func parseProtocolDocument(raw []byte) ([]directoryEndpoint, error) {
	var document protocolDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	if document.Schema != 1 {
		return nil, fmt.Errorf("协议配置版本无效")
	}
	return validateDirectoryEndpoints(document.Directory)
}

func (s *protocolService) fetch(ctx context.Context) ([]directoryEndpoint, error) {
	var failures []string
	for _, target := range s.mirrors {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "HongguoTV-Protocol/1.0")
		resp, err := s.client.Do(req)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, protocolMaxPayload+1))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK || len(body) == 0 || len(body) > protocolMaxPayload {
			if readErr != nil {
				failures = append(failures, readErr.Error())
			} else {
				failures = append(failures, fmt.Sprintf("HTTP %d/大小无效", resp.StatusCode))
			}
			continue
		}
		list, err := parseProtocolDocument(body)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		if s.cacheFile != "" {
			_ = os.WriteFile(s.cacheFile, body, 0o600)
		}
		return list, nil
	}
	return nil, fmt.Errorf("协议配置不可用: %s", strings.Join(failures, "; "))
}

// endpoints returns the active directory chain, refreshing from the remote
// manifest when the cache expires. A failed refresh keeps the last known good
// configuration so a network outage never disables the fallback chain.
func (s *protocolService) endpointsFor(ctx context.Context) []directoryEndpoint {
	s.mu.Lock()
	if time.Since(s.fetchedAt) < protocolCacheTTL {
		list := append([]directoryEndpoint(nil), s.endpoints...)
		s.mu.Unlock()
		return list
	}
	s.mu.Unlock()
	list, err := s.fetch(ctx)
	if err != nil {
		s.mu.Lock()
		list = append([]directoryEndpoint(nil), s.endpoints...)
		s.mu.Unlock()
		return list
	}
	s.mu.Lock()
	s.endpoints, s.fetchedAt = list, time.Now()
	s.mu.Unlock()
	return append([]directoryEndpoint(nil), list...)
}

func substituteDirectoryValue(value any, seriesID string) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			typed[key] = substituteDirectoryValue(item, seriesID)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = substituteDirectoryValue(item, seriesID)
		}
		return typed
	case string:
		return strings.ReplaceAll(typed, "{{series_id}}", seriesID)
	}
	return value
}

func directoryEndpointBody(ep directoryEndpoint, seriesID string) map[string]any {
	if len(ep.Body) == 0 {
		return nil
	}
	raw, err := json.Marshal(ep.Body)
	if err != nil {
		return nil
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	applied, _ := substituteDirectoryValue(body, seriesID).(map[string]any)
	return applied
}

func urlValuesFromMap(values map[string]string) url.Values {
	if len(values) == 0 {
		return nil
	}
	result := url.Values{}
	for key, value := range values {
		result.Set(key, value)
	}
	return result
}

func directoryEndpointQuery(ep directoryEndpoint, seriesID string) map[string]string {
	if len(ep.Query) == 0 {
		return nil
	}
	result := make(map[string]string, len(ep.Query))
	for key, value := range ep.Query {
		result[key] = strings.ReplaceAll(value, "{{series_id}}", seriesID)
	}
	return result
}
