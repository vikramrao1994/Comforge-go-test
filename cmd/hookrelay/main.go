// Command hookrelay runs the HookRelay server and its operational tasks.
//
//	hookrelay [serve]          run the HTTP server and delivery workers
//	hookrelay migrate          apply database migrations and exit
//	hookrelay user create      create a user (password from HOOKRELAY_NEW_PASSWORD or stdin)
//	hookrelay healthcheck      exit 0 if the local server is healthy (container HEALTHCHECK)
//	hookrelay demo             create demo sources/destinations and send sample webhooks
//	hookrelay gen-key          print a new random encryption key
//	hookrelay version          print the version
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/app"
	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "hookrelay:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve()
	case "migrate":
		return migrate()
	case "user":
		return user(args)
	case "demo":
		return demo(args)
	case "healthcheck":
		return healthcheck()
	case "gen-key":
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(k))
		return nil
	case "version", "--version", "-v":
		fmt.Println(app.Version)
		return nil
	case "help", "--help", "-h":
		fmt.Println(`usage: hookrelay [serve | migrate | user create | demo | healthcheck | gen-key | version]
Configuration is read from HOOKRELAY_* environment variables (see docs/configuration.md).`)
		return nil
	}
	return fmt.Errorf("unknown command %q (try: hookrelay help)", cmd)
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := app.LogToStderr(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	a, err := connectWithRetry(startCtx, func(ctx context.Context) (*app.App, error) {
		return app.New(ctx, cfg, log, app.Options{})
	}, log.Warn)
	cancel()
	if err != nil {
		return err
	}
	return a.Run(ctx)
}

// connectWithRetry tolerates PostgreSQL still starting (common with Compose).
func connectWithRetry[T any](ctx context.Context, fn func(context.Context) (T, error), warn func(string, ...any)) (T, error) {
	delay := time.Second
	for {
		v, err := fn(ctx)
		if err == nil {
			return v, nil
		}
		if ctx.Err() != nil || !strings.Contains(err.Error(), "connect") {
			return v, err
		}
		warn("database not reachable yet; retrying", "error", err, "retry_in", delay)
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(delay):
		}
		delay = min(delay*2, 10*time.Second)
	}
}

func migrate() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := app.LogToStderr(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	st, err := connectWithRetry(ctx, func(ctx context.Context) (*store.Store, error) {
		return store.Open(ctx, cfg.DatabaseURL, store.Options{MaxConns: 2})
	}, log.Warn)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx, log); err != nil {
		return err
	}
	log.Info("database schema is up to date")
	return nil
}

func user(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: hookrelay user create --email EMAIL [--name NAME] [--role admin|viewer]")
	}
	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	email := fs.String("email", "", "email address (required)")
	name := fs.String("name", "", "display name")
	role := fs.String("role", "admin", "admin or viewer")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	pw := os.Getenv("HOOKRELAY_NEW_PASSWORD")
	if pw == "" {
		fmt.Fprint(os.Stderr, "Password (min 12 characters): ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return errors.New("no password provided (set HOOKRELAY_NEW_PASSWORD or pipe it on stdin)")
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	cfg.AutoMigrate = true
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a, err := app.New(ctx, cfg, app.LogToStderr(cfg), app.Options{})
	if err != nil {
		return err
	}
	defer a.Close()
	u, err := a.Service.CreateUserCLI(ctx, service.UserInput{Email: *email, Name: *name, Role: domain.Role(*role), Password: pw})
	if err != nil {
		return err
	}
	fmt.Printf("created %s user %s (id %d)\n", u.Role, u.Email, u.ID)
	return nil
}

func healthcheck() error {
	addr := os.Getenv("HOOKRELAY_HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: HTTP %d", resp.StatusCode)
	}
	return nil
}
