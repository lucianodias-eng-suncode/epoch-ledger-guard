// Command flaky-bank is a pretend downstream for the tutorial: every third
// payment is booked and then the answer is "lost", which is the failure the
// guard exists to handle.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:9000", "address")
	flag.Parse()
	var mu sync.Mutex
	booked := map[string]int{}
	requests := 0

	mux := http.NewServeMux()
	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		booked[key]++
		requests++
		lose := requests%3 == 1
		times := booked[key]
		mu.Unlock()
		safe := strings.ReplaceAll(strings.ReplaceAll(key, "\n", ""), "\r", "")
		log.Printf("booked %q (times: %d, answer lost: %t)", safe, times, lose)
		if lose {
			panic(http.ErrAbortHandler) // close the connection without answering
		}
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"applied": booked[r.URL.Query().Get("key")] > 0})
	})
	mux.HandleFunc("GET /booked", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(booked)
	})
	log.Printf("flaky bank on %s", *addr)
	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}
