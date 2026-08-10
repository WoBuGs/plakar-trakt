package trakt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// This file defines the snapshot layout: how API payloads become
// deterministic, dedup-friendly virtual files. Arrays are sorted by stable
// keys (raw-bytes tiebreak) and pretty-printed; /sync/history is split by
// year of watched_at so past years stay byte-identical between snapshots.

// Section maps one Trakt endpoint to one snapshot file.
type Section struct {
	File   string   // virtual file path in the snapshot
	API    string   // API path
	Object bool     // single JSON object (vs paginated/plain array)
	Keys   []string // sort keys for arrays, dotted paths into each item
	MTime  []string // dotted paths into /sync/last_activities for the file mtime
}

// Sections lists every regularly-shaped endpoint. /sync/history (year split)
// and /users/me/lists (one directory per list) are handled separately.
var Sections = []Section{
	{File: "/settings.json", API: "/users/settings", Object: true, MTime: []string{"account.settings_at"}},
	{File: "/stats.json", API: "/users/me/stats", Object: true},

	{File: "/sync/watched/movies.json", API: "/sync/watched/movies", Keys: []string{"movie.ids.trakt"}, MTime: []string{"movies.watched_at"}},
	{File: "/sync/watched/shows.json", API: "/sync/watched/shows", Keys: []string{"show.ids.trakt"}, MTime: []string{"episodes.watched_at"}},
	{File: "/sync/collection/movies.json", API: "/sync/collection/movies", Keys: []string{"collected_at", "movie.ids.trakt"}, MTime: []string{"movies.collected_at"}},
	{File: "/sync/collection/shows.json", API: "/sync/collection/shows", Keys: []string{"last_collected_at", "show.ids.trakt"}, MTime: []string{"episodes.collected_at"}},
	{File: "/sync/ratings.json", API: "/sync/ratings", Keys: []string{"rated_at", "type"}, MTime: []string{"movies.rated_at", "shows.rated_at", "seasons.rated_at", "episodes.rated_at"}},
	{File: "/sync/watchlist.json", API: "/sync/watchlist", Keys: []string{"rank", "listed_at"}, MTime: []string{"watchlist.updated_at"}},
	{File: "/sync/favorites.json", API: "/sync/favorites", Keys: []string{"rank", "listed_at"}, MTime: []string{"favorites.updated_at"}},
	{File: "/sync/playback.json", API: "/sync/playback", Keys: []string{"paused_at", "id"}, MTime: []string{"movies.paused_at", "episodes.paused_at"}},

	{File: "/social/followers.json", API: "/users/me/followers", Keys: []string{"followed_at", "user.ids.slug"}, MTime: []string{"account.followed_at"}},
	{File: "/social/following.json", API: "/users/me/following", Keys: []string{"followed_at", "user.ids.slug"}, MTime: []string{"account.following_at"}},
	{File: "/social/friends.json", API: "/users/me/friends", Keys: []string{"friends_at", "user.ids.slug"}, MTime: []string{"account.followed_at", "account.following_at"}},

	{File: "/comments.json", API: "/users/me/comments", Keys: []string{"comment.id"}, MTime: []string{"movies.commented_at", "shows.commented_at", "seasons.commented_at", "episodes.commented_at", "lists.commented_at"}},
	{File: "/notes.json", API: "/users/me/notes", Keys: []string{"note.id"}},
	{File: "/likes.json", API: "/users/me/likes", Keys: []string{"liked_at"}, MTime: []string{"comments.liked_at", "lists.liked_at"}},

	{File: "/hidden/calendar.json", API: "/users/hidden/calendar", Keys: []string{"hidden_at"}, MTime: []string{"movies.hidden_at", "shows.hidden_at", "seasons.hidden_at"}},
	{File: "/hidden/progress_watched.json", API: "/users/hidden/progress_watched", Keys: []string{"hidden_at"}, MTime: []string{"movies.hidden_at", "shows.hidden_at", "seasons.hidden_at"}},
	{File: "/hidden/progress_collected.json", API: "/users/hidden/progress_collected", Keys: []string{"hidden_at"}, MTime: []string{"movies.hidden_at", "shows.hidden_at", "seasons.hidden_at"}},
	{File: "/hidden/recommendations.json", API: "/users/hidden/recommendations", Keys: []string{"hidden_at"}, MTime: []string{"movies.hidden_at", "shows.hidden_at", "seasons.hidden_at"}},
	{File: "/hidden/comments.json", API: "/users/hidden/comments", Keys: []string{"hidden_at"}, MTime: []string{"movies.hidden_at", "shows.hidden_at", "seasons.hidden_at"}},
}

// HistoryFile returns the snapshot path of one year of watch history.
func HistoryFile(year string) string { return "/sync/history/" + year + ".json" }

// ListFile / ListItemsFile locate one personal list in the snapshot.
func ListFile(slug string) string      { return "/lists/" + SafeSegment(slug) + "/list.json" }
func ListItemsFile(slug string) string { return "/lists/" + SafeSegment(slug) + "/items.json" }

// SafeSegment makes an arbitrary identifier usable as a single path segment.
func SafeSegment(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, s)
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	return s
}

// extract walks a dotted path into nested JSON objects.
func extract(raw json.RawMessage, path string) (json.RawMessage, bool) {
	cur := raw
	for _, seg := range strings.Split(path, ".") {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(cur, &m); err != nil {
			return nil, false
		}
		v, ok := m[seg]
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

// sortKey turns the value at a dotted path into a lexically comparable string.
// Numbers are zero-padded so lexical order matches numeric order (Trakt ids,
// ranks and timestamps are all non-negative).
func sortKey(raw json.RawMessage, path string) string {
	v, ok := extract(raw, path)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var f float64
	if json.Unmarshal(v, &f) == nil {
		return fmt.Sprintf("%024.6f", f)
	}
	return string(v)
}

// StrField returns the string value at a dotted path of a JSON object.
func StrField(raw json.RawMessage, path string) string {
	v, ok := extract(raw, path)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return ""
}

// IDField returns the value at a dotted path as a string, accepting both
// JSON strings and integers (Trakt ids are integers, slugs are strings).
func IDField(raw json.RawMessage, path string) string {
	v, ok := extract(raw, path)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var n int64
	if json.Unmarshal(v, &n) == nil {
		return fmt.Sprint(n)
	}
	return ""
}

func indentInto(buf *bytes.Buffer, raw json.RawMessage, prefix string) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return err
	}
	return json.Indent(buf, compact.Bytes(), prefix, "  ")
}

// CanonicalObject pretty-prints a single JSON object deterministically.
func CanonicalObject(raw json.RawMessage) ([]byte, error) {
	var buf bytes.Buffer
	if err := indentInto(&buf, raw, ""); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// CanonicalArray sorts items by the given dotted-path keys (raw-bytes
// tiebreak, so the order is total) and pretty-prints them. The input slice is
// not modified. An empty section yields "[]".
func CanonicalArray(items []json.RawMessage, keys ...string) ([]byte, error) {
	sorted := make([]json.RawMessage, len(items))
	copy(sorted, items)
	sort.SliceStable(sorted, func(a, b int) bool {
		for _, k := range keys {
			ka, kb := sortKey(sorted[a], k), sortKey(sorted[b], k)
			if ka != kb {
				return ka < kb
			}
		}
		return bytes.Compare(sorted[a], sorted[b]) < 0
	})

	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, item := range sorted {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString("\n  ")
		if err := indentInto(&buf, item, "  "); err != nil {
			return nil, err
		}
	}
	if len(sorted) > 0 {
		buf.WriteByte('\n')
	}
	buf.WriteString("]\n")
	return buf.Bytes(), nil
}

// SplitHistoryByYear groups history items by the UTC year of watched_at.
// Items with a missing or unparsable timestamp land in "unknown".
func SplitHistoryByYear(items []json.RawMessage) map[string][]json.RawMessage {
	years := make(map[string][]json.RawMessage)
	for _, item := range items {
		year := "unknown"
		if ts, err := time.Parse(time.RFC3339, StrField(item, "watched_at")); err == nil {
			year = fmt.Sprintf("%04d", ts.UTC().Year())
		}
		years[year] = append(years[year], item)
	}
	return years
}

// FlattenTimes flattens /sync/last_activities into dotted keys, keeping only
// values that parse as timestamps.
func FlattenTimes(raw json.RawMessage) map[string]time.Time {
	out := make(map[string]time.Time)
	var walk func(prefix string, raw json.RawMessage)
	walk = func(prefix string, raw json.RawMessage) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return
		}
		for k, v := range m {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			var s string
			if json.Unmarshal(v, &s) == nil {
				if ts, err := time.Parse(time.RFC3339, s); err == nil {
					out[key] = ts
				}
				continue
			}
			walk(key, v)
		}
	}
	walk("", raw)
	return out
}

// MaxTime returns the latest of the given activity timestamps, or fallback if
// none is known.
func MaxTime(times map[string]time.Time, paths []string, fallback time.Time) time.Time {
	best := time.Time{}
	for _, p := range paths {
		if ts, ok := times[p]; ok && ts.After(best) {
			best = ts
		}
	}
	if best.IsZero() {
		return fallback
	}
	return best
}
