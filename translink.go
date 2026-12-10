package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

const (
	defaultFeedURL = "https://gtfsapi.translink.ca/v3/gtfsrealtime"
	maxFeedBytes   = 16 << 20 // 16 MiB safety cap
)

// StopConfig maps a user-defined friendly name to a GTFS stop_id.
type StopConfig struct {
	Name   string
	StopID string
}

// ParseStops parses a comma-separated list of friendly_name:stop_id pairs.
func ParseStops(raw string) ([]StopConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("STOPS is required")
	}

	parts := strings.Split(raw, ",")
	stops := make([]StopConfig, 0, len(parts))
	usedKeys := map[string]bool{
		"updated_at": true,
		"status":     true,
	}

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("STOPS contains an empty entry")
		}
		name, stopID, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("invalid STOPS entry %q (expected friendly_name:stop_id)", part)
		}
		name = strings.TrimSpace(name)
		stopID = strings.TrimSpace(stopID)
		if name == "" || stopID == "" {
			return nil, fmt.Errorf("invalid STOPS entry %q (both friendly_name and stop_id are required)", part)
		}
		secondKey := name + "_2"
		if usedKeys[name] || usedKeys[secondKey] {
			return nil, fmt.Errorf("duplicate or reserved stop name %q in STOPS", name)
		}
		usedKeys[name] = true
		usedKeys[secondKey] = true

		stops = append(stops, StopConfig{
			Name:   name,
			StopID: stopID,
		})
	}

	return stops, nil
}

// FormatMinutes formats a future Unix timestamp relative to nowUnix.
// Returns "Now" if the whole-minute difference is <= 0, otherwise "<N> min".
func FormatMinutes(depUnix, nowUnix int64) string {
	mins := (depUnix - nowUnix) / 60
	if mins <= 0 {
		return "Now"
	}
	return fmt.Sprintf("%d min", mins)
}

// ExtractDepartures builds the flat departure map for all configured stops.
func ExtractDepartures(feed *gtfs.FeedMessage, stops []StopConfig, now time.Time) map[string]string {
	nowUnix := now.Unix()

	wanted := make(map[string]struct{}, len(stops))
	for _, s := range stops {
		wanted[s.StopID] = struct{}{}
	}

	timesByStop := make(map[string][]int64, len(stops))
	if feed != nil {
		for _, entity := range feed.GetEntity() {
			tu := entity.GetTripUpdate()
			if tu == nil {
				continue
			}
			if tu.GetTrip().GetScheduleRelationship() == gtfs.TripDescriptor_CANCELED {
				continue
			}
			for _, stu := range tu.GetStopTimeUpdate() {
				if stu.GetScheduleRelationship() == gtfs.TripUpdate_StopTimeUpdate_SKIPPED {
					continue
				}
				stopID := stu.GetStopId()
				if _, ok := wanted[stopID]; !ok {
					continue
				}
				ts := stu.GetDeparture().GetTime()
				if ts == 0 {
					ts = stu.GetArrival().GetTime()
				}
				if ts > nowUnix {
					timesByStop[stopID] = append(timesByStop[stopID], ts)
				}
			}
		}
	}

	for stopID := range timesByStop {
		slices.Sort(timesByStop[stopID])
	}

	result := make(map[string]string, len(stops)*2+2)
	for _, s := range stops {
		tsList := timesByStop[s.StopID]
		if len(tsList) >= 1 {
			result[s.Name] = FormatMinutes(tsList[0], nowUnix)
		} else {
			result[s.Name] = "--"
		}
		if len(tsList) >= 2 {
			result[s.Name+"_2"] = FormatMinutes(tsList[1], nowUnix)
		} else {
			result[s.Name+"_2"] = "--"
		}
	}
	result["updated_at"] = now.UTC().Format(time.RFC3339)
	result["status"] = "ok"
	return result
}

// Client fetches and decodes TransLink GTFS-RT V3 Protobuf feeds.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient creates a TransLink GTFS-RT client using the default V3 endpoint.
func NewClient(apiKey string) *Client {
	return &Client{
		baseURL: defaultFeedURL,
		apiKey:  apiKey,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (c *Client) buildURL() (string, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid feed URL: %w", err)
	}
	q := u.Query()
	q.Set("apikey", c.apiKey)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) redact(err error) error {
	if err == nil || c.apiKey == "" {
		return err
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, url.QueryEscape(c.apiKey), "[REDACTED]")
	msg = strings.ReplaceAll(msg, c.apiKey, "[REDACTED]")
	return fmt.Errorf("%s", msg)
}

// FetchFeed downloads and unmarshals the GTFS-RT Protobuf feed.
func (c *Client) FetchFeed(ctx context.Context) (*gtfs.FeedMessage, error) {
	reqURL, err := c.buildURL()
	if err != nil {
		return nil, c.redact(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, c.redact(err)
	}

	resp, err := c.httpClient.Do(req) // #nosec G107 G704 -- configured TransLink GTFS-RT endpoint
	if err != nil {
		return nil, c.redact(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d from TransLink API", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
	if err != nil {
		return nil, fmt.Errorf("read feed body: %w", err)
	}

	var feed gtfs.FeedMessage
	if err := proto.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("unmarshal GTFS-RT protobuf: %w", err)
	}

	return &feed, nil
}
