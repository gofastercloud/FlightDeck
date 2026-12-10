package webpush

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SubscriptionKeys holds the client-supplied Web Push encryption keys.
type SubscriptionKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// Subscription represents a browser Web Push subscription persisted by FlightDeck.
type Subscription struct {
	Endpoint    string           `json:"endpoint"`
	Keys        SubscriptionKeys `json:"keys"`
	UserAgent   string           `json:"user_agent,omitempty"`
	Label       string           `json:"label,omitempty"`
	CreatedAt   time.Time        `json:"created_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
	LastFailure string           `json:"last_failure,omitempty"`
}

type persistedSubscriptions struct {
	Subscriptions []Subscription `json:"subscriptions"`
}

// DefaultStorePath returns the default path for persisted Web Push subscriptions:
// $XDG_STATE_HOME/flightdeck/webpush-subs.json, falling back to
// ~/.local/state/flightdeck/webpush-subs.json.
func DefaultStorePath() string {
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return filepath.Join(os.TempDir(), "flightdeck", "webpush-subs.json")
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(stateHome, "flightdeck", "webpush-subs.json")
}

// Store manages persisted Web Push subscriptions under Flock coordination.
type Store struct {
	path string
}

// NewStore creates a Subscription store backed by path (or DefaultStorePath when empty).
func NewStore(path string) *Store {
	if path == "" {
		path = DefaultStorePath()
	}
	return &Store{path: path}
}

// Path returns the backing file path of the store.
func (s *Store) Path() string {
	return s.path
}

// ValidateEndpoint enforces HTTPS, no userinfo, no IP literals, no custom non-443
// ports, and a strict vendor push host allowlist to prevent SSRF.
func ValidateEndpoint(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return errors.New("webpush: empty endpoint URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("webpush: invalid endpoint URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("webpush: endpoint scheme must be https, got %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("webpush: endpoint URL must not contain userinfo")
	}
	if u.Host == "" {
		return errors.New("webpush: endpoint URL missing host")
	}
	if port := u.Port(); port != "" && port != "443" {
		return fmt.Errorf("webpush: endpoint port %q is not allowed (only default/443)", port)
	}

	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasSuffix(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("webpush: invalid endpoint hostname %q", host)
	}
	if net.ParseIP(host) != nil {
		return fmt.Errorf("webpush: IP literal endpoints are not allowed (%q)", host)
	}

	if !isAllowedPushHost(host) {
		return fmt.Errorf("webpush: endpoint host %q is not in the push vendor allowlist", host)
	}
	return nil
}

func isAllowedPushHost(host string) bool {
	if host == "fcm.googleapis.com" {
		return true
	}
	for _, suffix := range []string{
		".push.apple.com",
		".push.services.mozilla.com",
		".notify.windows.com",
	} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

// ValidateSubscriptionKeys verifies that p256dh is a valid 65-byte uncompressed
// P-256 point and auth is a 16-byte secret (both base64url-encoded).
func ValidateSubscriptionKeys(keys SubscriptionKeys) error {
	uaPub, err := base64URLDecodeNoPad(keys.P256dh)
	if err != nil {
		return fmt.Errorf("webpush: invalid p256dh key encoding: %w", err)
	}
	if len(uaPub) != 65 || uaPub[0] != 0x04 {
		return fmt.Errorf("webpush: p256dh must be 65-byte uncompressed X9.62 key, got %d bytes", len(uaPub))
	}
	if _, err := ecdh.P256().NewPublicKey(uaPub); err != nil {
		return fmt.Errorf("webpush: invalid p256dh P-256 point: %w", err)
	}

	auth, err := base64URLDecodeNoPad(keys.Auth)
	if err != nil {
		return fmt.Errorf("webpush: invalid auth secret encoding: %w", err)
	}
	if len(auth) != 16 {
		return fmt.Errorf("webpush: auth secret must be 16 bytes, got %d", len(auth))
	}
	return nil
}

func base64URLDecodeNoPad(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if s == "" {
		return nil, errors.New("empty base64url string")
	}
	return base64.RawURLEncoding.DecodeString(s)
}

// Upsert validates and stores or updates a subscription by endpoint.
func (s *Store) Upsert(sub Subscription) error {
	if err := ValidateEndpoint(sub.Endpoint); err != nil {
		return err
	}
	if err := ValidateSubscriptionKeys(sub.Keys); err != nil {
		return err
	}

	return withFlock(s.path+".lock", true, func() error {
		subs, err := s.readUnlocked()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		found := false
		for i := range subs {
			if subs[i].Endpoint == sub.Endpoint {
				createdAt := subs[i].CreatedAt
				if createdAt.IsZero() {
					createdAt = now
				}
				sub.CreatedAt = createdAt
				sub.UpdatedAt = now
				subs[i] = sub
				found = true
				break
			}
		}
		if !found {
			if sub.CreatedAt.IsZero() {
				sub.CreatedAt = now
			}
			sub.UpdatedAt = now
			subs = append(subs, sub)
		}
		return s.writeUnlocked(subs)
	})
}

// Delete removes a subscription matching endpoint.
func (s *Store) Delete(endpoint string) error {
	return s.Prune([]string{endpoint})
}

// List returns all stored subscriptions under a shared Flock.
func (s *Store) List() ([]Subscription, error) {
	if _, err := os.Stat(s.path); os.IsNotExist(err) {
		return []Subscription{}, nil
	}

	var out []Subscription
	err := withFlock(s.path+".lock", false, func() error {
		subs, err := s.readUnlocked()
		if err != nil {
			return err
		}
		out = make([]Subscription, len(subs))
		copy(out, subs)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Prune removes any stored subscriptions whose endpoint appears in endpoints.
func (s *Store) Prune(endpoints []string) error {
	if len(endpoints) == 0 {
		return nil
	}
	drop := make(map[string]struct{}, len(endpoints))
	for _, ep := range endpoints {
		drop[ep] = struct{}{}
	}

	return withFlock(s.path+".lock", true, func() error {
		if _, err := os.Stat(s.path); os.IsNotExist(err) {
			return nil
		}
		subs, err := s.readUnlocked()
		if err != nil {
			return err
		}
		kept := make([]Subscription, 0, len(subs))
		changed := false
		for _, sub := range subs {
			if _, ok := drop[sub.Endpoint]; ok {
				changed = true
				continue
			}
			kept = append(kept, sub)
		}
		if !changed {
			return nil
		}
		return s.writeUnlocked(kept)
	})
}

func (s *Store) readUnlocked() ([]Subscription, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Subscription{}, nil
		}
		return nil, fmt.Errorf("webpush: read store %s: %w", s.path, err)
	}
	var persisted persistedSubscriptions
	if err := json.Unmarshal(data, &persisted); err != nil {
		return nil, fmt.Errorf("webpush: parse store %s: %w", s.path, err)
	}
	if persisted.Subscriptions == nil {
		return []Subscription{}, nil
	}
	return persisted.Subscriptions, nil
}

func (s *Store) writeUnlocked(subs []Subscription) error {
	if subs == nil {
		subs = []Subscription{}
	}
	data, err := json.MarshalIndent(persistedSubscriptions{Subscriptions: subs}, "", "  ")
	if err != nil {
		return fmt.Errorf("webpush: marshal store: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.path, data, 0o600); err != nil {
		return fmt.Errorf("webpush: write store: %w", err)
	}
	return nil
}
