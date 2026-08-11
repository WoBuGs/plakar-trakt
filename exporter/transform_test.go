package exporter

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRoute(t *testing.T) {
	cases := []struct {
		path string
		kind routeKind
		arg  string
	}{
		{"/sync/history/2019.json", kindHistory, ""},
		{"/snap-base/sync/history/unknown.json", kindHistory, ""},
		{"/sync/ratings.json", kindRatings, ""},
		{"/sync/watchlist.json", kindWatchlist, ""},
		{"/sync/favorites.json", kindFavorites, ""},
		{"/sync/collection/movies.json", kindCollection, "movies"},
		{"/sync/collection/shows.json", kindCollection, "shows"},
		{"/lists/best/list.json", kindListMeta, "best"},
		{"/lists/best/items.json", kindListItems, "best"},
		{"/prefix/lists/best/items.json", kindListItems, "best"},
		// read-only or unknown → skipped
		{"/settings.json", kindSkip, ""},
		{"/stats.json", kindSkip, ""},
		{"/sync/watched/movies.json", kindSkip, ""},
		{"/sync/playback.json", kindSkip, ""},
		{"/social/followers.json", kindSkip, ""},
		{"/hidden/calendar.json", kindSkip, ""},
		{"/comments.json", kindSkip, ""},
		{"/likes.json", kindSkip, ""},
		{"/notes.json", kindSkip, ""},
		{"/last_activities.json", kindSkip, ""},
		{"/lists", kindSkip, ""},
		{"/something/else.txt", kindSkip, ""},
	}
	for _, c := range cases {
		kind, arg := route(c.path)
		if kind != c.kind || arg != c.arg {
			t.Errorf("route(%q) = (%v, %q), want (%v, %q)", c.path, kind, arg, c.kind, c.arg)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHistoryEntry(t *testing.T) {
	item := json.RawMessage(`{"id":300,"watched_at":"2026-02-01T20:00:00.000Z","action":"watch","type":"movie","movie":{"title":"Heat","ids":{"trakt":3,"slug":"heat-1995"}}}`)
	plural, e, err := historyEntry(item)
	if err != nil {
		t.Fatal(err)
	}
	if plural != "movies" {
		t.Errorf("plural = %s", plural)
	}
	want := `{"ids":{"trakt":3,"slug":"heat-1995"},"watched_at":"2026-02-01T20:00:00.000Z"}`
	if got := mustJSON(t, e); got != want {
		t.Errorf("entry = %s, want %s", got, want)
	}
}

func TestRatingEntryEpisode(t *testing.T) {
	item := json.RawMessage(`{"rated_at":"2026-05-01T00:00:00.000Z","rating":8,"type":"episode","episode":{"ids":{"trakt":42}},"show":{"ids":{"trakt":7}}}`)
	plural, e, err := ratingEntry(item)
	if err != nil {
		t.Fatal(err)
	}
	if plural != "episodes" {
		t.Errorf("plural = %s", plural)
	}
	if string(e["ids"]) != `{"trakt":42}` || string(e["rating"]) != "8" {
		t.Errorf("entry = %s", mustJSON(t, e))
	}
}

func TestListedEntryDropsNullNotes(t *testing.T) {
	item := json.RawMessage(`{"rank":1,"id":13,"listed_at":"2026-03-03T00:00:00.000Z","notes":null,"type":"movie","movie":{"ids":{"trakt":12}}}`)
	_, e, err := listedEntry(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e["notes"]; ok {
		t.Errorf("null notes should be dropped: %s", mustJSON(t, e))
	}
	if _, ok := e["rank"]; ok {
		t.Errorf("rank is not restorable and must not be sent: %s", mustJSON(t, e))
	}
}

func TestCollectionEntryShowKeepsSeasons(t *testing.T) {
	item := json.RawMessage(`{"last_collected_at":"2026-01-01T00:00:00.000Z","show":{"ids":{"trakt":7}},"seasons":[{"number":1,"episodes":[{"number":2,"collected_at":"2026-01-01T00:00:00.000Z"}]}]}`)
	plural, e, err := collectionEntry(item, "shows")
	if err != nil {
		t.Fatal(err)
	}
	if plural != "shows" || string(e["ids"]) != `{"trakt":7}` {
		t.Errorf("entry = %s", mustJSON(t, e))
	}
	if _, ok := e["seasons"]; !ok {
		t.Errorf("seasons tree must be carried: %s", mustJSON(t, e))
	}
}

func TestUnsupportedTypeFails(t *testing.T) {
	if _, _, err := historyEntry(json.RawMessage(`{"type":"person","person":{"ids":{"trakt":1}}}`)); err == nil {
		t.Error("expected an error for unsupported item type")
	}
}

func TestFlatAndBuildBodyRoundtrip(t *testing.T) {
	b := batch{}
	for i := range 3 {
		b.add("movies", entry{"n": json.RawMessage(fmt.Sprint(i))}, "")
	}
	b.add("episodes", entry{"n": json.RawMessage(`9999`)}, "")

	items := b.flat()
	if len(items) != 4 {
		t.Fatalf("flat has %d items, want 4", len(items))
	}
	// Movies come first (fixed type order), snapshot order preserved within.
	if items[0].plural != "movies" || string(items[0].e["n"]) != "0" || items[3].plural != "episodes" {
		t.Errorf("flat order wrong: %+v", items)
	}
	body := buildBody(items[1:3])
	if len(body["movies"]) != 2 || len(body["episodes"]) != 0 {
		t.Errorf("buildBody = %v", body)
	}
}

func TestNewestFirst(t *testing.T) {
	items := []typedItem{
		{"movies", entry{"n": json.RawMessage(`1`)}, "2019-06-05T21:00:00.000Z"},
		{"movies", entry{"n": json.RawMessage(`2`)}, "2026-02-01T20:00:00.000Z"},
		{"movies", entry{"n": json.RawMessage(`3`)}, ""}, // undated sinks last
		{"movies", entry{"n": json.RawMessage(`4`)}, "2022-01-01T00:00:00.000Z"},
	}
	var got []string
	for _, it := range newestFirst(items) {
		got = append(got, string(it.e["n"]))
	}
	if fmt.Sprint(got) != "[2 4 1 3]" {
		t.Errorf("newestFirst order = %v, want [2 4 1 3]", got)
	}
}

func TestListCreateBody(t *testing.T) {
	meta := json.RawMessage(`{"name":"Heists","description":"d","privacy":"private","display_numbers":true,"allow_comments":false,"sort_by":"rank","sort_how":"asc","item_count":3,"ids":{"trakt":42,"slug":"heists"}}`)
	body, err := listCreateBody(meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := body["ids"]; ok {
		t.Errorf("ids must not be sent on create: %s", mustJSON(t, body))
	}
	if _, ok := body["item_count"]; ok {
		t.Errorf("read-only fields must not be sent: %s", mustJSON(t, body))
	}
	if string(body["name"]) != `"Heists"` || string(body["privacy"]) != `"private"` {
		t.Errorf("body = %s", mustJSON(t, body))
	}
}
