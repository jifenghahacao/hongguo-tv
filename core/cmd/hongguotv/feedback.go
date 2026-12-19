package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

// "不感兴趣" belongs to the device. The WebView origin (and its localStorage)
// dies on every cold start, so the negative signal must live in the data dir
// to keep suppressing the same dramas across restarts.
const feedbackLimit = 200

type feedbackStore struct {
	mu    sync.Mutex
	path  string
	items []string
}

func newFeedbackStore(dir string) (*feedbackStore, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &feedbackStore{path: filepath.Join(dir, "feedback.json"), items: []string{}}
	f, err := os.Open(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var saved struct {
		Items []string `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 65536)).Decode(&saved); err != nil {
		return s, nil
	}
	s.items = mergeFeedIDs(nil, saved.Items, feedbackLimit)
	return s, nil
}

func (s *feedbackStore) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.items...)
}

func (s *feedbackStore) persistLocked(next []string) ([]string, error) {
	if err := atomicPrivateJSON(s.path, struct {
		Items []string `json:"items"`
	}{next}); err != nil {
		return nil, err
	}
	s.items = next
	return append([]string{}, next...), nil
}

func (s *feedbackStore) add(id string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked(mergeFeedIDs(s.items, []string{id}, feedbackLimit))
}

// Undo matters: a mis-tap must not permanently hide a drama.
func (s *feedbackStore) remove(id string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]string, 0, len(s.items))
	for _, value := range s.items {
		if value != id {
			next = append(next, value)
		}
	}
	return s.persistLocked(next)
}

func (s *feedbackStore) clear() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked([]string{})
}

func (s *server) feedback(w http.ResponseWriter, r *http.Request) {
	if s.feedbackStore == nil {
		writeError(w, 503, "反馈暂不可用")
		return
	}
	var items []string
	var err error
	switch r.Method {
	case http.MethodGet:
		items = s.feedbackStore.snapshot()
	case http.MethodPost:
		var request struct {
			SeriesID string `json:"series_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || !validID(request.SeriesID) {
			writeError(w, 400, "反馈参数不正确")
			return
		}
		items, err = s.feedbackStore.add(request.SeriesID)
	case http.MethodDelete:
		id := r.URL.Query().Get("series_id")
		if id != "" && !validID(id) {
			writeError(w, 400, "反馈参数不正确")
			return
		}
		if id != "" {
			items, err = s.feedbackStore.remove(id)
		} else {
			items, err = s.feedbackStore.clear()
		}
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err != nil {
		writeError(w, 500, "保存反馈失败，请重试")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"items": items, "limit": feedbackLimit}})
}

// Disliked dramas never reach the feed: the request already carries them in
// filter_ids so the upstream stops recommending them, and this removes
// anything that still slips through (other tabs, an upstream ignoring the
// filter). Search and ranking stay untouched — the user asked for those.
func filterDislikedDramas(items []Drama, disliked []string) []Drama {
	if len(items) == 0 || len(disliked) == 0 {
		return items
	}
	blocked := make(map[string]bool, len(disliked))
	for _, id := range disliked {
		blocked[id] = true
	}
	out := make([]Drama, 0, len(items))
	for _, drama := range items {
		if blocked[drama.SeriesID] {
			continue
		}
		out = append(out, drama)
	}
	return out
}
