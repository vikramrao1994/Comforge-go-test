package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/app"
	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
)

// demo creates demonstration sources and destinations (if missing) and sends
// signed webhooks through the real ingestion endpoint of a running server.
func demo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	receiver := fs.String("receiver", envOr("HOOKRELAY_DEMO_RECEIVER_URL", "http://receiver:9000"), "base URL of the sample receiver")
	n := fs.Int("events", 25, "number of events to send")
	server := fs.String("server", "", "URL of the running HookRelay server (default: local HTTP address)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a, err := app.New(ctx, cfg, app.LogToStderr(cfg), app.Options{})
	if err != nil {
		return err
	}
	defer a.Close()
	svc := a.Service
	operator := &domain.Principal{Role: domain.RoleAdmin} // trusted CLI context

	ensureDest := func(name, url string, retry domain.RetryPolicy) (int64, error) {
		list, err := svc.ListDestinations(ctx, operator, name)
		if err != nil {
			return 0, err
		}
		for _, d := range list {
			if d.Name == name {
				return d.ID, nil
			}
		}
		d, err := svc.CreateDestination(ctx, operator, domain.DestinationInput{Name: name, URL: url, Enabled: true,
			Timeout: 5 * time.Second, Retry: retry, Description: "Created by `hookrelay demo`."})
		if err != nil {
			return 0, fmt.Errorf("create %s: %w (is the receiver's network in HOOKRELAY_SSRF_ALLOW_CIDRS?)", name, err)
		}
		return d.ID, nil
	}
	base := strings.TrimRight(*receiver, "/")
	ok, err := ensureDest("Demo receiver", base+"/webhooks", domain.DefaultRetryPolicy)
	if err != nil {
		return err
	}
	flaky, err := ensureDest("Demo flaky receiver", base+"/fail",
		domain.RetryPolicy{MaxAttempts: 3, InitialBackoff: 2 * time.Second, MaxBackoff: 10 * time.Second})
	if err != nil {
		return err
	}

	// A fresh source each run, so its one-time secret is available to sign with.
	src, err := svc.CreateSource(ctx, operator, domain.SourceInput{
		Name: "Demo shop " + time.Now().Format("15:04:05"), Enabled: true,
		Description: "Created by `hookrelay demo`.", DestinationIDs: []int64{ok, flaky},
	})
	if err != nil {
		return err
	}
	target := *server
	if target == "" {
		addr := cfg.HTTPAddr
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		target = "http://" + addr
	}
	url := strings.TrimRight(target, "/") + "/in/" + src.IngestToken
	fmt.Printf("Source:        %s\nIngestion URL: %s\nSecret:        %s\n\n", src.Name, svc.IngestURL(src.Source), src.Secret)

	client := &http.Client{Timeout: 10 * time.Second}
	types := []string{"order.created", "order.paid", "order.shipped", "customer.updated", "invoice.finalized"}
	for i := 0; i < *n; i++ {
		typ := types[i%len(types)]
		body, _ := json.Marshal(map[string]any{"type": typ, "id": fmt.Sprintf("demo_%d_%d", time.Now().Unix(), i),
			"data": map[string]any{"amount": 1000 + i*137, "currency": "eur"}})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", fmt.Sprintf("%s-%d-%d", typ, time.Now().Unix(), i))
		req.Header.Set(src.SignatureHeader, signature.Sign([]byte(src.Secret), body, time.Now()))
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("send to %s: %w (is the server running?)", url, err)
		}
		out, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		fmt.Printf("%-18s HTTP %d %s\n", typ, resp.StatusCode, bytes.TrimSpace(out))
		time.Sleep(150 * time.Millisecond)
	}
	fmt.Printf("\nSent %d events. Open %s to watch deliveries (the flaky receiver fails on purpose).\n", *n, cfg.BaseURL)
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
