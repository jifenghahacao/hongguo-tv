package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeedbackStorePersistsAddRemoveAndClear(t *testing.T) {
	dir := t.TempDir()
	store, err := newFeedbackStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if items := store.snapshot(); len(items) != 0 {
		t.Fatalf("fresh store not empty: %v", items)
	}
	if _, err := store.add("123"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.add("456"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.add("123"); err != nil {
		t.Fatal(err)
	}
	if got := store.snapshot(); len(got) != 2 || got[0] != "123" || got[1] != "456" {
		t.Fatalf("dedupe/order wrong: %v", got)
	}
	// A restart must keep suppressing the same dramas.
	reopened, err := newFeedbackStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.snapshot(); len(got) != 2 {
		t.Fatalf("feedback lost across restart: %v", got)
	}
	if _, err := reopened.remove("123"); err != nil {
		t.Fatal(err)
	}
	if got := reopened.snapshot(); len(got) != 1 || got[0] != "456" {
		t.Fatalf("undo failed: %v", got)
	}
	if _, err := reopened.clear(); err != nil {
		t.Fatal(err)
	}
	if got := reopened.snapshot(); len(got) != 0 {
		t.Fatalf("clear failed: %v", got)
	}
	if _, err := reopened.add("not-an-id"); err != nil {
		t.Fatal(err)
	}
	if got := reopened.snapshot(); len(got) != 0 {
		t.Fatalf("invalid id accepted: %v", got)
	}
}

func TestFeedbackHandlerContract(t *testing.T) {
	store, err := newFeedbackStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &server{feedbackStore: store}
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.feedback(w, httptest.NewRequest(http.MethodPost, "/api/v1/feedback", strings.NewReader(body)))
		return w
	}
	if w := post(`{"series_id":"123"}`); w.Code != 200 {
		t.Fatalf("add rejected: %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"series_id":"abc"}`); w.Code != 400 {
		t.Fatalf("invalid id accepted: %d", w.Code)
	}
	if w := post(`{"series_id":"123","extra":1}`); w.Code != 400 {
		t.Fatalf("unknown field accepted: %d", w.Code)
	}
	w := httptest.NewRecorder()
	s.feedback(w, httptest.NewRequest(http.MethodGet, "/api/v1/feedback", nil))
	var listed struct {
		Data struct {
			Items []string `json:"items"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &listed) != nil || len(listed.Data.Items) != 1 || listed.Data.Items[0] != "123" {
		t.Fatalf("list wrong: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.feedback(w, httptest.NewRequest(http.MethodDelete, "/api/v1/feedback?series_id=123", nil))
	if w.Code != 200 || len(store.snapshot()) != 0 {
		t.Fatalf("undo wrong: %d %v", w.Code, store.snapshot())
	}
	w = httptest.NewRecorder()
	s.feedback(w, httptest.NewRequest(http.MethodPatch, "/api/v1/feedback", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unexpected method accepted: %d", w.Code)
	}
	if _, err := newFeedbackStore(filepath.Join(t.TempDir(), "nested")); err != nil {
		t.Fatal(err)
	}
}

func TestFilterDislikedDramasKeepsOrderAndOtherFeeds(t *testing.T) {
	items := []Drama{{SeriesID: "1"}, {SeriesID: "2"}, {SeriesID: "3"}}
	got := filterDislikedDramas(items, []string{"2"})
	if len(got) != 2 || got[0].SeriesID != "1" || got[1].SeriesID != "3" {
		t.Fatalf("filtered wrong: %v", got)
	}
	if got := filterDislikedDramas(items, nil); len(got) != 3 {
		t.Fatalf("no feedback must not filter: %v", got)
	}
	if got := filterDislikedDramas(nil, []string{"1"}); len(got) != 0 {
		t.Fatalf("empty input changed: %v", got)
	}
}
