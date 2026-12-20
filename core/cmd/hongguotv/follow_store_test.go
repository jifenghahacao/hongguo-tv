package main

import (
	"testing"
)

func TestFollowStorePersistsAndMerges(t *testing.T) {
	dir := t.TempDir()
	store, err := newFollowStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	d1 := Drama{SeriesID: "1001", Title: "追更一", Cover: "c1", EpisodeCount: 12}
	d2 := Drama{SeriesID: "1002", Title: "追更二"}
	if err := store.set(d1, true); err != nil {
		t.Fatal(err)
	}
	if err := store.set(d2, true); err != nil {
		t.Fatal(err)
	}
	reopened, err := newFollowStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	items := reopened.snapshot()
	if len(items) != 2 || items[0].SeriesID != "1002" || items[1].SeriesID != "1001" || !items[0].Followed || !items[1].FollowingUpdate {
		t.Fatalf("unexpected follow order/state: %+v", items)
	}
	if err := reopened.set(Drama{SeriesID: "1001"}, false); err != nil {
		t.Fatal(err)
	}
	if left := reopened.snapshot(); len(left) != 1 || left[0].SeriesID != "1002" {
		t.Fatalf("unfollow failed: %+v", left)
	}

	remote := []Drama{
		{SeriesID: "1002", Title: "远端标题", Cover: "remote-cover", Intro: "远端简介"},
		{SeriesID: "1003", Title: "远端追更"},
	}
	merged := mergeLocalFollows([]Drama{{SeriesID: "1002", Followed: true}}, remote)
	if len(merged) != 2 || merged[0].Title != "远端标题" || merged[0].Cover != "remote-cover" || merged[1].SeriesID != "1003" {
		t.Fatalf("merge failed: %+v", merged)
	}
}
