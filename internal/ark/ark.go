// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package ark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"infohub/go/internal/config"
	"infohub/go/internal/store"
)

const (
	MaxTitle          = 200
	MaxBody           = 20000
	MaxSource         = 40
	MaxSourceRef      = 300
	MaxSourceURL      = 1000
	MaxChannel        = 200
	MaxSender         = 120
	MaxTag            = 60
	MaxTags           = 10
	MaxIdempotencyKey = 200
	MaxMeta           = 4096
	MaxRequestBytes   = 65536
	PushedTag         = "ark:pushed"
)

var (
	KindMap = map[string]string{
		"todo": "task", "topic": "idea", "event": "event", "decision": "decision",
		"question": "question", "resource": "resource", "announcement": "note",
		"digest": "note", "note": "note",
	}
	SourceMap = map[string]string{
		"lark": "feishu",
	}
	HiddenTagPrefixes = []string{"type:", "source:", "channel:", "person:", "ark:", "status:"}

	ErrorMessages = map[string]string{
		"ARK_NOT_CONFIGURED":      "Set the ARK server URL and Inbox push token in Settings > ARK first.",
		"INBOX_TOKEN_INVALID":     "ARK rejected the Inbox push token (missing, revoked or expired). Create a new token in ARK under Settings > Agent access.",
		"INBOX_PROJECT_FORBIDDEN": "This token may not push to the configured ARK project.",
		"INBOX_NOT_FOUND":         "ARK does not know this item.",
		"INBOX_TOO_LARGE":         "The item is too large for ARK.",
		"INBOX_SECRET_REFUSED":    "ARK refused the item because the text looks like it contains a password or key. Remove it and push again.",
		"INBOX_RATE_LIMITED":      "ARK rate limit reached. Try again later.",
		"INBOX_INVALID":           "ARK rejected a field.",
	}

	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
		regexp.MustCompile(`\barki_[A-Za-z0-9_\-.]{8,}`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}`),
		regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,})`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bxox[abpr]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`\bBearer\s+[A-Za-z0-9_\-.=]{16,}`),
	}
	secretFieldRE = regexp.MustCompile(`(?i)(password|passwd|pwd|密码|口令|token|secret|api[_-]?key|access[_-]?key)(\s*[:=：]\s*)\S+`)
)

// ErrNotFound is returned when a unit or push record does not exist.
var ErrNotFound = errors.New("ark: not found")

// ArkError represents an error returned by the ARK Inbox API or local validation.
type ArkError struct {
	Message    string   `json:"error"`
	Code       string   `json:"code"`
	Status     int      `json:"status,omitempty"`
	RetryAfter *float64 `json:"retry_after,omitempty"`
}

func (e *ArkError) Error() string { return e.Message }

// Retryable reports whether the request may safely be retried with the same idempotency key.
func (e *ArkError) Retryable() bool {
	return e.Status == 0 || e.Status == 429 || e.Status >= 500
}

// PushRow mirrors a row from ark_pushes (plus optional joined message metadata).
type PushRow struct {
	ID             int64  `json:"id"`
	Ref            string `json:"ref"`
	UnitID         *int64 `json:"unit_id"`
	MessageID      *int64 `json:"message_id"`
	IdempotencyKey string `json:"idempotency_key"`
	Status         string `json:"status"`
	ArkID          string `json:"ark_id"`
	ArkStatus      string `json:"ark_status"`
	StatusURL      string `json:"status_url"`
	WebURL         string `json:"web_url"`
	Duplicate      bool   `json:"duplicate"`
	Error          string `json:"error"`
	ErrorCode      string `json:"error_code"`
	Attempts       int64  `json:"attempts"`
	NextAt         int64  `json:"next_at"`
	PushedAt       *int64 `json:"pushed_at"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	Title          string `json:"title,omitempty"`
	ChannelName    string `json:"channel_name,omitempty"`
	SenderName     string `json:"sender_name,omitempty"`
	Source         string `json:"source,omitempty"`
	Text           string `json:"text,omitempty"`
}

// PushResult is returned by PushUnit.
type PushResult struct {
	OK        bool    `json:"ok"`
	Duplicate bool    `json:"duplicate"`
	Push      PushRow `json:"push"`
}

// PushStatusResult is returned by RefreshStatus to match the /api/ark/status contract.
type PushStatusResult struct {
	OK    bool    `json:"ok"`
	Push  PushRow `json:"push"`
	Title any     `json:"title"`
}

type unitLockEntry struct {
	mu   sync.Mutex
	refs int
}

// Client talks to an ARK Inbox server using a Bearer Inbox push token.
type Client struct {
	Cfg     *config.Config
	Store   *store.Store
	Tokens  *TokenStore
	HTTP    *http.Client
	BaseURL string
	Sleep   func(time.Duration)
	Now     func() time.Time

	unitMu    sync.Mutex
	unitLocks map[int64]*unitLockEntry

	httpMu         sync.Mutex
	httpProxy      string
	httpTimeoutSec float64
	managedHTTP    bool
}

// lockUnit serializes manual PushUnit and background mention SendQueued decisions/writes
// for the same unit without holding any SQLite lock across HTTP calls.
func (c *Client) lockUnit(unitID int64) func() {
	c.unitMu.Lock()
	if c.unitLocks == nil {
		c.unitLocks = make(map[int64]*unitLockEntry)
	}
	entry := c.unitLocks[unitID]
	if entry == nil {
		entry = &unitLockEntry{}
		c.unitLocks[unitID] = entry
	}
	entry.refs++
	c.unitMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		c.unitMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(c.unitLocks, unitID)
		}
		c.unitMu.Unlock()
	}
}

// NewClient creates an ARK Client configured from cfg and st.
func NewClient(cfg *config.Config, st *store.Store) *Client {
	tokenPath := ""
	timeoutSec := 20.0
	proxy := "auto"
	if cfg != nil {
		tokenPath = cfg.ArkTokenPath()
		if sec := cfg.GetFloat("ark.timeout_seconds", 20); sec > 0 {
			timeoutSec = sec
		}
		proxy = cfg.GetString("ark.proxy", "auto")
	}
	return &Client{
		Cfg:            cfg,
		Store:          st,
		Tokens:         NewTokenStore(tokenPath),
		HTTP:           newHTTPClient(proxy, time.Duration(timeoutSec*float64(time.Second))),
		Sleep:          time.Sleep,
		Now:            time.Now,
		httpProxy:      proxy,
		httpTimeoutSec: timeoutSec,
		managedHTTP:    true,
	}
}

// syncHTTPConfig refreshes the managed HTTP client when ark.proxy or ark.timeout_seconds changed.
func (c *Client) syncHTTPConfig() {
	if c.Cfg == nil {
		return
	}
	c.httpMu.Lock()
	defer c.httpMu.Unlock()
	if !c.managedHTTP {
		return
	}
	proxy := c.Cfg.GetString("ark.proxy", "auto")
	timeoutSec := c.Cfg.GetFloat("ark.timeout_seconds", 20)
	if timeoutSec <= 0 {
		timeoutSec = 20
	}
	if proxy != c.httpProxy || timeoutSec != c.httpTimeoutSec {
		c.HTTP = newHTTPClient(proxy, time.Duration(timeoutSec*float64(time.Second)))
		c.httpProxy = proxy
		c.httpTimeoutSec = timeoutSec
	}
}

func newHTTPClient(proxy string, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	switch strings.ToLower(strings.TrimSpace(proxy)) {
	case "direct", "none", "off":
		tr.Proxy = nil
	case "", "auto":
		tr.Proxy = http.ProxyFromEnvironment
	default:
		if u, err := url.Parse(strings.TrimSpace(proxy)); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

func (c *Client) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	if c.Cfg != nil {
		return strings.TrimRight(c.Cfg.GetString("ark.url", ""), "/")
	}
	return ""
}

func (c *Client) nowTime() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) sleep(d time.Duration) {
	if c.Sleep != nil {
		c.Sleep(d)
		return
	}
	time.Sleep(d)
}

func (c *Client) httpClient() *http.Client {
	c.httpMu.Lock()
	hc := c.HTTP
	c.httpMu.Unlock()
	if hc != nil {
		return hc
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// TokenStatus returns masked status of the configured push token.
func (c *Client) TokenStatus() TokenStatus {
	if c.Tokens == nil {
		return TokenStatus{}
	}
	return c.Tokens.Status()
}

// Configured reports whether both ARK URL and token are present.
func (c *Client) Configured() bool {
	if c.baseURL() == "" || c.Tokens == nil {
		return false
	}
	tok, err := c.Tokens.Load()
	return err == nil && tok != ""
}

func (c *Client) credentials() (base, token string, err error) {
	base = c.baseURL()
	if c.Tokens != nil {
		token, _ = c.Tokens.Load()
	}
	if base == "" || token == "" {
		return "", "", &ArkError{Message: ErrorMessages["ARK_NOT_CONFIGURED"], Code: "ARK_NOT_CONFIGURED"}
	}
	return base, token, nil
}

func (c *Client) absoluteURL(base, path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "/") {
		return base + path
	}
	if u, err := url.Parse(path); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return path
	}
	return ""
}

func (c *Client) doRequest(ctx context.Context, method, path string, payload map[string]any) (map[string]any, error) {
	base, token, err := c.credentials()
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if payload != nil {
		encoded, merr := json.Marshal(payload)
		if merr != nil {
			return nil, merr
		}
		if len(encoded) > MaxRequestBytes {
			return nil, &ArkError{Message: ErrorMessages["INBOX_TOO_LARGE"], Code: "INBOX_TOO_LARGE", Status: 413}
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "InfoHub-ARK-Push/1")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		msg := cutRunes(err.Error(), 200)
		return nil, &ArkError{Message: "Could not reach ARK: " + msg, Code: "NETWORK", Status: 0}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1_000_000))
	if err != nil {
		return nil, &ArkError{Message: "Could not read ARK response", Code: "NETWORK", Status: 0}
	}
	if resp.StatusCode >= 400 {
		return nil, parseHTTPError(resp.StatusCode, resp.Header, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, &ArkError{
			Message: fmt.Sprintf("ARK returned a non-JSON response (HTTP %d).", resp.StatusCode),
			Code:    "BAD_RESPONSE",
			Status:  resp.StatusCode,
		}
	}
	return out, nil
}

func errorFieldString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func parseHTTPError(status int, headers http.Header, raw []byte) *ArkError {
	var code, detail string
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil && obj != nil {
		switch e := obj["error"].(type) {
		case map[string]any:
			code = errorFieldString(e["code"])
			detail = errorFieldString(e["message"])
		case string:
			code = errorFieldString(obj["code"])
			detail = strings.TrimSpace(e)
		case nil:
			code = errorFieldString(obj["code"])
		default:
			code = errorFieldString(obj["code"])
			detail = errorFieldString(e)
		}
	}
	var retryPtr *float64
	if status == 429 {
		if ra := strings.TrimSpace(headers.Get("Retry-After")); ra != "" {
			if sec, err := strconv.ParseFloat(ra, 64); err == nil && !math.IsNaN(sec) && !math.IsInf(sec, 0) {
				if sec < 0 {
					sec = 0
				}
				retryPtr = &sec
			}
		}
	}
	if code == "" {
		switch status {
		case 400:
			code = "INBOX_INVALID"
		case 401:
			code = "INBOX_TOKEN_INVALID"
		case 403:
			code = "INBOX_PROJECT_FORBIDDEN"
		case 404:
			code = "INBOX_NOT_FOUND"
		case 413:
			code = "INBOX_TOO_LARGE"
		case 422:
			code = "INBOX_SECRET_REFUSED"
		case 429:
			code = "INBOX_RATE_LIMITED"
		}
	}
	baseMsg := ErrorMessages[code]
	if baseMsg == "" {
		if status >= 500 {
			baseMsg = fmt.Sprintf("ARK server error (HTTP %d).", status)
		} else {
			baseMsg = fmt.Sprintf("ARK returned HTTP %d.", status)
		}
	}
	if code == "INBOX_RATE_LIMITED" && retryPtr != nil {
		baseMsg = fmt.Sprintf("ARK rate limit reached. Try again in %d s.", int(math.Ceil(*retryPtr)))
	}
	detail = cutRunes(detail, 300)
	if detail != "" && !strings.Contains(baseMsg, detail) {
		baseMsg += " (" + detail + ")"
	}
	if code == "" {
		code = fmt.Sprintf("HTTP_%d", status)
	}
	return &ArkError{Message: baseMsg, Code: code, Status: status, RetryAfter: retryPtr}
}

func (c *Client) pushWithRetry(ctx context.Context, payload map[string]any, attempts int, maxWait time.Duration) (map[string]any, error) {
	if attempts <= 0 {
		attempts = 3
	}
	if maxWait <= 0 {
		maxWait = 5 * time.Second
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		res, err := c.doRequest(ctx, http.MethodPost, "/api/inbox/v1/items", payload)
		if err == nil {
			return res, nil
		}
		var aerr *ArkError
		if !errors.As(err, &aerr) || !aerr.Retryable() || attempt == attempts {
			return nil, err
		}
		wait := time.Duration(1<<uint(attempt-1)) * time.Second
		if aerr.RetryAfter != nil {
			wait = time.Duration(*aerr.RetryAfter * float64(time.Second))
		}
		if wait > maxWait {
			return nil, err
		}
		c.sleep(wait)
	}
	return nil, errors.New("ark: retry exhausted")
}

// Ping validates the configured ARK URL and Inbox push token.
func (c *Client) Ping(ctx context.Context) (map[string]any, error) {
	return c.doRequest(ctx, http.MethodGet, "/api/inbox/v1/ping", nil)
}

// MapKind converts an InfoHub unit kind to an ARK item kind.
func MapKind(kind string) string {
	if mapped, ok := KindMap[kind]; ok {
		return mapped
	}
	return "note"
}

// MapSource converts an InfoHub source name to its ARK origin_source value.
func MapSource(source string) string {
	if mapped, ok := SourceMap[source]; ok {
		return mapped
	}
	return source
}

// UnitTags strips hidden namespace tags, deduplicates, truncates each to MaxTag runes, and caps at MaxTags.
func UnitTags(tags []string) []string {
	out := make([]string, 0, min(len(tags), MaxTags))
	seen := map[string]bool{}
	for _, tag := range tags {
		skip := false
		for _, pfx := range HiddenTagPrefixes {
			if strings.HasPrefix(tag, pfx) {
				skip = true
				break
			}
		}
		if skip || seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, cutRunes(tag, MaxTag))
		if len(out) == MaxTags {
			break
		}
	}
	return out
}

// Redact replaces obvious private keys, API tokens, and credential fields with "[redacted]".
func Redact(text string) string {
	out := text
	for _, re := range secretPatterns {
		out = re.ReplaceAllString(out, "[redacted]")
	}
	return secretFieldRE.ReplaceAllString(out, "${1}${2}[redacted]")
}

// ContainsSecret reports whether text appears to contain a private key, token, or password field.
func ContainsSecret(text string) bool {
	for _, re := range secretPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	return secretFieldRE.MatchString(text)
}

func cutRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit-1]) + "…"
}
