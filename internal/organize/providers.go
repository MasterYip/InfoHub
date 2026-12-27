// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package organize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"infohub/go/internal/sqlitedb"
	"infohub/go/internal/store"
)

// TokenUsage tracks token counts reported by an LLM completion.
type TokenUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// Reply holds one model completion response.
type Reply struct {
	Text  string
	Stop  string // "end" | "max_tokens" | "refusal"
	Usage TokenUsage
}

// ProviderError classifies LLM transport and API errors.
type ProviderError struct {
	Msg       string
	Retryable bool
	Fatal     bool
}

func (e *ProviderError) Error() string { return e.Msg }

// Provider abstracts OpenAI-compatible and Anthropic completion endpoints.
type Provider interface {
	Complete(ctx context.Context, payload any, system string, schema map[string]any) (Reply, error)
}

var (
	clientCacheMu sync.Mutex
	clientCache   = map[string]*http.Client{}
)

// APIKey resolves ai.api_key, falling back to os.Getenv(ai.api_key_env).
func APIKey(ai map[string]any) string {
	if ai == nil {
		return ""
	}
	if k, _ := ai["api_key"].(string); strings.TrimSpace(k) != "" {
		return strings.TrimSpace(k)
	}
	envName, _ := ai["api_key_env"].(string)
	if envName == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(envName))
}

func httpClientForProxy(ai map[string]any) *http.Client {
	raw, _ := ai["proxy"].(string)
	key := strings.TrimSpace(raw)
	if key == "" {
		key = "direct"
	}
	timeoutSec := float64(180)
	if v, ok := asFloat(ai["timeout_seconds"]); ok && v > 0 {
		timeoutSec = v
	}
	cacheKey := fmt.Sprintf("%s|%g", key, timeoutSec)

	clientCacheMu.Lock()
	defer clientCacheMu.Unlock()
	if cl, ok := clientCache[cacheKey]; ok {
		return cl
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	low := strings.ToLower(key)
	switch low {
	case "direct", "none", "off":
		tr.Proxy = nil
	case "auto":
		tr.Proxy = http.ProxyFromEnvironment
	default:
		if u, err := url.Parse(key); err == nil {
			tr.Proxy = http.ProxyURL(u)
		} else {
			tr.Proxy = nil
		}
	}
	cl := &http.Client{
		Transport: tr,
		Timeout:   time.Duration(timeoutSec * float64(time.Second)),
	}
	clientCache[cacheKey] = cl
	return cl
}

// OpenAICompatible calls POST {base_url}/chat/completions with JSON-object output.
type OpenAICompatible struct {
	AI     map[string]any
	Key    string
	URL    string
	Client *http.Client
}

// NewOpenAICompatible constructs an OpenAICompatible provider from ai config.
func NewOpenAICompatible(ai map[string]any) (*OpenAICompatible, error) {
	key := APIKey(ai)
	if key == "" {
		return nil, &ProviderError{Msg: "API key is not configured in Settings or the configured environment variable", Fatal: true}
	}
	base, _ := ai["base_url"].(string)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	return &OpenAICompatible{
		AI:     ai,
		Key:    key,
		URL:    base + "/chat/completions",
		Client: httpClientForProxy(ai),
	}, nil
}

// Complete executes one OpenAI-compatible JSON completion call.
func (p *OpenAICompatible) Complete(ctx context.Context, payload any, system string, schema map[string]any) (Reply, error) {
	if system == "" {
		system = SystemPrompt
	}
	if schema == nil {
		schema = UnitSchema
	}
	schemaBytes, _ := json.Marshal(schema)
	sysPrompt := system + "\nReply with one JSON object only, matching this JSON Schema:\n" + string(schemaBytes)
	userBytes, err := json.Marshal(payload)
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("marshal payload: %v", err), Fatal: true}
	}
	model, _ := p.AI["model"].(string)
	maxTokens := 8000
	if v, ok := asFloat(p.AI["max_tokens"]); ok && v > 0 {
		maxTokens = int(v)
	}
	body, err := json.Marshal(map[string]any{
		"model":           model,
		"max_tokens":      maxTokens,
		"response_format": map[string]any{"type": "json_object"},
		"stream":          false,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": string(userBytes)},
		},
	})
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("marshal request: %v", err), Fatal: true}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(body))
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("request build: %v", err), Fatal: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.Key)

	resp, err := p.Client.Do(req)
	if err != nil {
		return Reply{}, &ProviderError{Msg: "connection: " + err.Error(), Retryable: true}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		code := resp.StatusCode
		switch code {
		case 401, 403:
			envName, _ := p.AI["api_key_env"].(string)
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("HTTP %d: check %s", code, envName), Fatal: true}
		case 402:
			return Reply{}, &ProviderError{Msg: "HTTP 402: insufficient balance", Fatal: true}
		case 404:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("HTTP 404: model or endpoint not found (%s)", model), Fatal: true}
		default:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("HTTP %d", code), Retryable: code == 429 || code >= 500}
		}
	}

	var data struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens         int64 `json:"prompt_tokens"`
			CompletionTokens     int64 `json:"completion_tokens"`
			PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
			PromptTokensDetails  struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return Reply{}, &ProviderError{Msg: "invalid provider response JSON", Retryable: true}
	}
	text := ""
	stop := "end"
	if len(data.Choices) > 0 {
		text = data.Choices[0].Message.Content
		switch data.Choices[0].FinishReason {
		case "length":
			stop = "max_tokens"
		case "content_filter":
			stop = "refusal"
		}
	}
	cacheHit := data.Usage.PromptCacheHitTokens
	if cacheHit == 0 {
		cacheHit = data.Usage.PromptTokensDetails.CachedTokens
	}
	inTok := max(0, data.Usage.PromptTokens-cacheHit)
	return Reply{
		Text: text,
		Stop: stop,
		Usage: TokenUsage{
			Input:     inTok,
			Output:    data.Usage.CompletionTokens,
			CacheRead: cacheHit,
		},
	}, nil
}

// Anthropic calls POST {base_url}/v1/messages with prompt caching and JSON output.
type Anthropic struct {
	AI     map[string]any
	Key    string
	URL    string
	Client *http.Client
}

// NewAnthropic constructs an Anthropic Messages API provider.
func NewAnthropic(ai map[string]any) (*Anthropic, error) {
	key := APIKey(ai)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	}
	if key == "" {
		return nil, &ProviderError{Msg: "ANTHROPIC_API_KEY is not configured", Fatal: true}
	}
	base, _ := ai["base_url"].(string)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || strings.Contains(base, "api.deepseek.com") {
		base = "https://api.anthropic.com"
	}
	return &Anthropic{
		AI:     ai,
		Key:    key,
		URL:    base + "/v1/messages",
		Client: httpClientForProxy(ai),
	}, nil
}

// Complete executes one Anthropic Messages API call.
func (p *Anthropic) Complete(ctx context.Context, payload any, system string, schema map[string]any) (Reply, error) {
	if system == "" {
		system = SystemPrompt
	}
	if schema == nil {
		schema = UnitSchema
	}
	userBytes, err := json.Marshal(payload)
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("marshal payload: %v", err), Fatal: true}
	}
	model, _ := p.AI["model"].(string)
	maxTokens := 16000
	if v, ok := asFloat(p.AI["max_tokens"]); ok && v > 0 {
		maxTokens = int(v)
	}
	effort, _ := p.AI["effort"].(string)
	if effort == "" {
		effort = "low"
	}
	body, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"system": []map[string]any{
			{"type": "text", "text": system, "cache_control": map[string]string{"type": "ephemeral"}},
		},
		"output_config": map[string]any{
			"effort": effort,
			"format": map[string]any{"type": "json_schema", "schema": schema},
		},
		"messages": []map[string]string{
			{"role": "user", "content": string(userBytes)},
		},
	})
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("marshal request: %v", err), Fatal: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, bytes.NewReader(body))
	if err != nil {
		return Reply{}, &ProviderError{Msg: fmt.Sprintf("request build: %v", err), Fatal: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", p.Key)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := p.Client.Do(req)
	if err != nil {
		return Reply{}, &ProviderError{Msg: "connection error", Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		code := resp.StatusCode
		switch code {
		case 401, 403:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("HTTP %d: check ANTHROPIC_API_KEY", code), Fatal: true}
		case 404:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("model not found: %s", model), Fatal: true}
		case 400:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("BadRequest: %s", truncRunes(string(raw), 200))}
		case 429:
			return Reply{}, &ProviderError{Msg: "rate limited", Retryable: true}
		default:
			return Reply{}, &ProviderError{Msg: fmt.Sprintf("HTTP %d", code), Retryable: code >= 500}
		}
	}

	var data struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return Reply{}, &ProviderError{Msg: "invalid provider response JSON", Retryable: true}
	}
	text := ""
	for _, b := range data.Content {
		if b.Type == "text" {
			text = b.Text
			break
		}
	}
	stop := "end"
	switch data.StopReason {
	case "refusal":
		stop = "refusal"
	case "max_tokens":
		stop = "max_tokens"
	}
	return Reply{
		Text: text,
		Stop: stop,
		Usage: TokenUsage{
			Input:      data.Usage.InputTokens,
			Output:     data.Usage.OutputTokens,
			CacheRead:  data.Usage.CacheReadInputTokens,
			CacheWrite: data.Usage.CacheCreationInputTokens,
		},
	}, nil
}

// NewProvider creates the configured AI provider ("openai_compatible" or "anthropic").
func NewProvider(ai map[string]any) (Provider, error) {
	kind, _ := ai["provider"].(string)
	if kind == "" {
		kind = "openai_compatible"
	}
	switch kind {
	case "anthropic":
		return NewAnthropic(ai)
	case "openai_compatible":
		return NewOpenAICompatible(ai)
	default:
		return nil, &ProviderError{Msg: fmt.Sprintf("unknown ai.provider: %s", kind), Fatal: true}
	}
}

// SpentToday returns total USD recorded in llm_usage for today's date (local ISO).
func SpentToday(ctx context.Context, st *store.Store) (float64, error) {
	today := time.Now().Format("2006-01-02")
	var spent float64
	err := st.DB().Read(ctx, func(q sqlitedb.Querier) error {
		row, ok, err := sqlitedb.QueryOne(ctx, q,
			"SELECT coalesce(sum(cost_usd), 0) AS s FROM llm_usage WHERE day=?", today)
		if err != nil || !ok {
			return err
		}
		spent = row.Float("s")
		return nil
	})
	return spent, err
}

// RecordUsage calculates USD cost from ai.price_usd_per_mtok and upserts llm_usage.
func RecordUsage(ctx context.Context, st *store.Store, ai map[string]any, u TokenUsage) (float64, error) {
	prices, _ := ai["price_usd_per_mtok"].(map[string]any)
	pin, _ := asFloat(prices["input"])
	pout, _ := asFloat(prices["output"])
	pcr, ok := asFloat(prices["cache_read"])
	if !ok {
		pcr = pin * 0.1
	}
	cost := (float64(u.Input)*pin +
		float64(u.Output)*pout +
		float64(u.CacheRead)*pcr +
		float64(u.CacheWrite)*pin*1.25) / 1e6
	day := time.Now().Format("2006-01-02")
	model, _ := ai["model"].(string)
	err := st.DB().WriteTx(ctx, func(q sqlitedb.Querier) error {
		_, err := q.ExecContext(ctx, `
			INSERT INTO llm_usage(day, model, requests, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd)
			VALUES(?, ?, 1, ?, ?, ?, ?, ?)
			ON CONFLICT(day, model) DO UPDATE SET
			  requests=requests+1,
			  input_tokens=input_tokens+excluded.input_tokens,
			  output_tokens=output_tokens+excluded.output_tokens,
			  cache_read_tokens=cache_read_tokens+excluded.cache_read_tokens,
			  cache_write_tokens=cache_write_tokens+excluded.cache_write_tokens,
			  cost_usd=cost_usd+excluded.cost_usd`,
			day, model, u.Input, u.Output, u.CacheRead, u.CacheWrite, cost)
		return err
	})
	return cost, err
}

func (s *Service) aiConfig() map[string]any {
	if s.cfg == nil {
		return map[string]any{}
	}
	v, _ := s.cfg.Get("ai")
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func asProviderError(err error) (*ProviderError, bool) {
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

func truncRunes(s string, maxR int) string {
	r := []rune(s)
	if len(r) <= maxR {
		return s
	}
	return string(r[:maxR])
}
