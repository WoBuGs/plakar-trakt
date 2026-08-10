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
	"log"
	"net/http"
	"os"

	"github.com/wobugs/plakar-trakt/e2e/mocktrakt"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8099", "listen address")
	postLog := flag.String("post-log", "", "append received POST bodies to this file as JSON lines")
	flag.Parse()

	handler := mocktrakt.Handler(func(urlPath, body string) {
		line, _ := json.Marshal(map[string]string{"path": urlPath, "body": body})
		if *postLog == "" {
			log.Printf("POST %s", line)
			return
		}
		f, err := os.OpenFile(*postLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			log.Print(err)
			return
		}
		defer f.Close()
		fmt.Fprintf(f, "%s\n", line)
	})

	log.Printf("mock Trakt API on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, handler))
}
