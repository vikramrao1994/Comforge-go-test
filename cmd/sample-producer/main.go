// Command sample-producer sends signed demo webhooks to a HookRelay source.
//
//	sample-producer -url http://localhost:8080/in/<token> -secret whsec_… [-n 10] [-interval 500ms] [-mode hookrelay|hmac_sha256|none]
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
)

var types = []string{"order.created", "order.paid", "order.shipped", "customer.updated", "invoice.finalized", "refund.created"}

func main() {
	url := flag.String("url", os.Getenv("PRODUCER_URL"), "source ingestion URL")
	secret := flag.String("secret", os.Getenv("PRODUCER_SECRET"), "source signing secret")
	n := flag.Int("n", 10, "number of events to send")
	interval := flag.Duration("interval", 300*time.Millisecond, "delay between events")
	mode := flag.String("mode", "hookrelay", "signature mode: hookrelay, hmac_sha256 or none")
	header := flag.String("header", "X-HookRelay-Signature", "signature header name")
	dup := flag.Bool("duplicate", false, "send each event twice with the same idempotency key")
	flag.Parse()
	if *url == "" {
		fmt.Fprintln(os.Stderr, "usage: sample-producer -url URL -secret SECRET [-n N]")
		os.Exit(2)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	for i := 0; i < *n; i++ {
		id := randHex(6)
		typ := types[randInt(len(types))]
		body, _ := json.Marshal(map[string]any{
			"id": "evt_demo_" + id, "type": typ, "created": time.Now().Unix(),
			"data": map[string]any{"object_id": "obj_" + id, "amount": 500 + randInt(50000), "currency": "eur"},
		})
		key := typ + "-" + id
		sends := 1
		if *dup {
			sends = 2
		}
		for s := 0; s < sends; s++ {
			req, _ := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			switch *mode {
			case "hookrelay":
				req.Header.Set(*header, signature.Sign([]byte(*secret), body, time.Now()))
			case "hmac_sha256":
				req.Header.Set(*header, "sha256="+signature.HexMAC([]byte(*secret), body))
			}
			resp, err := client.Do(req)
			if err != nil {
				fmt.Fprintln(os.Stderr, "send failed:", err)
				continue
			}
			out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			fmt.Printf("%-18s %d %s\n", typ, resp.StatusCode, bytes.TrimSpace(out))
		}
		time.Sleep(*interval)
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randInt(n int) int {
	v, _ := rand.Int(rand.Reader, big.NewInt(int64(n)))
	return int(v.Int64())
}
