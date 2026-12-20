package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// 追更 belongs to the device. The upstream subscribe API requires a logged-in
// Hongguo account, but browsing and playback work anonymously, so the local
// store is authoritative and the upstream call is best-effort sync.
const followLimit = 200

type followStore struct {
	mu    sync.Mutex
	path  string
	items []Drama
}

func newFollowStore(dir string) (*followStore, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &followStore{path: filepath.Join(dir, "follow.json"), items: []Drama{}}
	f, err := os.Open(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var saved struct {
		Items []Drama `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&saved); err != nil {
		return s, nil
	}
	seen := map[string]bool{}
	for _, d := range saved.Items {
		if !validID(d.SeriesID) || seen[d.SeriesID] {
			continue
		}
		seen[d.SeriesID] = true
		d.Followed = true
		d.FollowingUpdate = true
		s.items = append(s.items, d)
		if len(s.items) >= followLimit {
			break
		}
	}
	return s, nil
}

func (s *followStore) snapshot() []Drama {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Drama, len(s.items))
	copy(out, s.items)
	return out
}

// set prepends newly followed dramas so 我的追更 stays most-recent-first and
// removes the entry when the user un-follows.
func (s *followStore) set(d Drama, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]Drama, 0, len(s.items)+1)
	if enabled {
		d.Followed = true
		d.FollowingUpdate = true
		next = append(next, d)
	}
	for _, old := range s.items {
		if old.SeriesID == d.SeriesID {
			continue
		}
		next = append(next, old)
	}
	if len(next) > followLimit {
		next = next[:followLimit]
	}
	if err := atomicPrivateJSON(s.path, struct {
		Items []Drama `json:"items"`
	}{next}); err != nil {
		return err
	}
	s.items = next
	return nil
}

// mergeLocalFollows keeps local order and fills missing metadata from the
// account's upstream list when the same drama is followed there.
func mergeLocalFollows(local, remote []Drama) []Drama {
	out := make([]Drama, 0, len(local)+len(remote))
	seen := make(map[string]bool, len(local)+len(remote))
	remoteByID := make(map[string]Drama, len(remote))
	for _, d := range remote {
		if d.SeriesID != "" {
			if _, ok := remoteByID[d.SeriesID]; !ok {
				remoteByID[d.SeriesID] = d
			}
		}
	}
	for _, d := range local {
		if d.SeriesID == "" || seen[d.SeriesID] {
			continue
		}
		if r, ok := remoteByID[d.SeriesID]; ok {
			if d.Title == "" {
				d.Title = r.Title
			}
			if d.Cover == "" {
				d.Cover = r.Cover
			}
			if d.CoverFallback == "" {
				d.CoverFallback = r.CoverFallback
			}
			if d.Intro == "" {
				d.Intro = r.Intro
			}
			if d.EpisodeCount == 0 {
				d.EpisodeCount = r.EpisodeCount
			}
			if len(d.Tags) == 0 {
				d.Tags = r.Tags
			}
		}
		seen[d.SeriesID] = true
		out = append(out, d)
	}
	for _, d := range remote {
		if d.SeriesID == "" || seen[d.SeriesID] {
			continue
		}
		seen[d.SeriesID] = true
		out = append(out, d)
	}
	return out
}
