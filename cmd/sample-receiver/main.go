// Command sample-receiver is a demo webhook destination. It verifies
// HookRelay's outbound signature, deduplicates by event ID (as consumers of an
// at-least-once system should), and can simulate failures.
//
//	PORT                         listen port (default 9000)
//	RECEIVER_SECRET              destination signing secret (whsec_…); verification is skipped if unset
//	RECEIVER_FAIL_RATE           fraction of requests answered with 503 (0–1, default 0)
//
// Paths: any path accepts webhooks; /fail always returns 500; /slow sleeps 15s.
package main

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	port := envOr("PORT", "9000")
	secret := os.Getenv("RECEIVER_SECRET")
	failRate, _ := strconv.ParseFloat(os.Getenv("RECEIVER_FAIL_RATE"), 64)

	var mu sync.Mutex
	seen := map[string]bool{}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		eventID := r.Header.Get("X-HookRelay-Event-Id")
		attrs := []any{"path", r.URL.Path, "event_id", eventID, "delivery_id", r.Header.Get("X-HookRelay-Delivery-Id"),
			"attempt", r.Header.Get("X-HookRelay-Attempt"), "bytes", len(body)}

		if secret != "" {
			if err := signature.VerifyTimestamped(r.Header.Get("X-HookRelay-Signature"), body, time.Now(), 5*time.Minute, []byte(secret)); err != nil {
				log.Warn("rejected: bad signature", append(attrs, "error", err)...)
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
		}
		switch r.URL.Path {
		case "/fail":
			log.Info("simulating failure", attrs...)
			http.Error(w, `{"error":"simulated outage"}`, http.StatusInternalServerError)
			return
		case "/slow":
			time.Sleep(15 * time.Second)
		}
		if failRate > 0 && randFloat() < failRate {
			log.Info("simulating transient failure", attrs...)
			w.Header().Set("Retry-After", "5")
			http.Error(w, `{"error":"temporarily unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		dup := seen[eventID]
		seen[eventID] = true
		mu.Unlock()
		if dup {
			log.Info("duplicate delivery ignored (at-least-once)", attrs...)
		} else {
			log.Info("webhook received", attrs...)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"received":true,"duplicate":%t}`, dup)
	})
	log.Info("sample receiver listening", "port", port, "verify_signatures", secret != "", "fail_rate", failRate)
	srv := &http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func randFloat() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
