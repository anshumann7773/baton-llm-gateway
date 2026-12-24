// Baton is a gateway for language models. Clients speak to it as they would to
// OpenAI or Anthropic, and it finds a provider that can answer.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"

	"github.com/anshumann7773/baton-llm-gateway/internal/config"
	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/server"
	"github.com/anshumann7773/baton-llm-gateway/internal/telemetry"
)

const usage = `Usage:
  baton [-config baton.yaml]        run the gateway
  baton check [-config baton.yaml]  check the configuration
  baton key                         make a new key`

func main() {
	path := flag.String("config", "baton.yaml", "the configuration file")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	command := flag.Arg(0)
	if command != "" { // options may come after it too
		flag.CommandLine.Parse(flag.Args()[1:])
	}
	var err error
	switch command {
	case "":
		err = serve(*path)
	case "check":
		if _, err = load(*path); err == nil {
			fmt.Println(*path, "is fine")
		}
	case "key":
		key := "baton-" + strings.ToLower(rand.Text())
		fmt.Printf("key:    %s\nsha256: %s\n\nGive the key to its user and put the hash into the configuration.\n", key, server.Hash(key))
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func load(path string) (*server.Server, error) {
	c, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	return server.New(c, limits.NewMemory())
}

func serve(path string) error {
	c, err := config.Load(path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var store limits.Store = limits.NewMemory()
	if c.Redis != "" {
		options, err := redis.ParseURL(string(c.Redis))
		if err != nil {
			return fmt.Errorf("redis: %w", err)
		}
		logging.Disable() // each failed request is in the gateway's own log
		client := redis.NewClient(options)
		defer client.Close()
		store = limits.NewRedis(client, "baton")
	} else {
		slog.Warn("no Redis configured: limits are kept in memory and forgotten at the next start")
	}
	gateway, err := server.New(c, store)
	if err != nil {
		return err
	}
	flush, err := telemetry.Start(ctx)
	if err != nil {
		return err
	}

	web := &http.Server{Addr: c.Listen, Handler: gateway.Handler(), ReadHeaderTimeout: 10 * time.Second}
	web.RegisterOnShutdown(gateway.CloseConsoles)
	failed := make(chan error, 1)
	go func() { failed <- web.ListenAndServe() }()
	slog.Info("ready", "address", c.Listen)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	slog.Info("stopping when the running answers are complete")
	stop() // a second Ctrl+C stops at once
	last, cancel := context.WithTimeout(context.Background(), c.Timeouts.Total)
	defer cancel()
	return errors.Join(web.Shutdown(last), flush(last))
}
