package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The home "即将更新" page shows the next seven days (starting tomorrow, local
// time), one tab per weekday. The official release calendar supplies exact
// publish times; local watch/follow history and hot-series rankings are used to
// decide which entries deserve a highlight and top placement.
const upcomingDayCount = 7

const (
	upcomingReasonWatch   = "watch"
	upcomingReasonHot     = "hot"
	upcomingReasonSeries  = "series"
	upcomingReasonReserve = "reserved"
	upcomingReasonNew     = "new"
)

type UpcomingEntry struct {
	Drama
	Reason   string `json:"reason,omitempty"`
	Badge    string `json:"badge,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	Score    int    `json:"-"`
	order    int
}

type UpcomingDay struct {
	Date    string          `json:"date"`
	Weekday int             `json:"weekday"`
	Label   string          `json:"label"`
	Display string          `json:"display"`
	Count   int             `json:"count"`
	Items   []UpcomingEntry `json:"items"`
}

type UpcomingResult struct {
	StartDate   string          `json:"start_date"`
	Days        []UpcomingDay   `json:"days"`
	Watching    []UpcomingEntry `json:"watching,omitempty"`
	GeneratedAt int64           `json:"generated_at"`
}

type upcomingSource interface {
	Calendar(ctx context.Context, date string) (ListResult, error)
	Rank(ctx context.Context, rank string) (ListResult, error)
	Seasons(ctx context.Context, seriesID string) (SeriesSeasonsResult, error)
}

type liveUpcomingSource struct{ s *server }

func (l liveUpcomingSource) client() (*passportClient, error) {
	c, _, err := l.s.accounts.listClient(false)
	return c, err
}

func (l liveUpcomingSource) Calendar(ctx context.Context, date string) (ListResult, error) {
	c, err := l.client()
	if err != nil {
		return ListResult{}, err
	}
	return c.SubscriptionList(ctx, url.Values{"offset": {"0"}, "date": {date}}, true)
}

func (l liveUpcomingSource) Rank(ctx context.Context, rank string) (ListResult, error) {
	c, err := l.client()
	if err != nil {
		return ListResult{}, err
	}
	return c.RankList(ctx, url.Values{"offset": {"0"}, "rank": {rank}})
}

func (l liveUpcomingSource) Seasons(ctx context.Context, seriesID string) (SeriesSeasonsResult, error) {
	c, err := l.client()
	if err != nil {
		return SeriesSeasonsResult{}, err
	}
	return c.SeriesSeasons(ctx, seriesID)
}

type upcomingWatchSeed struct {
	SeriesID string
	Title    string
}

type upcomingCacheEntry struct {
	key   string
	at    time.Time
	value UpcomingResult
}

type upcomingCache struct {
	mu    sync.Mutex
	entry upcomingCacheEntry
}

func (c *upcomingCache) get(key string, maxAge time.Duration) (UpcomingResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry.key == key && time.Since(c.entry.at) < maxAge {
		return c.entry.value, true
	}
	return UpcomingResult{}, false
}

func (c *upcomingCache) set(key string, value UpcomingResult) {
	c.mu.Lock()
	c.entry = upcomingCacheEntry{key: key, at: time.Now(), value: value}
	c.mu.Unlock()
}

var (
	upcomingSeasonSuffix = regexp.MustCompile(`第[0-9零一二三四五六七八九十百千两]+[季部]`)
	upcomingPunctuation  = regexp.MustCompile(`[\s·・:：\-—_（）()【】\[\]《》"'“”‘’!！?？,，。.、/\\|]+`)
	upcomingTrailingNum  = regexp.MustCompile(`[0-9]+$`)
	upcomingDatePattern  = regexp.MustCompile(`([0-9]{1,2})月([0-9]{1,2})日`)
	upcomingWeekLabels   = [...]string{"", "周一", "周二", "周三", "周四", "周五", "周六", "周日"}
)

// upcomingTitleKey normalises "某某第二季" / "某某 2" / "某某：第3部" to the
// same base title so sequels can be linked to what the viewer already watches
// and to the hot-series ranking, without trusting display-only fields.
func upcomingTitleKey(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	s = upcomingPunctuation.ReplaceAllString(s, "")
	s = upcomingSeasonSuffix.ReplaceAllString(s, "")
	s = upcomingTrailingNum.ReplaceAllString(s, "")
	return s
}

func upcomingLooksLikeSeries(title string) bool {
	s := upcomingPunctuation.ReplaceAllString(strings.TrimSpace(title), "")
	return upcomingSeasonSuffix.MatchString(s) || upcomingTrailingNum.MatchString(s)
}

const upcomingFollowSeedLimit = 8

// upcomingSeedsFromFollows only trusts explicit follows ("我的追更"): browsing
// or watching a drama once must never label its next season as "你追的剧更新".
// Every followed title contributes a fallback title key; the first few series
// ids also query the full season list.
func upcomingSeedsFromFollows(follows []Drama) ([]upcomingWatchSeed, map[string]bool) {
	keys := map[string]bool{}
	ordered := make([]upcomingWatchSeed, 0, upcomingFollowSeedLimit)
	seen := map[string]bool{}
	for _, d := range follows {
		if k := upcomingTitleKey(d.Title); k != "" {
			keys[k] = true
		}
		if len(ordered) >= upcomingFollowSeedLimit || !validID(d.SeriesID) || d.SeriesID == "0" || seen[d.SeriesID] {
			continue
		}
		seen[d.SeriesID] = true
		ordered = append(ordered, upcomingWatchSeed{SeriesID: d.SeriesID, Title: d.Title})
	}
	return ordered, keys
}

// upcomingWatchSeeds merges local follows with the logged-in account's follow
// list (when available). Local follows keep their order; remote-only follows
// are appended so existing account relationships still work after reinstall.
func (s *server) upcomingWatchSeeds(ctx context.Context) ([]upcomingWatchSeed, map[string]bool) {
	var local []Drama
	if s.followStore != nil {
		local = s.followStore.snapshot()
	}
	var remote []Drama
	if s.accounts != nil {
		if c, _, err := s.accounts.listClient(true); err == nil {
			fctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			if res, err := c.FollowUpdates(fctx, url.Values{"cursor": {""}}); err == nil {
				remote = res.Items
			}
			cancel()
		}
	}
	return upcomingSeedsFromFollows(mergeLocalFollows(local, remote))
}

func upcomingSeedSignature(seeds []upcomingWatchSeed, keys map[string]bool) string {
	var b strings.Builder
	for _, seed := range seeds {
		b.WriteString(seed.SeriesID)
		b.WriteByte(':')
		b.WriteString(upcomingTitleKey(seed.Title))
		b.WriteByte(';')
	}
	if len(keys) > 0 {
		keyList := make([]string, 0, len(keys))
		for k := range keys {
			keyList = append(keyList, k)
		}
		sort.Strings(keyList)
		b.WriteString("|")
		b.WriteString(strings.Join(keyList, ","))
	}
	return b.String()
}

type upcomingWatchSeason struct {
	Season SeriesSeason
	Seed   upcomingWatchSeed
}

// buildUpcoming fetches the seven calendar days, hot ranks and next-season
// metadata concurrently, then merges/ranks everything into a deterministic
// weekday schedule.
func buildUpcoming(ctx context.Context, src upcomingSource, start time.Time, seeds []upcomingWatchSeed, watchKeys map[string]bool, now time.Time) (UpcomingResult, error) {
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, start.Location())
	days := make([]time.Time, upcomingDayCount)
	dateKeys := make([]string, upcomingDayCount)
	for i := 0; i < upcomingDayCount; i++ {
		days[i] = start.AddDate(0, 0, i)
		dateKeys[i] = days[i].Format("20060102")
	}

	var mu sync.Mutex
	calendarItems := make([][]Drama, upcomingDayCount)
	calendarErrs := make([]error, upcomingDayCount)
	hotRank := map[string]int{}
	var watchMu sync.Mutex
	watchByID := map[string]upcomingWatchSeason{}
	watchOrder := []string{}

	var wg sync.WaitGroup
	for i := 0; i < upcomingDayCount; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := src.Calendar(ctx, dateKeys[i])
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				calendarErrs[i] = err
				return
			}
			calendarItems[i] = res.Items
		}()
	}

	rankKeys := []string{"series_album", "comic_series_rank", "human", "ai_playlet"}
	for _, rankName := range rankKeys {
		rankName := rankName
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := src.Rank(ctx, rankName)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				return
			}
			for idx, d := range res.Items {
				key := upcomingTitleKey(d.Title)
				if key == "" {
					continue
				}
				pos := idx + 1
				if old, ok := hotRank[key]; !ok || pos < old {
					hotRank[key] = pos
				}
			}
		}()
	}

	seasonCtx, cancelSeasons := context.WithTimeout(ctx, 8*time.Second)
	defer cancelSeasons()
	sem := make(chan struct{}, 4)
	for _, seed := range seeds {
		seed := seed
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := src.Seasons(seasonCtx, seed.SeriesID)
			if err != nil {
				return
			}
			watchMu.Lock()
			defer watchMu.Unlock()
			for _, season := range res.Items {
				if !season.Upcoming || !validID(season.SeriesID) || season.SeriesID == "0" {
					continue
				}
				if _, exists := watchByID[season.SeriesID]; exists {
					continue
				}
				watchByID[season.SeriesID] = upcomingWatchSeason{Season: season, Seed: seed}
				watchOrder = append(watchOrder, season.SeriesID)
			}
		}()
	}
	wg.Wait()

	dayItems := make([][]UpcomingEntry, upcomingDayCount)
	watchInWeek := map[string]bool{}
	dailyByID := make([]map[string]int, upcomingDayCount)
	order := 0
	for i := 0; i < upcomingDayCount; i++ {
		dailyByID[i] = map[string]int{}
		for _, d := range calendarItems[i] {
			if !validID(d.SeriesID) || d.SeriesID == "0" {
				continue
			}
			entry := UpcomingEntry{Drama: d, Reason: upcomingReasonNew, order: order}
			order++
			dayItems[i] = append(dayItems[i], entry)
			dailyByID[i][d.SeriesID] = len(dayItems[i]) - 1
		}
	}

	// Place watched/followed upcoming seasons on their calendar day, even when
	// the calendar page returned fewer than 24 items and omitted them.
	var watching []UpcomingEntry
	for _, id := range watchOrder {
		info := watchByID[id]
		season := info.Season
		entry := UpcomingEntry{Drama: season.Drama, Reason: upcomingReasonWatch, Badge: "你追的剧更新", Subtitle: season.Subtitle, order: order}
		order++
		dayIdx := upcomingDayIndexFromText(season.Subtitle, days)
		if dayIdx < 0 {
			dayIdx = upcomingDayIndexFromText(season.PublishText, days)
		}
		if dayIdx < 0 {
			for i := 0; i < upcomingDayCount; i++ {
				if _, ok := dailyByID[i][id]; ok {
					dayIdx = i
					break
				}
			}
		}
		if dayIdx >= 0 {
			watchInWeek[id] = true
			if idx, ok := dailyByID[dayIdx][id]; ok {
				e := &dayItems[dayIdx][idx]
				e.Reason = upcomingReasonWatch
				e.Badge = "你追的剧更新"
				if e.Subtitle == "" {
					e.Subtitle = season.Subtitle
				}
				if e.Title == "" {
					e.Title = season.Title
				}
			} else {
				dayItems[dayIdx] = append(dayItems[dayIdx], entry)
				dailyByID[dayIdx][id] = len(dayItems[dayIdx]) - 1
			}
		}
		entry.Reason = upcomingReasonWatch
		entry.Badge = "你追的剧更新"
		entry.Score = 10000
		entry.Subtitle = firstNonEmpty(entry.Subtitle, season.PublishText)
		watching = append(watching, entry)
	}

	result := UpcomingResult{StartDate: dateKeys[0], Days: make([]UpcomingDay, upcomingDayCount), Watching: watching, GeneratedAt: now.Unix()}
	allCalendarFailed := true
	for i := 0; i < upcomingDayCount; i++ {
		if calendarErrs[i] == nil {
			allCalendarFailed = false
		}
		items := dayItems[i]
		for j := range items {
			e := &items[j]
			key := upcomingTitleKey(e.Title)
			if _, ok := watchByID[e.SeriesID]; ok && e.Badge == "" {
				e.Reason = upcomingReasonWatch
				e.Badge = "你追的剧更新"
				if sub := watchByID[e.SeriesID].Season.Subtitle; sub != "" && e.Subtitle == "" {
					e.Subtitle = sub
				}
			} else if e.Reason != upcomingReasonWatch && key != "" && watchKeys[key] {
				e.Reason = upcomingReasonWatch
				e.Badge = "你追的剧更新"
			}
			if e.Reason != upcomingReasonWatch && key != "" {
				if rank, ok := hotRank[key]; ok {
					e.Reason = upcomingReasonHot
					e.Badge = "热门系列"
					e.Score = 5000 - rank*10
				}
			}
			if e.Reason == upcomingReasonWatch {
				e.Score = 10000
			} else if e.Reason == upcomingReasonNew && e.Reserved {
				e.Reason = upcomingReasonReserve
				e.Badge = "已预约"
				e.Score = 3000
			} else if e.Reason == upcomingReasonNew && upcomingLooksLikeSeries(e.Title) {
				e.Reason = upcomingReasonSeries
				e.Badge = "系列新季"
				e.Score = 2000
			}
			if e.Reason == upcomingReasonNew {
				e.Score = 1000
			}
		}
		sort.SliceStable(items, func(a, b int) bool {
			if items[a].Score != items[b].Score {
				return items[a].Score > items[b].Score
			}
			ta, tb := items[a].PublishTime, items[b].PublishTime
			if ta > 0 && tb > 0 && ta != tb {
				return ta < tb
			}
			return items[a].order < items[b].order
		})
		if items == nil {
			items = []UpcomingEntry{}
		}
		day := days[i]
		weekday := int(day.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		result.Days[i] = UpcomingDay{
			Date:    dateKeys[i],
			Weekday: weekday,
			Label:   upcomingWeekLabels[weekday],
			Display: fmt.Sprintf("%d/%d", int(day.Month()), day.Day()),
			Count:   len(items),
			Items:   items,
		}
	}
	_ = allCalendarFailed
	if len(watching) == 0 {
		result.Watching = nil
	}
	if allCalendarFailed && len(watching) == 0 {
		return UpcomingResult{}, errors.New("上新日历暂时不可用，请稍后重试")
	}
	return result, nil
}

func upcomingDayIndexFromText(text string, days []time.Time) int {
	m := upcomingDatePattern.FindStringSubmatch(text)
	if len(m) != 3 {
		return -1
	}
	var month, day int
	if _, err := fmt.Sscanf(m[1], "%d", &month); err != nil {
		return -1
	}
	if _, err := fmt.Sscanf(m[2], "%d", &day); err != nil {
		return -1
	}
	for i, d := range days {
		if int(d.Month()) == month && d.Day() == day {
			return i
		}
	}
	return -1
}

func (s *server) upcoming(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
	if raw := strings.TrimSpace(r.URL.Query().Get("start")); raw != "" {
		parsed, err := time.ParseInLocation("20060102", raw, now.Location())
		if err != nil {
			writeError(w, http.StatusBadRequest, "start 日期格式应为 YYYYMMDD")
			return
		}
		start = parsed
	}
	seeds, watchKeys := s.upcomingWatchSeeds(r.Context())
	cacheKey := start.Format("20060102") + "|" + upcomingSeedSignature(seeds, watchKeys)
	if cached, ok := s.upcomingCache.get(cacheKey, 10*time.Minute); ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": cached})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result, err := buildUpcoming(ctx, liveUpcomingSource{s: s}, start, seeds, watchKeys, time.Now())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.upcomingCache.set(cacheKey, result)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
}
