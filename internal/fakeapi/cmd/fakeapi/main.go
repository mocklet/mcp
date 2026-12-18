// Command fakeapi serves the fake Mocklet API (for the conformance job).
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"mocklet-mcp/internal/fakeapi"
)

func main() {
	addr := ":18080"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	srv := &http.Server{Addr: addr, Handler: fakeapi.Handler(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
