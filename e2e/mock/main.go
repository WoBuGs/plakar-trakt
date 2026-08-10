// Command mock runs a tiny fake Trakt API for end-to-end tests of the
// packaged plugins against a real plakar binary:
//
//	go run ./e2e/mock -addr 127.0.0.1:8099
//	plakar source add e2eTrakt trakt://me token_file=... api_url=http://127.0.0.1:8099
//
// Received write calls (POSTs) are logged as JSON lines to -post-log so a
// restore run can be asserted on.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

var fixtures = map[string]string{
	"/users/settings":       `{"user":{"username":"e2e-user","ids":{"slug":"e2e-user"}}}`,
	"/users/me/stats":       `{"movies":{"plays":2},"episodes":{"plays":1}}`,
	"/sync/last_activities": `{"all":"2026-08-01T10:00:00.000Z","movies":{"watched_at":"2026-07-30T10:00:00.000Z"},"episodes":{"watched_at":"2026-07-20T10:00:00.000Z"},"lists":{"updated_at":"2026-06-01T00:00:00.000Z"}}`,
	"/sync/history": `[{"id":300,"watched_at":"2026-02-01T20:00:00.000Z","action":"watch","type":"movie","movie":{"title":"Heat","year":1995,"ids":{"trakt":3,"slug":"heat-1995"}}},
		{"id":200,"watched_at":"2019-06-05T21:00:00.000Z","action":"watch","type":"movie","movie":{"title":"Ronin","year":1998,"ids":{"trakt":2,"slug":"ronin-1998"}}}]`,
	"/sync/ratings":            `[{"rated_at":"2026-05-01T00:00:00.000Z","rating":9,"type":"movie","movie":{"title":"Heat","year":1995,"ids":{"trakt":3,"slug":"heat-1995"}}}]`,
	"/sync/watchlist":          `[{"rank":1,"id":13,"listed_at":"2026-03-03T00:00:00.000Z","notes":null,"type":"movie","movie":{"title":"Le Samouraï","year":1967,"ids":{"trakt":12,"slug":"le-samourai-1967"}}}]`,
	"/users/me/lists":          `[{"name":"Heists","description":"the good ones","privacy":"private","display_numbers":true,"allow_comments":false,"sort_by":"rank","sort_how":"asc","ids":{"trakt":42,"slug":"heists"}}]`,
	"/users/me/lists/42/items": `[{"rank":1,"id":9,"listed_at":"2026-01-01T00:00:00.000Z","type":"movie","movie":{"title":"Heat","year":1995,"ids":{"trakt":3,"slug":"heat-1995"}}}]`,
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8099", "listen address")
	postLog := flag.String("post-log", "", "append received POST bodies to this file as JSON lines")
	flag.Parse()

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			logPost(*postLog, r.URL.Path, body)
			switch r.URL.Path {
			case "/oauth/token":
				json.NewEncoder(w).Encode(map[string]any{
					"access_token": "e2e-access", "token_type": "bearer",
					"expires_in": 604800, "refresh_token": "e2e-refresh",
					"scope": "public", "created_at": time.Now().Unix(),
				})
			case "/users/me/lists":
				fmt.Fprint(w, `{"name":"Heists","ids":{"trakt":42,"slug":"heists"}}`)
			default:
				fmt.Fprint(w, `{"added":{}}`)
			}
			return
		}
		if body, ok := fixtures[r.URL.Path]; ok {
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `[]`)
	})

	log.Printf("mock Trakt API on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

func logPost(path, urlPath string, body []byte) {
	line, _ := json.Marshal(map[string]string{"path": urlPath, "body": string(body)})
	if path == "" {
		log.Printf("POST %s", line)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Print(err)
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\n", line)
}
