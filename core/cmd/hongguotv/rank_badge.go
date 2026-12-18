package main

import (
	"strings"
	"unicode"
)

// bookmall recommendation rows and the existing episode preload response use
// rec_type=9 for both ranks and heat. Require an explicit rank label, and keep
// only the public label, never its navigation schema, remote icon, tracking
// data or server-provided colors.
func rankBadge(object map[string]any) string {
	rows, _ := object["rec_tags"].([]any)
	for _, raw := range rows {
		tag, _ := asMap(raw)
		if asString(tag["rec_type"]) != "9" {
			continue
		}
		label, ok := tag["content"].(string)
		label = strings.TrimSpace(label)
		if !ok || !strings.Contains(label, "榜") || len([]rune(label)) > 80 || strings.ContainsAny(label, "<>/\\") {
			continue
		}
		if strings.IndexFunc(label, unicode.IsControl) < 0 {
			return label
		}
	}
	return ""
}

// The official feed carries per-series marketing labels ("新剧"/"爆剧"/
// "爆款新剧") in video_detail.tag_info together with the server palette. Pass
// through only the sanitized text and plain hex colors; never the schema,
// icons or any styling beyond the color stops.
func feedTagInfo(object map[string]any) (string, []string) {
	tag, ok := asMap(object["tag_info"])
	if !ok {
		return "", nil
	}
	text := asString(tag["text"])
	if text == "" || len([]rune(text)) > 12 || strings.ContainsAny(text, "<>\"'\\/") || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", nil
	}
	colors := feedTagColors(tag["bg_color"])
	if len(colors) == 0 {
		colors = feedTagColors(tag["dark_bg_color"])
	}
	return text, colors
}

func feedTagColors(value any) []string {
	rows, _ := value.([]any)
	var out []string
	for _, raw := range rows {
		color := asString(raw)
		if !validHexColor(color) {
			continue
		}
		out = append(out, color)
		if len(out) == 4 {
			break
		}
	}
	return out
}

func validHexColor(s string) bool {
	switch len(s) {
	case 4, 7, 9:
	default:
		return false
	}
	if s[0] != '#' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
