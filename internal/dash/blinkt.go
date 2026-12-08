package dash

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// BlinktClient talks to the optional local blinkt-status HTTP control API.
type BlinktClient struct {
	BaseURL     string
	BaseSource  string
	OrchSource  string
	LeaseTTLSec float64
	HTTP        *http.Client
	Reachable   bool
}

// NewBlinktClient creates a BlinktClient for the given address and session label.
func NewBlinktClient(addr, sessionLabel string) *BlinktClient {
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:8789"
	}
	if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
		addr = "http://" + addr
	}
	safe := sanitiseLabel(sessionLabel)
	return &BlinktClient{
		BaseURL:     strings.TrimRight(addr, "/"),
		BaseSource:  "flightdeck-" + safe,
		OrchSource:  "flightdeck-" + safe + "-orchestrator",
		LeaseTTLSec: 10,
		HTTP:        &http.Client{Timeout: 800 * time.Millisecond},
	}
}

func sanitiseLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "builder"
	}
	return b.String()
}

// Probe checks whether the local Blinkt control API is reachable.
func (c *BlinktClient) Probe() bool {
	resp, err := c.HTTP.Get(c.BaseURL + "/v1/state")
	if err != nil {
		c.Reachable = false
		return false
	}
	_ = resp.Body.Close()
	c.Reachable = resp.StatusCode >= 200 && resp.StatusCode < 300
	return c.Reachable
}

// RenewBase updates the FlightDeck base session lease (cyan bar for active workers, dim idle when 0).
func (c *BlinktClient) RenewBase(activeWorkers int) {
	if !c.Reachable {
		return
	}
	leds := activeWorkers
	if leds > 8 {
		leds = 8
	}
	var payload map[string]any
	if leds > 0 {
		payload = map[string]any{
			"source":      c.BaseSource,
			"mode":        "bar",
			"color":       "cyan",
			"background":  "off",
			"count":       leds,
			"priority":    10,
			"ttl_seconds": c.LeaseTTLSec,
			"label":       fmt.Sprintf("workers:%d", activeWorkers),
		}
	} else {
		payload = map[string]any{
			"source":      c.BaseSource,
			"mode":        "solid",
			"color":       "#002030",
			"priority":    10,
			"ttl_seconds": c.LeaseTTLSec,
			"label":       "idle",
		}
	}
	c.post("/v1/lease", payload)
}

// TriggerEffect fires a short one-shot overlay effect (e.g. green wipe-right, red wipe-left).
func (c *BlinktClient) TriggerEffect(mode, color, label string) {
	if !c.Reachable {
		return
	}
	c.post("/v1/effect", map[string]any{
		"mode":             mode,
		"color":            color,
		"duration_seconds": 0.9,
		"source":           c.BaseSource,
		"label":            label,
	})
}

// Clear releases both the orchestrator and base session leases immediately.
func (c *BlinktClient) Clear() {
	if !c.Reachable {
		return
	}
	c.delete("/v1/lease/" + c.OrchSource)
	c.delete("/v1/lease/" + c.BaseSource)
}

// SetOrchestrator updates the higher-priority Orchestrator state lease (working/needs-response/error).
func (c *BlinktClient) SetOrchestrator(mode, color string, period float64, priority int, ttlSec float64, label string) {
	if !c.Reachable {
		return
	}
	c.post("/v1/lease", map[string]any{
		"source":      c.OrchSource,
		"mode":        mode,
		"color":       color,
		"period":      period,
		"priority":    priority,
		"ttl_seconds": ttlSec,
		"label":       label,
	})
}

// ClearOrchestrator releases only the Orchestrator state lease.
func (c *BlinktClient) ClearOrchestrator() {
	if !c.Reachable {
		return
	}
	c.delete("/v1/lease/" + c.OrchSource)
}

func (c *BlinktClient) post(path string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func (c *BlinktClient) delete(path string) {
	req, err := http.NewRequest(http.MethodDelete, c.BaseURL+path, nil)
	if err != nil {
		return
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}
