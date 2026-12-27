package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeUpcomingSource struct {
	days    map[string][]Drama
	ranks   map[string][]Drama
	seasons map[string][]SeriesSeason
	errs    map[string]error
	allFail bool
}

func (f *fakeUpcomingSource) Calendar(ctx context.Context, date string) (ListResult, error) {
	if f.allFail {
		return ListResult{}, errors.New("upstream down")
	}
	if err := f.errs[date]; err != nil {
		return ListResult{}, err
	}
	return ListResult{CategoryResult: CategoryResult{Items: f.days[date]}}, nil
}

func (f *fakeUpcomingSource) Rank(ctx context.Context, rank string) (ListResult, error) {
	return ListResult{CategoryResult: CategoryResult{Items: f.ranks[rank]}}, nil
}

func (f *fakeUpcomingSource) Seasons(ctx context.Context, seriesID string) (SeriesSeasonsResult, error) {
	return SeriesSeasonsResult{Items: f.seasons[seriesID]}, nil
}

func upcomingMondayFixture() (*fakeUpcomingSource, []upcomingWatchSeed, map[string]bool) {
	src := &fakeUpcomingSource{
		days: map[string][]Drama{
			"20261228": {
				{SeriesID: "1001", Title: "普通新剧", PublishTime: 1798416000},    // 2026-12-28 00:00 UTC+8-like only ordering matters
				{SeriesID: "1002", Title: "某某系列第三季", PublishTime: 1798420000}, // matched by title key fallback
				{SeriesID: "1003", Title: "原创系列第二季", PublishText: "预计12月28日上线", PublishTime: 1798425000},
			},
			"20261229": {
				{SeriesID: "2001", Title: "热门系列第二季", PublishTime: 1798502400},
				{SeriesID: "2002", Title: "未匹配新剧", PublishTime: 1798506000},
			},
			"20261230": {
				{SeriesID: "3001", Title: "已预约的新剧", Reserved: true, PublishTime: 1798588800},
			},
		},
		ranks: map[string][]Drama{
			"series_album": {{SeriesID: "9001", Title: "热门系列 第一季"}},
			"human":        {{SeriesID: "9002", Title: "无关剧"}},
		},
		seasons: map[string][]SeriesSeason{
			"8001": {
				{Drama: Drama{SeriesID: "1003", Title: "原创系列第二季", Cover: "c3", Upcoming: true}, Label: "第2季", Subtitle: "预计12月28日上线 · 236.1万人预约"},
				{Drama: Drama{SeriesID: "1004", Title: "原创系列第三季", Upcoming: true}, Label: "第3季", Subtitle: "预计1月15日上线 · 90万人预约"},
				{Drama: Drama{SeriesID: "8001", Title: "原创系列第一季"}, Label: "第1季", Playable: true},
			},
		},
	}
	seeds := []upcomingWatchSeed{
		{SeriesID: "8001", Title: "原创系列第一季"},
		{SeriesID: "7001", Title: "某某系列第二季"},
	}
	watchKeys := map[string]bool{
		upcomingTitleKey("原创系列第一季"): true,
		upcomingTitleKey("某某系列第二季"): true,
	}
	return src, seeds, watchKeys
}

func TestUpcomingBuildsWeekWithWatchHotAndSeriesPriority(t *testing.T) {
	src, seeds, watchKeys := upcomingMondayFixture()
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.Local)
	res, err := buildUpcoming(context.Background(), src, start, seeds, watchKeys, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if res.StartDate != "20261228" || len(res.Days) != 7 {
		t.Fatalf("week shape: %+v", res)
	}
	wantLabels := []string{"周一", "周二", "周三", "周四", "周五", "周六", "周日"}
	for i, day := range res.Days {
		if day.Weekday != i+1 || day.Label != wantLabels[i] || day.Count != len(day.Items) {
			t.Fatalf("day %d = %+v", i, day)
		}
	}
	if res.Days[0].Display != "12/28" || res.Days[6].Date != "20270103" {
		t.Fatalf("dynamic date window wrong: %+v", res.Days)
	}

	day0 := res.Days[0].Items
	if len(day0) == 0 {
		t.Fatal("day 0 empty")
	}
	// Watched-season item inserted from season metadata should rank first even
	// though the calendar listed only its title (and it must be merged, not duplicated).
	seen1003 := 0
	for _, it := range day0 {
		if it.SeriesID == "1003" {
			seen1003++
			if it.Reason != upcomingReasonWatch || it.Badge != "你追的剧更新" || it.Score != 10000 {
				t.Fatalf("watched season not prioritized: %+v", it)
			}
		}
		if it.SeriesID == "1002" && it.Reason != upcomingReasonWatch {
			t.Fatalf("title-key watched match not detected: %+v", it)
		}
	}
	if seen1003 != 1 {
		t.Fatalf("watched season duplicated %d times", seen1003)
	}
	if day0[0].SeriesID != "1003" && day0[0].SeriesID != "1002" {
		t.Fatalf("watch updates not first: %+v", day0[0])
	}

	day1 := res.Days[1].Items
	if len(day1) != 2 || day1[0].SeriesID != "2001" || day1[0].Reason != upcomingReasonHot || day1[0].Badge != "热门系列" {
		t.Fatalf("hot series not promoted: %+v", day1)
	}

	day2 := res.Days[2].Items
	if len(day2) != 1 || day2[0].Reason != upcomingReasonReserve || day2[0].Badge != "已预约" {
		t.Fatalf("reserved entry: %+v", day2)
	}

	if len(res.Watching) != 2 {
		t.Fatalf("watching = %+v", res.Watching)
	}
	// Season 1004 is outside the week, yet must still be listed for watched shows.
	foundOutside := false
	for _, w := range res.Watching {
		if w.SeriesID == "1004" && w.Title == "原创系列第三季" {
			foundOutside = true
		}
	}
	if !foundOutside {
		t.Fatalf("out-of-week watched season missing: %+v", res.Watching)
	}
}

func TestUpcomingInsertsWatchedSeasonMissingFromCalendar(t *testing.T) {
	src, seeds, watchKeys := upcomingMondayFixture()
	// Remove the watched season from the calendar response; its season subtitle
	// still says 12月28日, so it must be placed on that day.
	src.days["20261228"] = []Drama{{SeriesID: "1001", Title: "普通新剧"}}
	res, err := buildUpcoming(context.Background(), src, time.Date(2026, 12, 28, 0, 0, 0, 0, time.Local), seeds, watchKeys, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	items := res.Days[0].Items
	if len(items) != 2 || items[0].SeriesID != "1003" || items[0].Reason != upcomingReasonWatch {
		t.Fatalf("watched season not inserted: %+v", items)
	}
}

func TestUpcomingAllCalendarFailuresReportUnavailable(t *testing.T) {
	src := &fakeUpcomingSource{allFail: true}
	_, err := buildUpcoming(context.Background(), src, time.Date(2026, 12, 28, 0, 0, 0, 0, time.Local), nil, nil, time.Unix(0, 0))
	if err == nil {
		t.Fatal("expected error when all calendar days fail")
	}
}

func TestUpcomingSeedsOnlyFromExplicitFollows(t *testing.T) {
	// Browsing history is not passed in at all: only explicit follows seed the
	// watch list, and duplicates/unknown ids are ignored.
	follows := []Drama{
		{SeriesID: "8001", Title: "原创系列第一季"},
		{SeriesID: "8001", Title: "原创系列第一季"},
		{SeriesID: "", Title: "无编号系列第二季"},
		{SeriesID: "7001", Title: "某某系列第二季"},
	}
	seeds, keys := upcomingSeedsFromFollows(follows)
	if len(seeds) != 2 || seeds[0].SeriesID != "8001" || seeds[1].SeriesID != "7001" {
		t.Fatalf("seeds = %+v", seeds)
	}
	if !keys[upcomingTitleKey("原创系列第一季")] || !keys[upcomingTitleKey("无编号系列第二季")] {
		t.Fatalf("title keys = %+v", keys)
	}
	if keys[upcomingTitleKey("只看过没追的剧")] {
		t.Fatal("watch history must not be treated as follow")
	}
	emptySeeds, emptyKeys := upcomingSeedsFromFollows(nil)
	if len(emptySeeds) != 0 || len(emptyKeys) != 0 {
		t.Fatalf("empty follows produced seeds=%+v keys=%+v", emptySeeds, emptyKeys)
	}
}

func TestUpcomingTitleNormalization(t *testing.T) {
	cases := map[string]string{
		"摊牌了我真的有系统 第二季": "摊牌了我真的有系统",
		"摊牌了我真的有系统第三季":  "摊牌了我真的有系统",
		"致富：山城故事5":      "致富山城故事",
		"某剧 第12部":       "某剧",
		"普通剧名":          "普通剧名",
	}
	for in, want := range cases {
		if got := upcomingTitleKey(in); got != want {
			t.Fatalf("titleKey(%q) = %q, want %q", in, got, want)
		}
	}
	if !upcomingLooksLikeSeries("测试第二季") || !upcomingLooksLikeSeries("山城故事5") || upcomingLooksLikeSeries("普通剧名") {
		t.Fatal("series marker detection wrong")
	}
}
