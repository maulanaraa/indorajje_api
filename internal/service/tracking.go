package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type CourierCheckpoint struct {
	Timestamp   time.Time
	Location    string
	Status      string
	Description string
	Source      string
}

type TrackingService struct {
	dhlAPIKey     string
	track17APIKey string
	client        *http.Client
}

func NewTrackingService(dhlAPIKey, track17APIKey string) *TrackingService {
	return &TrackingService{
		dhlAPIKey:     strings.TrimSpace(dhlAPIKey),
		track17APIKey: strings.TrimSpace(track17APIKey),
		client:        &http.Client{Timeout: 6 * time.Second},
	}
}

// MaskRecipientName masks PII for public tracking (e.g. "Aishath Hassan" -> "A*** H***").
func MaskRecipientName(fullName string) string {
	parts := strings.Fields(strings.TrimSpace(fullName))
	if len(parts) == 0 {
		return "R***"
	}
	masked := make([]string, 0, len(parts))
	for _, p := range parts {
		runes := []rune(p)
		masked = append(masked, string(runes[0])+"***")
	}
	return strings.Join(masked, " ")
}

func MapCourierStatus(raw string) string {
	s := strings.ToUpper(raw)
	switch {
	case strings.Contains(s, "DELIVER"):
		return "DELIVERED"
	case strings.Contains(s, "OUT FOR DELIVERY") || strings.Contains(s, "WITH DELIVERY"):
		return "OUT_FOR_DELIVERY"
	case strings.Contains(s, "CUSTOMS") || strings.Contains(s, "CLEARANCE"):
		return "CUSTOMS_CLEARANCE"
	case strings.Contains(s, "HOLD") || strings.Contains(s, "EXCEPTION"):
		return "EXCEPTION_HOLD"
	case strings.Contains(s, "RECEIVED") || strings.Contains(s, "PICKED UP"):
		return "WAREHOUSE_RECEIVED"
	default:
		return "IN_TRANSIT"
	}
}

func (s *TrackingService) FetchDHL(ctx context.Context, awb string) ([]CourierCheckpoint, error) {
	if s.dhlAPIKey == "" || strings.TrimSpace(awb) == "" {
		return nil, nil
	}
	u := "https://api-eu.dhl.com/track/shipments?trackingNumber=" + url.QueryEscape(awb)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("DHL-API-Key", s.dhlAPIKey)

	resp, err := s.client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		Shipments []struct {
			Events []struct {
				Timestamp   string `json:"timestamp"`
				Description string `json:"description"`
				StatusCode  string `json:"statusCode"`
				Location    struct {
					Address struct {
						AddressLocality string `json:"addressLocality"`
						CountryCode     string `json:"countryCode"`
					} `json:"address"`
				} `json:"location"`
			} `json:"events"`
		} `json:"shipments"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Shipments) == 0 {
		return nil, err
	}

	var out []CourierCheckpoint
	for _, ev := range parsed.Shipments[0].Events {
		ts, err := time.Parse(time.RFC3339, ev.Timestamp)
		if err != nil {
			ts = time.Now().UTC()
		}
		loc := strings.TrimSpace(ev.Location.Address.AddressLocality)
		if ev.Location.Address.CountryCode != "" {
			if loc != "" {
				loc += ", " + ev.Location.Address.CountryCode
			} else {
				loc = ev.Location.Address.CountryCode
			}
		}
		if loc == "" {
			loc = "Transit Facility"
		}
		out = append(out, CourierCheckpoint{
			Timestamp:   ts.UTC(),
			Location:    loc,
			Status:      MapCourierStatus(ev.StatusCode + " " + ev.Description),
			Description: ev.Description,
			Source:      "DHL_API",
		})
	}
	return out, nil
}

func (s *TrackingService) Fetch17Track(ctx context.Context, awb string) ([]CourierCheckpoint, error) {
	if s.track17APIKey == "" || strings.TrimSpace(awb) == "" {
		return nil, nil
	}
	body, _ := json.Marshal([]map[string]string{{"number": awb}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.17track.net/track/v2.2/gettrackinfo", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("17token", s.track17APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		Data struct {
			Accepted []struct {
				TrackInfo struct {
					Tracking struct {
						Providers []struct {
							Events []struct {
								TimeISO     string `json:"time_iso"`
								Location    string `json:"location"`
								Description string `json:"description"`
							} `json:"events"`
						} `json:"providers"`
					} `json:"tracking"`
				} `json:"track_info"`
			} `json:"accepted"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Data.Accepted) == 0 {
		return nil, err
	}

	var out []CourierCheckpoint
	for _, prov := range parsed.Data.Accepted[0].TrackInfo.Tracking.Providers {
		for _, ev := range prov.Events {
			ts, err := time.Parse(time.RFC3339, ev.TimeISO)
			if err != nil {
				ts = time.Now().UTC()
			}
			loc := strings.TrimSpace(ev.Location)
			if loc == "" {
				loc = "International Transit"
			}
			out = append(out, CourierCheckpoint{
				Timestamp:   ts.UTC(),
				Location:    loc,
				Status:      MapCourierStatus(ev.Description),
				Description: ev.Description,
				Source:      "17TRACK",
			})
		}
	}
	return out, nil
}
