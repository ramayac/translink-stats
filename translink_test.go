package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

func strPtr(s string) *string { return &s }
func int64Ptr(v int64) *int64 { return &v }

func TestParseStops(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []StopConfig
		wantErr bool
	}{
		{
			name: "valid multiple stops with whitespace",
			raw:  " bus_stop_a:11111 , train_station_a:22222,train_station_b:33333 ",
			want: []StopConfig{
				{Name: "bus_stop_a", StopID: "11111"},
				{Name: "train_station_a", StopID: "22222"},
				{Name: "train_station_b", StopID: "33333"},
			},
		},
		{
			name:    "empty string",
			raw:     "   ",
			wantErr: true,
		},
		{
			name:    "missing colon",
			raw:     "bus_stop_a_11111",
			wantErr: true,
		},
		{
			name:    "empty name",
			raw:     ":11111",
			wantErr: true,
		},
		{
			name:    "empty stop id",
			raw:     "bus_stop_a:",
			wantErr: true,
		},
		{
			name:    "trailing comma empty entry",
			raw:     "bus_stop_a:11111,",
			wantErr: true,
		},
		{
			name:    "duplicate stop name",
			raw:     "bus:11111,bus:22222",
			wantErr: true,
		},
		{
			name:    "reserved status key",
			raw:     "status:11111",
			wantErr: true,
		},
		{
			name:    "reserved updated_at key",
			raw:     "updated_at:11111",
			wantErr: true,
		},
		{
			name:    "collision with _2 key",
			raw:     "bus:11111,bus_2:22222",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseStops(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (result=%v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d stops, want %d", len(got), len(tc.want))
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("stop[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestFormatMinutes(t *testing.T) {
	now := int64(1700000000)
	tests := []struct {
		name    string
		depUnix int64
		want    string
	}{
		{name: "past timestamp", depUnix: now - 30, want: "Now"},
		{name: "exact now", depUnix: now, want: "Now"},
		{name: "under one minute", depUnix: now + 45, want: "Now"},
		{name: "exactly one minute", depUnix: now + 60, want: "1 min"},
		{name: "five minutes", depUnix: now + 5*60 + 20, want: "5 min"},
		{name: "seventy minutes", depUnix: now + 70*60, want: "70 min"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatMinutes(tc.depUnix, now); got != tc.want {
				t.Errorf("FormatMinutes(%d, %d) = %q, want %q", tc.depUnix, now, got, tc.want)
			}
		})
	}
}

func TestExtractDepartures(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	nowUnix := now.Unix()

	skipped := gtfs.TripUpdate_StopTimeUpdate_SKIPPED
	canceled := gtfs.TripDescriptor_CANCELED

	feed := &gtfs.FeedMessage{
		Entity: []*gtfs.FeedEntity{
			{
				Id: strPtr("trip-late"),
				TripUpdate: &gtfs.TripUpdate{
					StopTimeUpdate: []*gtfs.TripUpdate_StopTimeUpdate{
						{
							StopId:    strPtr("11111"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 12*60)},
						},
						{
							// Past departure: should be ignored
							StopId:    strPtr("11111"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix - 60)},
						},
						{
							// Equal to now: should be ignored (strictly > now)
							StopId:    strPtr("11111"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix)},
						},
					},
				},
			},
			{
				Id: strPtr("trip-soon"),
				TripUpdate: &gtfs.TripUpdate{
					StopTimeUpdate: []*gtfs.TripUpdate_StopTimeUpdate{
						{
							// Under 1 minute -> "Now"
							StopId:    strPtr("11111"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 30)},
						},
						{
							// Third departure (should be sorted after 12 min and not selected)
							StopId:    strPtr("11111"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 25*60)},
						},
						{
							// Departure is 0 -> fall back to Arrival
							StopId:    strPtr("22222"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(0)},
							Arrival:   &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 4*60)},
						},
						{
							// Skipped stop -> ignored
							StopId:               strPtr("22222"),
							ScheduleRelationship: &skipped,
							Departure:            &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 2*60)},
						},
					},
				},
			},
			{
				Id: strPtr("trip-canceled"),
				TripUpdate: &gtfs.TripUpdate{
					Trip: &gtfs.TripDescriptor{
						ScheduleRelationship: &canceled,
					},
					StopTimeUpdate: []*gtfs.TripUpdate_StopTimeUpdate{
						{
							StopId:    strPtr("33333"),
							Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(nowUnix + 3*60)},
						},
					},
				},
			},
		},
	}

	stops := []StopConfig{
		{Name: "bus_stop_a", StopID: "11111"},
		{Name: "train_station_a", StopID: "22222"},
		{Name: "train_station_b", StopID: "33333"},
	}

	got := ExtractDepartures(feed, stops, now)

	want := map[string]string{
		"bus_stop_a":        "Now",
		"bus_stop_a_2":      "12 min",
		"train_station_a":   "4 min",
		"train_station_a_2": "--",
		"train_station_b":   "--",
		"train_station_b_2": "--",
		"updated_at":        now.Format(time.RFC3339),
		"status":            "ok",
	}

	if len(got) != len(want) {
		t.Fatalf("got %d keys (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("result[%q] = %q, want %q", k, got[k], w)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("defaults and valid values", func(t *testing.T) {
		env := map[string]string{
			"TRANSLINK_API_KEY": "secret-key",
			"STOPS":             "bus:11111,train:22222",
		}
		cfg, err := loadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Port != "8080" {
			t.Errorf("Port = %q, want 8080", cfg.Port)
		}
		if cfg.PollInterval != 30*time.Second {
			t.Errorf("PollInterval = %s, want 30s", cfg.PollInterval)
		}
		if cfg.CacheTTL != 2*time.Minute {
			t.Errorf("CacheTTL = %s, want 2m", cfg.CacheTTL)
		}
		if len(cfg.Stops) != 2 {
			t.Errorf("len(Stops) = %d, want 2", len(cfg.Stops))
		}
	})

	t.Run("custom port, poll interval, and cache ttl", func(t *testing.T) {
		env := map[string]string{
			"TRANSLINK_API_KEY": "secret-key",
			"STOPS":             "bus:11111",
			"PORT":              "9090",
			"POLL_INTERVAL":     "45s",
			"CACHE_TTL":         "3m",
		}
		cfg, err := loadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Port != "9090" {
			t.Errorf("Port = %q, want 9090", cfg.Port)
		}
		if cfg.PollInterval != 45*time.Second {
			t.Errorf("PollInterval = %s, want 45s", cfg.PollInterval)
		}
		if cfg.CacheTTL != 3*time.Minute {
			t.Errorf("CacheTTL = %s, want 3m", cfg.CacheTTL)
		}
	})

	t.Run("missing API key", func(t *testing.T) {
		env := map[string]string{"STOPS": "bus:11111"}
		if _, err := loadConfig(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for missing TRANSLINK_API_KEY")
		}
	})

	t.Run("invalid poll interval", func(t *testing.T) {
		env := map[string]string{
			"TRANSLINK_API_KEY": "secret-key",
			"STOPS":             "bus:11111",
			"POLL_INTERVAL":     "-5s",
		}
		if _, err := loadConfig(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for non-positive POLL_INTERVAL")
		}
	})

	t.Run("invalid cache ttl", func(t *testing.T) {
		env := map[string]string{
			"TRANSLINK_API_KEY": "secret-key",
			"STOPS":             "bus:11111",
			"CACHE_TTL":         "0s",
		}
		if _, err := loadConfig(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for non-positive CACHE_TTL")
		}
	})
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	content := "# comment\nTRANSLINK_TEST_A=from_file\nTRANSLINK_TEST_B=\"quoted\"\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TRANSLINK_TEST_A", "already_set")
	t.Setenv("TRANSLINK_TEST_B", "")

	if err := loadDotEnv(envFile); err != nil {
		t.Fatalf("loadDotEnv: %v", err)
	}
	if got := os.Getenv("TRANSLINK_TEST_A"); got != "already_set" {
		t.Errorf("existing env var overwritten: got %q", got)
	}
	if got := os.Getenv("TRANSLINK_TEST_B"); got != "quoted" {
		t.Errorf("quoted env var = %q, want %q", got, "quoted")
	}
}

func TestClientFetchFeed(t *testing.T) {
	rawFeed := &gtfs.FeedMessage{
		Header: &gtfs.FeedHeader{
			GtfsRealtimeVersion: strPtr("2.0"),
		},
		Entity: []*gtfs.FeedEntity{
			{Id: strPtr("e1")},
		},
	}
	encoded, err := proto.Marshal(rawFeed)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("apikey"); got != "my-secret-key" {
				t.Errorf("apikey = %q, want my-secret-key", got)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encoded)
		}))
		defer srv.Close()

		client := NewClient("my-secret-key")
		client.baseURL = srv.URL

		feed, err := client.FetchFeed(context.Background())
		if err != nil {
			t.Fatalf("FetchFeed: %v", err)
		}
		if len(feed.GetEntity()) != 1 || feed.GetEntity()[0].GetId() != "e1" {
			t.Fatalf("unexpected feed entities: %+v", feed.GetEntity())
		}
	})

	t.Run("non-200 status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		client := NewClient("my-secret-key")
		client.baseURL = srv.URL

		if _, err := client.FetchFeed(context.Background()); err == nil {
			t.Fatal("expected error for 401 response")
		}
	})

	t.Run("redacts api key in transport errors", func(t *testing.T) {
		client := NewClient("super-secret-token")
		client.baseURL = "http://127.0.0.1:1"
		_, err := client.FetchFeed(context.Background())
		if err == nil {
			t.Fatal("expected transport error")
		}
		if strings.Contains(err.Error(), "super-secret-token") {
			t.Fatalf("error leaked API key: %v", err)
		}
	})
}

type mockFetcher struct {
	mu   sync.Mutex
	feed *gtfs.FeedMessage
	err  error
}

func (m *mockFetcher) FetchFeed(_ context.Context) (*gtfs.FeedMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.feed, m.err
}

func TestHTTPHandlersAndCache(t *testing.T) {
	currentTime := time.Unix(1700000000, 0).UTC()
	stops := []StopConfig{{Name: "bus_stop_a", StopID: "11111"}}
	fetcher := &mockFetcher{
		feed: &gtfs.FeedMessage{
			Entity: []*gtfs.FeedEntity{
				{
					Id: strPtr("t1"),
					TripUpdate: &gtfs.TripUpdate{
						StopTimeUpdate: []*gtfs.TripUpdate_StopTimeUpdate{
							{
								StopId:    strPtr("11111"),
								Departure: &gtfs.TripUpdate_StopTimeEvent{Time: int64Ptr(currentTime.Unix() + 6*60)},
							},
						},
					},
				},
			},
		},
	}

	cache := newDepartureCache(fetcher, stops, 2*time.Minute)
	cache.now = func() time.Time { return currentTime }
	handler := newHandler(cache)

	// /health
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != `{"status":"ok"}` {
		t.Fatalf("GET /health body = %q", rec.Body.String())
	}

	// /departures after successful poll
	cache.pollOnce(context.Background())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/departures", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /departures status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}

	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got["bus_stop_a"] != "6 min" || got["bus_stop_a_2"] != "--" || got["status"] != "ok" {
		t.Fatalf("unexpected departures payload: %v", got)
	}

	// /departures after failed poll within 2m TTL keeps last values and sets status=error
	fetcher.mu.Lock()
	fetcher.err = errors.New("upstream down")
	fetcher.mu.Unlock()
	currentTime = currentTime.Add(90 * time.Second)

	cache.pollOnce(context.Background())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/departures", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /departures after error status = %d, want 200", rec.Code)
	}
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if got["status"] != "error" || got["bus_stop_a"] != "6 min" {
		t.Fatalf("expected status=error with preserved departures within TTL, got %v", got)
	}

	// /departures after failed poll past 2m TTL resets values to "--"
	currentTime = currentTime.Add(31 * time.Second) // 121s since lastSuccess
	cache.pollOnce(context.Background())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/departures", nil))
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal expired response: %v", err)
	}
	if got["status"] != "error" || got["bus_stop_a"] != "--" || got["bus_stop_a_2"] != "--" {
		t.Fatalf("expected status=error with -- after TTL expiry, got %v", got)
	}

	// Poll succeeds again, then TTL expires on read before next poll
	fetcher.mu.Lock()
	fetcher.err = nil
	fetcher.mu.Unlock()
	cache.pollOnce(context.Background())

	currentTime = currentTime.Add(2*time.Minute + time.Second)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/departures", nil))
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal read-expired response: %v", err)
	}
	if got["status"] != "error" || got["bus_stop_a"] != "--" {
		t.Fatalf("expected -- when reading past TTL, got %v", got)
	}
}
