package exporter

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/wobugs/plakar-trakt/trakt"
)

// The restore direction: snapshot files are routed by path suffix (plakar may
// hand out pathnames with a base prefix), their GET-shaped items transformed
// into the bodies Trakt's write endpoints accept. Restores are additive:
// Trakt's sync endpoints only ever add.

// routeKind classifies a snapshot pathname.
type routeKind int

const (
	kindSkip routeKind = iota
	kindHistory
	kindCollection // arg: movies|shows
	kindRatings
	kindWatchlist
	kindFavorites
	kindListMeta  // arg: slug
	kindListItems // arg: slug
)

// route classifies pathname by its trailing segments.
func route(pathname string) (routeKind, string) {
	p := path.Clean("/" + pathname)
	segs := strings.Split(strings.Trim(p, "/"), "/")
	n := len(segs)
	if n == 0 || !strings.HasSuffix(segs[n-1], ".json") {
		return kindSkip, ""
	}
	last := segs[n-1]

	if n >= 2 {
		switch segs[n-2] {
		case "sync":
			switch last {
			case "ratings.json":
				return kindRatings, ""
			case "watchlist.json":
				return kindWatchlist, ""
			case "favorites.json":
				return kindFavorites, ""
			}
		case "history":
			if n >= 3 && segs[n-3] == "sync" {
				return kindHistory, ""
			}
		case "collection":
			if n >= 3 && segs[n-3] == "sync" && (last == "movies.json" || last == "shows.json") {
				return kindCollection, strings.TrimSuffix(last, ".json")
			}
		}
	}
	if n >= 3 && segs[n-3] == "lists" {
		switch last {
		case "list.json":
			return kindListMeta, segs[n-2]
		case "items.json":
			return kindListItems, segs[n-2]
		}
	}
	return kindSkip, ""
}

// typePlural maps a GET item "type" to the plural key of POST bodies.
var typePlural = map[string]string{
	"movie":   "movies",
	"show":    "shows",
	"season":  "seasons",
	"episode": "episodes",
}

// entry is one item of a POST body, e.g. {"watched_at": ..., "ids": {...}}.
type entry map[string]json.RawMessage

// batch accumulates entries for one sync endpoint, keyed by plural type.
type batch map[string][]typedItem

func (b batch) add(plural string, e entry, ts string) {
	b[plural] = append(b[plural], typedItem{plural, e, ts})
}

func (b batch) size() int {
	n := 0
	for _, items := range b {
		n += len(items)
	}
	return n
}

// quotaTimestamp names the GET-item field that dates an item for the
// newest-first quota priority; endpoints absent here are rank-ordered.
var quotaTimestamp = map[routeKind]string{
	kindHistory: "watched_at",
	kindRatings: "rated_at",
}

// collectionTimestamp returns the field dating a collection item.
func collectionTimestamp(kind string) string {
	if kind == "shows" {
		return "last_collected_at"
	}
	return "collected_at"
}

// typedItem is one POST-body entry with its plural type key, kept flat so
// batches can be split at arbitrary boundaries (free-tier cap filling). ts is
// the item's timestamp used only to prioritize under a quota — never sent.
type typedItem struct {
	plural string
	e      entry
	ts     string
}

// flat returns the batch as an ordered list (snapshot order within each type).
func (b batch) flat() []typedItem {
	var out []typedItem
	for _, plural := range []string{"movies", "shows", "seasons", "episodes"} {
		out = append(out, b[plural]...)
	}
	return out
}

// newestFirst reorders items so the most recent timestamps come first (stable;
// items without a timestamp sink to the end). Used for the timestamped
// endpoints so that under a free-tier quota the recent profile survives —
// rank-ordered data (watchlist, favorites, lists) is never passed through it.
func newestFirst(items []typedItem) []typedItem {
	out := make([]typedItem, len(items))
	copy(out, items)
	sort.SliceStable(out, func(a, b int) bool { return out[a].ts > out[b].ts })
	return out
}

// buildBody groups a slice of typed items back into a POST body.
func buildBody(items []typedItem) map[string][]entry {
	body := map[string][]entry{}
	for _, it := range items {
		body[it.plural] = append(body[it.plural], it.e)
	}
	return body
}

// pick copies the given fields of a GET item, dropping absent ones.
func pick(item json.RawMessage, fields ...string) (entry, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(item, &m); err != nil {
		return nil, err
	}
	e := entry{}
	for _, f := range fields {
		if v, ok := m[f]; ok && string(v) != "null" {
			e[f] = v
		}
	}
	return e, nil
}

// idsOf extracts <type>.ids of a typed GET item.
func idsOf(item json.RawMessage, typ string) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(item, &m); err != nil {
		return nil, err
	}
	obj, ok := m[typ]
	if !ok {
		return nil, fmt.Errorf("item of type %q has no %q object", typ, typ)
	}
	var inner map[string]json.RawMessage
	if err := json.Unmarshal(obj, &inner); err != nil {
		return nil, err
	}
	ids, ok := inner["ids"]
	if !ok {
		return nil, fmt.Errorf("item of type %q has no ids", typ)
	}
	return ids, nil
}

// typedEntry transforms one GET item carrying a "type" field into a POST
// entry: the listed extra fields plus the ids of the typed media object.
func typedEntry(item json.RawMessage, extra ...string) (string, entry, error) {
	typ := trakt.StrField(item, "type")
	plural, ok := typePlural[typ]
	if !ok {
		return "", nil, fmt.Errorf("unsupported item type %q", typ)
	}
	e, err := pick(item, extra...)
	if err != nil {
		return "", nil, err
	}
	ids, err := idsOf(item, typ)
	if err != nil {
		return "", nil, err
	}
	e["ids"] = ids
	return plural, e, nil
}

// historyEntry: {watched_at, ids} → POST /sync/history.
func historyEntry(item json.RawMessage) (string, entry, error) {
	return typedEntry(item, "watched_at")
}

// ratingEntry: {rated_at, rating, ids} → POST /sync/ratings.
func ratingEntry(item json.RawMessage) (string, entry, error) {
	return typedEntry(item, "rated_at", "rating")
}

// listedEntry: {listed_at, notes, ids} → POST /sync/watchlist, /sync/favorites
// and list items. The rank cannot be restored through bulk add.
func listedEntry(item json.RawMessage) (string, entry, error) {
	return typedEntry(item, "listed_at", "notes")
}

// collectionEntry transforms one /sync/collection/{movies,shows} item.
// Movies carry collected_at; shows carry their seasons tree verbatim, which
// POST /sync/collection accepts as-is.
func collectionEntry(item json.RawMessage, kind string) (string, entry, error) {
	switch kind {
	case "movies":
		e, err := pick(item, "collected_at")
		if err != nil {
			return "", nil, err
		}
		ids, err := idsOf(item, "movie")
		if err != nil {
			return "", nil, err
		}
		e["ids"] = ids
		return "movies", e, nil
	case "shows":
		e, err := pick(item, "seasons")
		if err != nil {
			return "", nil, err
		}
		ids, err := idsOf(item, "show")
		if err != nil {
			return "", nil, err
		}
		e["ids"] = ids
		return "shows", e, nil
	default:
		return "", nil, fmt.Errorf("unknown collection kind %q", kind)
	}
}

// listCreateBody extracts the writable fields of a saved list.json for
// POST /users/me/lists.
func listCreateBody(meta json.RawMessage) (map[string]json.RawMessage, error) {
	body, err := pick(meta, "name", "description", "privacy", "display_numbers", "allow_comments", "sort_by", "sort_how")
	if err != nil {
		return nil, err
	}
	if _, ok := body["name"]; !ok {
		return nil, fmt.Errorf("list.json has no name")
	}
	return map[string]json.RawMessage(body), nil
}
