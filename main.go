package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type config struct {
	APIKey       string
	Stops        []StopConfig
	PollInterval time.Duration
	Port         string
}

// loadDotEnv reads KEY=VALUE pairs from path without overriding existing env vars.
func loadDotEnv(path string) error {
	f, err := os.Open(path) // #nosec G304 -- loads local .env config file
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
	return sc.Err()
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		APIKey:       strings.TrimSpace(getenv("TRANSLINK_API_KEY")),
		Port:         strings.TrimSpace(getenv("PORT")),
		PollInterval: 30 * time.Second,
	}
	if cfg.APIKey == "" {
		return cfg, fmt.Errorf("TRANSLINK_API_KEY is required")
	}

	stops, err := ParseStops(getenv("STOPS"))
	if err != nil {
		return cfg, err
	}
	cfg.Stops = stops

	if cfg.Port == "" {
		cfg.Port = "8080"
	}
	if rawPoll := strings.TrimSpace(getenv("POLL_INTERVAL")); rawPoll != "" {
		d, err := time.ParseDuration(rawPoll)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("invalid POLL_INTERVAL %q (must be a positive duration such as 30s)", rawPoll)
		}
		cfg.PollInterval = d
	}
	return cfg, nil
}

type feedFetcher interface {
	FetchFeed(ctx context.Context) (*gtfs.FeedMessage, error)
}

type departureCache struct {
	fetcher feedFetcher
	stops   []StopConfig
	now     func() time.Time

	mu      sync.RWMutex
	data    map[string]string
	payload []byte
}

func newDepartureCache(fetcher feedFetcher, stops []StopConfig) *departureCache {
	initial := make(map[string]string, len(stops)*2+2)
	for _, s := range stops {
		initial[s.Name] = "--"
		initial[s.Name+"_2"] = "--"
	}
	initial["updated_at"] = ""
	initial["status"] = "ok"

	raw, _ := json.Marshal(initial)
	return &departureCache{
		fetcher: fetcher,
		stops:   stops,
		now:     time.Now,
		data:    initial,
		payload: raw,
	}
}

func (c *departureCache) payloadBytes() []byte {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.payload
}

func (c *departureCache) pollOnce(ctx context.Context) {
	pollCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	feed, err := c.fetcher.FetchFeed(pollCtx)
	if err != nil {
		log.Printf("poll error: %v", err)
		c.markError()
		return
	}

	next := ExtractDepartures(feed, c.stops, c.now())
	raw, err := json.Marshal(next)
	if err != nil {
		log.Printf("marshal error: %v", err)
		c.markError()
		return
	}

	c.mu.Lock()
	c.data = next
	c.payload = raw
	c.mu.Unlock()
}

func (c *departureCache) markError() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data["status"] = "error"
	if raw, err := json.Marshal(c.data); err == nil {
		c.payload = raw
	}
}

func (c *departureCache) startPolling(ctx context.Context, interval time.Duration) {
	c.pollOnce(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.pollOnce(ctx)
		}
	}
}

func newHandler(cache *departureCache) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("GET /departures", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cache.payloadBytes())
	})
	return mux
}

func main() {
	if err := loadDotEnv(".env"); err != nil {
		log.Fatalf("load .env: %v", err)
	}
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	client := NewClient(cfg.APIKey)
	cache := newDepartureCache(client, cfg.Stops)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           newHandler(cache),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go cache.startPolling(ctx, cfg.PollInterval)

	go func() {
		log.Printf("translink-stats %s listening on :%s (stops=%d, poll_interval=%s)", version, cfg.Port, len(cfg.Stops), cfg.PollInterval)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
