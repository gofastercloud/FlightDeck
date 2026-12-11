package webpush

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DeclarativeWebPushVersion is the magic version number required by
	// Safari 18.4+ / RFC 8030 Declarative Web Push.
	DeclarativeWebPushVersion = 8030

	defaultSendTTL     = 3600 * time.Second
	defaultSendUrgency = "high"
	defaultVAPIDSub    = "mailto:bsq@localhost"
	defaultHTTPTimeout = 15 * time.Second
)

// DeclarativeNotification describes the notification fields inside a
// Declarative Web Push payload.
type DeclarativeNotification struct {
	Title    string         `json:"title"`
	Body     string         `json:"body,omitempty"`
	Navigate string         `json:"navigate,omitempty"`
	Tag      string         `json:"tag,omitempty"`
	Silent   bool           `json:"silent,omitempty"`
	Mutable  bool           `json:"mutable,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

// BSQMeta carries BorderSquirrel-specific context for deep-linking and
// approval routing.
type BSQMeta struct {
	ApprovalID string `json:"approval_id,omitempty"`
	Session    string `json:"session,omitempty"`
	Host       string `json:"host,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Severity   string `json:"severity,omitempty"`
	DeepLink   string `json:"deep_link,omitempty"`
}

// FlightDeckMeta is a temporary alias for BSQMeta until internal/cli/web_wiring.go cuts over.
type FlightDeckMeta = BSQMeta

// DeclarativePayload is the top-level JSON envelope for Declarative Web Push.
type DeclarativePayload struct {
	WebPush      int                     `json:"web_push"`
	Notification DeclarativeNotification `json:"notification"`
	BSQ          *BSQMeta                `json:"bsq,omitempty"`
}

// BuildDeclarativePayload constructs a compact JSON payload with "web_push": 8030
// and gracefully truncates body along UTF-8 rune boundaries if needed so the
// result never exceeds MaxPlaintextBytes.
func BuildDeclarativePayload(title, body, navigate string, meta BSQMeta) ([]byte, error) {
	var metaPtr *BSQMeta
	if meta != (BSQMeta{}) {
		metaCopy := meta
		metaPtr = &metaCopy
	}

	payload := DeclarativePayload{
		WebPush: DeclarativeWebPushVersion,
		Notification: DeclarativeNotification{
			Title:    title,
			Body:     body,
			Navigate: navigate,
			Tag:      meta.ApprovalID,
		},
		BSQ: metaPtr,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("webpush: marshal declarative payload: %w", err)
	}
	if len(data) <= MaxPlaintextBytes {
		return data, nil
	}

	// Verify that an empty body fits before binary-searching truncation length.
	payload.Notification.Body = ""
	emptyData, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("webpush: marshal declarative payload: %w", err)
	}
	if len(emptyData) > MaxPlaintextBytes {
		return nil, fmt.Errorf("webpush: declarative payload metadata alone (%d bytes) exceeds MaxPlaintextBytes (%d)", len(emptyData), MaxPlaintextBytes)
	}

	runes := []rune(body)
	lo, hi := 0, len(runes)
	best := emptyData
	for lo <= hi {
		mid := lo + (hi-lo)/2
		candidate := string(runes[:mid])
		if mid < len(runes) && mid > 0 {
			candidate += "..."
		}
		payload.Notification.Body = candidate
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("webpush: marshal truncated declarative payload: %w", err)
		}
		if len(encoded) <= MaxPlaintextBytes {
			best = encoded
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}

	// Ensure valid UTF-8 even if body was empty/short.
	if !utf8.Valid(best) {
		return nil, errors.New("webpush: truncated payload produced invalid UTF-8")
	}
	return best, nil
}

// TopicForApproval derives a deterministic 32-character Web Push Topic header
// from an approval ID so duplicate/superseded notifications collapse cleanly.
func TopicForApproval(approvalID string) string {
	sum := sha256.Sum256([]byte(approvalID))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:32]
}

// SendOptions configures delivery headers for a Web Push request.
type SendOptions struct {
	TTL     time.Duration
	Urgency string
	Topic   string
	Subject string
}

// DeliveryResult records the outcome of sending a push notification to one
// subscription endpoint.
type DeliveryResult struct {
	Endpoint   string `json:"endpoint"`
	StatusCode int    `json:"status_code"`
	Expired    bool   `json:"expired"`
	Err        error  `json:"-"`
}

// Sender encrypts and delivers Web Push notifications with VAPID auth and
// SSRF-safe HTTP client settings.
type Sender struct {
	VAPID             *VAPIDKeys
	Store             *Store
	Client            *http.Client
	Subject           string
	endpointValidator func(string) error
}

// NewSender creates a Sender with a redirect-disabled 15s HTTP client and the
// default SSRF endpoint allowlist validator.
func NewSender(vapid *VAPIDKeys, store *Store, subject string) *Sender {
	if subject == "" {
		subject = defaultVAPIDSub
	}
	return &Sender{
		VAPID:             vapid,
		Store:             store,
		Client:            newSafeHTTPClient(),
		Subject:           subject,
		endpointValidator: ValidateEndpoint,
	}
}

func newSafeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultHTTPTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("webpush: redirects are disabled")
		},
	}
}

func (s *Sender) httpClient() *http.Client {
	if s.Client == nil {
		return newSafeHTTPClient()
	}
	if s.Client.CheckRedirect != nil {
		return s.Client
	}
	// Copy caller's client so redirects are always disabled even when Sender is
	// constructed directly.
	cloned := *s.Client
	cloned.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("webpush: redirects are disabled")
	}
	if cloned.Timeout == 0 {
		cloned.Timeout = defaultHTTPTimeout
	}
	return &cloned
}

func (s *Sender) validateEndpoint(endpoint string) error {
	if s.endpointValidator != nil {
		return s.endpointValidator(endpoint)
	}
	return ValidateEndpoint(endpoint)
}

// Send encrypts payload for sub and delivers it to the push service.
func (s *Sender) Send(ctx context.Context, sub Subscription, payload []byte, opts SendOptions) (DeliveryResult, error) {
	res := DeliveryResult{Endpoint: sub.Endpoint}
	if s == nil || s.VAPID == nil {
		res.Err = errors.New("webpush: sender VAPID keys are required")
		return res, res.Err
	}
	if err := s.validateEndpoint(sub.Endpoint); err != nil {
		res.Err = err
		return res, err
	}

	ciphertext, err := Encrypt(payload, sub.Keys.P256dh, sub.Keys.Auth)
	if err != nil {
		res.Err = err
		return res, err
	}

	ttl := opts.TTL
	if ttl <= 0 {
		ttl = defaultSendTTL
	}
	urgency := strings.TrimSpace(opts.Urgency)
	if urgency == "" {
		urgency = defaultSendUrgency
	}
	switch urgency {
	case "very-low", "low", "normal", "high":
	default:
		res.Err = fmt.Errorf("webpush: invalid urgency %q", urgency)
		return res, res.Err
	}

	subject := strings.TrimSpace(opts.Subject)
	if subject == "" {
		subject = strings.TrimSpace(s.Subject)
	}
	if subject == "" {
		subject = defaultVAPIDSub
	}

	authHeader, err := s.VAPID.BuildAuthHeader(sub.Endpoint, subject, defaultVAPIDTTL, time.Now())
	if err != nil {
		res.Err = err
		return res, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(ciphertext))
	if err != nil {
		res.Err = fmt.Errorf("webpush: build request: %w", err)
		return res, res.Err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", urgency)
	if opts.Topic != "" {
		req.Header.Set("Topic", opts.Topic)
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := s.httpClient().Do(req)
	if err != nil {
		res.Err = fmt.Errorf("webpush: post to push service: %w", err)
		return res, res.Err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	res.StatusCode = resp.StatusCode
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		res.Expired = true
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.Err = fmt.Errorf("webpush: push service returned HTTP %d", resp.StatusCode)
		return res, res.Err
	}
	return res, nil
}

// Broadcast sends payload to every stored subscription and automatically prunes
// any subscriptions that respond with 404 Not Found or 410 Gone.
func (s *Sender) Broadcast(ctx context.Context, payload []byte, opts SendOptions) ([]DeliveryResult, error) {
	if s == nil || s.Store == nil {
		return nil, errors.New("webpush: sender store is required")
	}
	subs, err := s.Store.List()
	if err != nil {
		return nil, err
	}

	results := make([]DeliveryResult, 0, len(subs))
	var expired []string
	for _, sub := range subs {
		res, _ := s.Send(ctx, sub, payload, opts)
		results = append(results, res)
		if res.Expired {
			expired = append(expired, sub.Endpoint)
		}
	}

	if len(expired) > 0 {
		if err := s.Store.Prune(expired); err != nil {
			return results, fmt.Errorf("webpush: prune expired subscriptions: %w", err)
		}
	}
	return results, nil
}
