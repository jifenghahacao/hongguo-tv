package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

var errSeriesDetailIdentity = errors.New("详情返回的剧集与请求不一致")

// A website preview is metadata, not a complete playback directory. In
// particular, v1_ opaque web IDs must never enter the numeric App resolver.
func completeSeriesDirectory(d Drama) bool {
	if d.EpisodeCount < 0 || d.EpisodeCount > 10000 || len(d.VidList) != d.EpisodeCount {
		return false
	}
	seen := make(map[string]bool, len(d.VidList))
	for _, id := range d.VidList {
		if !validID(id) || id == "0" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (c *hongguoClient) SeriesDetail(ctx context.Context, seriesID string) (SeriesDetailResult, error) {
	if !validID(seriesID) || seriesID == "0" {
		return SeriesDetailResult{}, errors.New("series_id 无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	webCtx, stop := context.WithTimeout(ctx, 6*time.Second)
	web, webErr := c.webSeriesDetail(webCtx, seriesID)
	stop()
	if ctx.Err() != nil {
		return SeriesDetailResult{}, ctx.Err()
	}
	if errors.Is(webErr, errSeriesDetailIdentity) {
		return SeriesDetailResult{}, webErr
	}
	if webErr == nil && completeSeriesDirectory(web.Drama) {
		return web, nil
	}
	endpoints := defaultDirectoryEndpoints()
	if c.directoryEndpoints != nil {
		if remote := c.directoryEndpoints(ctx); len(remote) > 0 {
			endpoints = remote
		}
	}
	// Fresh one-shot identities are increasingly rejected. Try
	// the persistent (registered) device identity first, then rotate random
	// fallbacks the same way postSignedJSON already does.
	sessions := make([]accountSession, 0, 4)
	if c.directorySession != nil {
		if s := c.directorySession(); validID(s.DeviceID) && validID(s.InstallID) {
			sessions = append(sessions, s)
		}
	}
	for i := 0; i < 3; i++ {
		sessions = append(sessions, accountSession{DeviceID: miniReelRandomID(), InstallID: miniReelRandomID(), Cookies: map[string]string{}})
	}
	expected := 0
	if webErr == nil {
		expected = web.EpisodeCount
	}
	var lastErr error
	for _, endpoint := range endpoints {
		app, err := c.fetchDirectoryCandidate(ctx, endpoint, sessions, seriesID, expected)
		if err == nil {
			if webErr == nil {
				// Preserve the website's score, actors and social sections. Only
				// the independently validated App directory owns episode IDs.
				web.Vid, web.VidList, web.Episodes = app.Vid, app.VidList, app.Episodes
				web.EpisodeCount, web.AccessibleEpisodeCnt = app.EpisodeCount, app.AccessibleEpisodeCnt
				if len(web.Actors) == 0 {
					web.Actors = app.Actors
				}
				if len(web.Tags) == 0 {
					web.Tags = app.Tags
				}
				if web.ContentType == "" {
					web.ContentType = app.ContentType
				}
				if web.VideoCategoryType == "" {
					web.VideoCategoryType = app.VideoCategoryType
				}
				return web, nil
			}
			return app, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return SeriesDetailResult{}, ctx.Err()
		}
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的分集目录端点")
	}
	return SeriesDetailResult{}, lastErr
}

// fetchDirectoryCandidate runs one endpoint across the identity sessions.
// An empty response is an identity problem, so the sessions rotate; a shape
// or validation error means the endpoint protocol changed, so the caller
// moves on to the next candidate instead of burning more identities.
func (c *hongguoClient) fetchDirectoryCandidate(ctx context.Context, endpoint directoryEndpoint, sessions []accountSession, seriesID string, expected int) (SeriesDetailResult, error) {
	parse := directoryParserFor(endpoint.Parser)
	if parse == nil {
		return SeriesDetailResult{}, fmt.Errorf("分集目录端点 %s 解析器无效", endpoint.ID)
	}
	base := c.passportBase
	if endpoint.Host == "api" {
		base = c.apiBase
	}
	var lastErr error
	for i, session := range sessions {
		client := newPassportClient(session)
		client.base = base
		payload, err := callDirectoryEndpoint(ctx, client, endpoint, seriesID)
		if err == nil {
			return parse(payload, seriesID, expected)
		}
		lastErr = err
		if !errors.Is(err, errPassportEmptyResponse) || i == len(sessions)-1 {
			return SeriesDetailResult{}, err
		}
		select {
		case <-ctx.Done():
			return SeriesDetailResult{}, ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
	return SeriesDetailResult{}, lastErr
}

func callDirectoryEndpoint(ctx context.Context, client *passportClient, endpoint directoryEndpoint, seriesID string) (map[string]any, error) {
	if endpoint.Method == http.MethodGet {
		query := urlValuesFromMap(directoryEndpointQuery(endpoint, seriesID))
		return client.cloudJSON(ctx, endpoint.Path, http.MethodGet, query, nil)
	}
	return client.cloudJSON(ctx, endpoint.Path, http.MethodPost, nil, directoryEndpointBody(endpoint, seriesID))
}

type directoryParserFunc func(payload map[string]any, seriesID string, expected int) (SeriesDetailResult, error)

func directoryParserFor(name string) directoryParserFunc {
	switch name {
	case "app":
		return func(payload map[string]any, seriesID string, _ int) (SeriesDetailResult, error) {
			return parseAppSeriesDirectory(payload, seriesID)
		}
	case "vidlist":
		return parseVidListSeriesDirectory
	case "items":
		return parseItemsSeriesDirectory
	}
	return nil
}

// directoryVideoData locates the per-series video object shared by the
// multi_video_detail and video_detail responses.
func directoryVideoData(payload map[string]any, seriesID string) (map[string]any, bool) {
	data, ok := asMap(payload["data"])
	if !ok {
		return nil, false
	}
	if entry, ok := asMap(data[seriesID]); ok {
		if video, ok := asMap(entry["video_data"]); ok {
			return video, true
		}
	}
	if video, ok := asMap(data["video_data"]); ok {
		return video, true
	}
	return data, true
}

func directoryVids(video map[string]any) ([]string, bool) {
	if rows, ok := video["video_list"].([]any); ok {
		vids := make([]string, 0, len(rows))
		for _, raw := range rows {
			row, _ := asMap(raw)
			vids = append(vids, asString(row["vid"]))
		}
		return vids, true
	}
	if rows, ok := video["vid_list"].([]any); ok {
		vids := make([]string, 0, len(rows))
		for _, raw := range rows {
			vids = append(vids, asString(raw))
		}
		return vids, true
	}
	return nil, false
}

// parseVidListSeriesDirectory accepts the video_detail/v1 style responses
// that expose vid_list without the strict vid_index ordering guarantees.
// When the website already reported an episode count, the directory must
// match it exactly, so a partial preview can never masquerade as complete.
func parseVidListSeriesDirectory(payload map[string]any, seriesID string, expected int) (SeriesDetailResult, error) {
	invalid := func(reason string) (SeriesDetailResult, error) {
		return SeriesDetailResult{}, fmt.Errorf("分集目录不完整（%s），请重试", reason)
	}
	if asString(payload["code"]) != "0" {
		return invalid("业务码异常")
	}
	video, ok := directoryVideoData(payload, seriesID)
	if !ok {
		return invalid("响应缺少 data")
	}
	for _, key := range []string{"series_id", "series_id_str"} {
		if id := asString(video[key]); id != "" && id != seriesID {
			return invalid("身份不一致")
		}
	}
	vids, ok := directoryVids(video)
	if !ok || len(vids) == 0 {
		return invalid("缺少 vid_list")
	}
	if count := asString(video["episode_cnt"]); count != "" {
		if parsed, err := strconv.Atoi(count); err != nil || parsed != len(vids) {
			return invalid("集数与目录不一致")
		}
	}
	if expected > 0 && len(vids) != expected {
		return invalid("目录数量与详情不符")
	}
	drama, _ := normalizeDrama(video)
	drama.SeriesID = seriesID
	drama.EpisodeCount = len(vids)
	drama.VidList = vids
	drama.Episodes = make([]Episode, 0, len(vids))
	for i, id := range vids {
		drama.Episodes = append(drama.Episodes, Episode{Index: i + 1, VideoID: id, Title: fmt.Sprintf("第%d集", i+1)})
	}
	if !completeSeriesDirectory(drama) {
		return invalid("vid 校验失败")
	}
	drama.Vid = drama.VidList[0]
	return SeriesDetailResult{Drama: drama}, nil
}

// parseItemsSeriesDirectory handles the bookapi all_items/v response, which
// lists every episode item of the book for anonymous callers.
func parseItemsSeriesDirectory(payload map[string]any, seriesID string, expected int) (SeriesDetailResult, error) {
	invalid := func(reason string) (SeriesDetailResult, error) {
		return SeriesDetailResult{}, fmt.Errorf("分集目录不完整（%s），请重试", reason)
	}
	if asString(payload["code"]) != "0" {
		return invalid("业务码异常")
	}
	data, ok := asMap(payload["data"])
	if !ok {
		return invalid("响应缺少 data")
	}
	rows, ok := data["item_data_list"].([]any)
	if !ok || len(rows) == 0 {
		return invalid("缺少 item_data_list")
	}
	if expected > 0 && len(rows) != expected {
		return invalid("目录数量与详情不符")
	}
	vids := make([]string, 0, len(rows))
	for _, raw := range rows {
		row, _ := asMap(raw)
		vids = append(vids, asString(row["item_id"]))
	}
	drama := Drama{SeriesID: seriesID, EpisodeCount: len(vids), VidList: vids}
	drama.Episodes = make([]Episode, 0, len(vids))
	for i, id := range vids {
		drama.Episodes = append(drama.Episodes, Episode{Index: i + 1, VideoID: id, Title: fmt.Sprintf("第%d集", i+1)})
	}
	if !completeSeriesDirectory(drama) {
		return invalid("item_id 校验失败")
	}
	drama.Vid = drama.VidList[0]
	return SeriesDetailResult{Drama: drama}, nil
}

func parseAppSeriesDirectory(payload map[string]any, seriesID string) (SeriesDetailResult, error) {
	invalid := func() (SeriesDetailResult, error) {
		return SeriesDetailResult{}, errors.New("分集目录不完整或身份不一致，请重试")
	}
	if asString(payload["code"]) != "0" {
		return invalid()
	}
	data, _ := asMap(payload["data"])
	entry, _ := asMap(data[seriesID])
	video, _ := asMap(entry["video_data"])
	drama, ok := normalizeDrama(video)
	if !ok || drama.SeriesID != seriesID || drama.ContentType == creatorAlbumContentType {
		return invalid()
	}
	for _, key := range []string{"series_id", "series_id_str"} {
		if id := asString(video[key]); id != "" && id != seriesID {
			return invalid()
		}
	}
	rows, ok := video["video_list"].([]any)
	count, countErr := strconv.Atoi(asString(video["episode_cnt"]))
	if !ok || countErr != nil || count < 0 || count > 10000 || count != len(rows) || asBool(entry["has_more"]) || asBool(video["has_more"]) {
		return invalid()
	}
	drama.EpisodeCount = count
	drama.VidList, drama.Episodes = make([]string, 0, count), make([]Episode, 0, count)
	for i, raw := range rows {
		row, _ := asMap(raw)
		id := asString(row["vid"])
		if !validID(id) || id == "0" || asString(row["vid_index"]) != strconv.Itoa(i+1) {
			return invalid()
		}
		for _, key := range []string{"series_id", "series_id_str"} {
			if reported := asString(row[key]); reported != "" && reported != seriesID {
				return invalid()
			}
		}
		drama.VidList = append(drama.VidList, id)
		drama.Episodes = append(drama.Episodes, Episode{Index: i+1, VideoID: id, Title: fmt.Sprintf("第%d集", i+1), Locked: asBool(row["disable_play"])})
	}
	if !completeSeriesDirectory(drama) {
		return invalid()
	}
	drama.Vid = ""
	if len(drama.VidList) > 0 {
		drama.Vid = drama.VidList[0]
	}
	drama.AccessibleEpisodeCnt = len(rows)
	return SeriesDetailResult{Drama: drama, Actors: normalizeSeriesActors(video)}, nil
}
