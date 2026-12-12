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
		BaseSource:  "bsq-" + safe,
		OrchSource:  "bsq-" + safe + "-orchestrator",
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

// RenewBase updates the BorderSquirrel base session lease (cyan bar for active workers, dim idle when 0).
func (c *BlinktClient) RenewBase(activeWorkers int) {
	if !c.Reachable {
		return
	}
	leds := min(activeWorkers, 8)
	payload := map[string]any{
		"source":      c.BaseSource,
		"mode":        "solid",
		"color":       "#002030",
		"priority":    10,
		"ttl_seconds": c.LeaseTTLSec,
		"label":       "idle",
	}
	if leds > 0 {
		payload["mode"] = "bar"
		payload["color"] = "cyan"
		payload["background"] = "off"
		payload["count"] = leds
		payload["label"] = fmt.Sprintf("workers:%d", activeWorkers)
	}
	c.do(http.MethodPost, "/v1/lease", payload)
}

// TriggerEffect fires a short one-shot overlay effect (e.g. green wipe-right, red wipe-left).
func (c *BlinktClient) TriggerEffect(mode, color, label string) {
	if !c.Reachable {
		return
	}
	c.do(http.MethodPost, "/v1/effect", map[string]any{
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
	c.do(http.MethodDelete, "/v1/lease/"+c.OrchSource, nil)
	c.do(http.MethodDelete, "/v1/lease/"+c.BaseSource, nil)
}

// SetOrchestrator updates the higher-priority Orchestrator state lease (working/needs-response/error).
func (c *BlinktClient) SetOrchestrator(mode, color string, period float64, priority int, ttlSec float64, label string) {
	if !c.Reachable {
		return
	}
	c.do(http.MethodPost, "/v1/lease", map[string]any{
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
	c.do(http.MethodDelete, "/v1/lease/"+c.OrchSource, nil)
}

func (c *BlinktClient) do(method, path string, body any) {
	var r *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return
		}
		r = bytes.NewReader(b)
	}
	var req *http.Request
	var err error
	if r != nil {
		req, err = http.NewRequest(method, c.BaseURL+path, r)
	} else {
		req, err = http.NewRequest(method, c.BaseURL+path, nil)
	}
	if err != nil {
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if resp, err := c.HTTP.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}
