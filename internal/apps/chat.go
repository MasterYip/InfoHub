// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
package apps

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"infohub/go/internal/config"
	"infohub/go/internal/organize"
)

const chatSystemPrompt = `You are InfoHub's personal assistant. You have read and write tools for the user's info units, messages, tags, graph, and briefs.
Cite referenced info units as [[u:<id>]] so the UI links them. Be concise, accurate, and never invent facts.`

// ChatMessage mirrors one OpenAI chat message.
type ChatMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	Name       string           `json:"name,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []openaiToolCall `json:"tool_calls,omitempty"`
}

type openaiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// StreamEvent is emitted by ChatStream as JSON SSE payloads.
type StreamEvent struct {
	Type    string   `json:"type"` // "reasoning" | "delta" | "status" | "error" | "done"
	Text    string   `json:"text,omitempty"`
	Changes []string `json:"changes,omitempty"`
	Cost    float64  `json:"cost,omitempty"`
}

// ChatResult is returned by Chat.
type ChatResult struct {
	Reply     string   `json:"reply"`
	Changes   []string `json:"changes"`
	Cost      float64  `json:"cost"`
	ToolCalls int      `json:"tool_calls"`
}

// ChatClient calls an OpenAI-compatible /chat/completions endpoint with the 13 InfoHub tools.
type ChatClient struct {
	Cfg   *config.Config
	Svc   *organize.Service
	Tools *ToolRegistry
	HTTP  *http.Client
}

// NewChatClient constructs a ChatClient backed by cfg, svc, and tools.
func NewChatClient(cfg *config.Config, svc *organize.Service, tools *ToolRegistry) *ChatClient {
	if tools == nil {
		tools = DefaultTools()
	}
	return &ChatClient{Cfg: cfg, Svc: svc, Tools: tools}
}

func (c *ChatClient) aiConfig() map[string]any {
	if c.Cfg == nil {
		return map[string]any{}
	}
	raw, _ := c.Cfg.Get("ai")
	m, _ := raw.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (c *ChatClient) httpClient(ai map[string]any) *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	timeout := 180 * time.Second
	if sec, ok := floatArg(ai, "timeout_seconds"); ok && sec > 0 {
		timeout = time.Duration(sec * float64(time.Second))
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	proxy := strings.TrimSpace(strArg(ai, "proxy"))
	switch strings.ToLower(proxy) {
	case "", "direct", "none", "off":
		tr.Proxy = nil
	case "auto":
		tr.Proxy = http.ProxyFromEnvironment
	default:
		if u, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		} else {
			tr.Proxy = nil
		}
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

func (c *ChatClient) endpointAndAuth(ai map[string]any) (endpoint, apiKey, model string, err error) {
	apiKey = organize.APIKey(ai)
	if apiKey == "" {
		return "", "", "", errors.New("AI API key is not configured")
	}
	base := strings.TrimRight(strArg(ai, "base_url"), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	model = strArg(ai, "model")
	if model == "" {
		model = "deepseek-flash"
	}
	return base + "/chat/completions", apiKey, model, nil
}

func (c *ChatClient) checkBudget(ctx context.Context, ai map[string]any) error {
	if c.Svc == nil || c.Svc.Store() == nil {
		return nil
	}
	budget := 1.0
	if b, ok := floatArg(ai, "daily_budget_usd"); ok {
		budget = b
	}
	spent, err := organize.SpentToday(ctx, c.Svc.Store())
	if err != nil {
		return err
	}
	if spent >= budget {
		return fmt.Errorf("daily AI budget reached ($%.4f / $%.2f)", spent, budget)
	}
	return nil
}

func buildMessages(input []ChatMessage) []ChatMessage {
	msgs := make([]ChatMessage, 0, len(input)+1)
	msgs = append(msgs, ChatMessage{Role: "system", Content: chatSystemPrompt})
	for _, m := range input {
		if m.Role == "user" || m.Role == "assistant" {
			msgs = append(msgs, ChatMessage{Role: m.Role, Content: m.Content})
		}
	}
	return msgs
}

// Chat executes a non-streaming tool-calling chat completion.
func (c *ChatClient) Chat(ctx context.Context, input []ChatMessage) (ChatResult, error) {
	ai := c.aiConfig()
	if err := c.checkBudget(ctx, ai); err != nil {
		return ChatResult{}, err
	}
	endpoint, key, model, err := c.endpointAndAuth(ai)
	if err != nil {
		return ChatResult{}, err
	}
	client := c.httpClient(ai)
	msgs := buildMessages(input)
	toolSchemas := c.Tools.OpenAITools()
	res := ChatResult{Changes: []string{}}

	for round := 0; round <= MaxToolCalls; round++ {
		if err := c.checkBudget(ctx, ai); err != nil {
			return res, err
		}
		payload, _ := json.Marshal(map[string]any{
			"model":    model,
			"messages": msgs,
			"tools":    toolSchemas,
			"stream":   false,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return res, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			return res, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return res, readErr
		}
		if resp.StatusCode >= 400 {
			return res, fmt.Errorf("chat provider HTTP %d", resp.StatusCode)
		}
		var out struct {
			Choices []struct {
				Message struct {
					Content   string           `json:"content"`
					ToolCalls []openaiToolCall `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens         int64 `json:"prompt_tokens"`
				CompletionTokens     int64 `json:"completion_tokens"`
				PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return res, fmt.Errorf("invalid chat provider response: %w", err)
		}
		if c.Svc != nil && c.Svc.Store() != nil {
			cost, _ := organize.RecordUsage(ctx, c.Svc.Store(), ai, organize.TokenUsage{
				Input:     max(0, out.Usage.PromptTokens-out.Usage.PromptCacheHitTokens),
				Output:    out.Usage.CompletionTokens,
				CacheRead: out.Usage.PromptCacheHitTokens,
			})
			res.Cost += cost
		}
		if len(out.Choices) == 0 {
			break
		}
		msg := out.Choices[0].Message
		if len(msg.ToolCalls) == 0 || round == MaxToolCalls {
			res.Reply = strings.TrimSpace(StripDSML(msg.Content))
			return res, nil
		}
		msgs = append(msgs, ChatMessage{Role: "assistant", Content: msg.Content, ToolCalls: msg.ToolCalls})
		for _, tc := range msg.ToolCalls {
			if res.ToolCalls >= MaxToolCalls {
				msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Content: `{"error":"tool call limit reached"}`})
				continue
			}
			res.ToolCalls++
			toolOut, changed := c.execTool(ctx, tc)
			if changed {
				res.Changes = append(res.Changes, tc.Function.Name)
			}
			msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Content: toolOut})
		}
	}
	return res, nil
}

// ChatStream executes a streaming SSE tool-calling chat completion, invoking
// emit for each StreamEvent.
func (c *ChatClient) ChatStream(ctx context.Context, input []ChatMessage, emit func(StreamEvent)) error {
	ai := c.aiConfig()
	if err := c.checkBudget(ctx, ai); err != nil {
		emit(StreamEvent{Type: "error", Text: err.Error()})
		return err
	}
	endpoint, key, model, err := c.endpointAndAuth(ai)
	if err != nil {
		emit(StreamEvent{Type: "error", Text: err.Error()})
		return err
	}
	client := c.httpClient(ai)
	msgs := buildMessages(input)
	toolSchemas := c.Tools.OpenAITools()
	changes := []string{}
	totalCost := 0.0
	usedCalls := 0

	for round := 0; round <= MaxToolCalls; round++ {
		if err := c.checkBudget(ctx, ai); err != nil {
			emit(StreamEvent{Type: "error", Text: err.Error()})
			return err
		}
		payload, _ := json.Marshal(map[string]any{
			"model":          model,
			"messages":       msgs,
			"tools":          toolSchemas,
			"stream":         true,
			"stream_options": map[string]any{"include_usage": true},
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			emit(StreamEvent{Type: "error", Text: err.Error()})
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			emit(StreamEvent{Type: "error", Text: err.Error()})
			return err
		}
		if resp.StatusCode >= 400 {
			resp.Body.Close()
			msg := fmt.Sprintf("chat provider HTTP %d", resp.StatusCode)
			emit(StreamEvent{Type: "error", Text: msg})
			return errors.New(msg)
		}

		var contentBuf strings.Builder
		var holdBuf strings.Builder
		inDSML := false
		toolCalls := map[int]*openaiToolCall{}
		var toolOrder []int
		var usage organize.TokenUsage
		flushHold := func(force bool) {
			if inDSML || holdBuf.Len() == 0 {
				return
			}
			s := holdBuf.String()
			if idx := strings.Index(s, "DSML"); idx >= 0 {
				prefix := StripDSML(s)
				if prefix != "" {
					emit(StreamEvent{Type: "delta", Text: prefix})
				}
				inDSML = true
				holdBuf.Reset()
				return
			}
			if !force && (strings.Contains(s, "<|") || strings.Contains(s, "<｜") || strings.HasSuffix(s, "<")) {
				return
			}
			holdBuf.Reset()
			emit(StreamEvent{Type: "delta", Text: s})
		}

		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(line[5:])
			if data == "" || data == "[DONE]" {
				continue
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
						ToolCalls        []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Type     string `json:"type"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
				Usage *struct {
					PromptTokens         int64 `json:"prompt_tokens"`
					CompletionTokens     int64 `json:"completion_tokens"`
					PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				continue
			}
			if chunk.Usage != nil {
				usage = organize.TokenUsage{
					Input:     max(0, chunk.Usage.PromptTokens-chunk.Usage.PromptCacheHitTokens),
					Output:    chunk.Usage.CompletionTokens,
					CacheRead: chunk.Usage.PromptCacheHitTokens,
				}
			}
			if len(chunk.Choices) == 0 {
				continue
			}
			d := chunk.Choices[0].Delta
			if d.ReasoningContent != "" {
				emit(StreamEvent{Type: "reasoning", Text: d.ReasoningContent})
			}
			if d.Content != "" {
				contentBuf.WriteString(d.Content)
				if !inDSML {
					holdBuf.WriteString(d.Content)
					flushHold(false)
				}
			}
			for _, tc := range d.ToolCalls {
				cur, ok := toolCalls[tc.Index]
				if !ok {
					cur = &openaiToolCall{ID: tc.ID, Type: "function"}
					toolCalls[tc.Index] = cur
					toolOrder = append(toolOrder, tc.Index)
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Function.Name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					cur.Function.Arguments += tc.Function.Arguments
				}
			}
		}
		resp.Body.Close()
		if err := sc.Err(); err != nil {
			emit(StreamEvent{Type: "error", Text: err.Error()})
			return err
		}
		flushHold(true)
		if c.Svc != nil && c.Svc.Store() != nil && (usage.Input > 0 || usage.Output > 0 || usage.CacheRead > 0) {
			cost, _ := organize.RecordUsage(ctx, c.Svc.Store(), ai, usage)
			totalCost += cost
		}
		if len(toolOrder) == 0 || round == MaxToolCalls {
			emit(StreamEvent{Type: "done", Changes: changes, Cost: totalCost})
			return nil
		}
		calls := make([]openaiToolCall, 0, len(toolOrder))
		for _, idx := range toolOrder {
			calls = append(calls, *toolCalls[idx])
		}
		msgs = append(msgs, ChatMessage{Role: "assistant", Content: StripDSML(contentBuf.String()), ToolCalls: calls})
		for _, tc := range calls {
			if usedCalls >= MaxToolCalls {
				msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Content: `{"error":"tool call limit reached"}`})
				continue
			}
			usedCalls++
			emit(StreamEvent{Type: "status", Text: "Running " + tc.Function.Name + "…"})
			toolOut, changed := c.execTool(ctx, tc)
			if changed {
				changes = append(changes, tc.Function.Name)
			}
			msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Content: toolOut})
		}
	}
	emit(StreamEvent{Type: "done", Changes: changes, Cost: totalCost})
	return nil
}

func (c *ChatClient) execTool(ctx context.Context, tc openaiToolCall) (string, bool) {
	def, ok := c.Tools.Get(tc.Function.Name)
	if !ok {
		return `{"error":"unknown tool"}`, false
	}
	var args map[string]any
	if strings.TrimSpace(tc.Function.Arguments) != "" {
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			b, _ := json.Marshal(map[string]string{"error": "invalid tool arguments"})
			return string(b), false
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	out, changed, err := def.Handler(ctx, c.Svc, args)
	if err != nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		return string(b), false
	}
	b, err := json.Marshal(AnnotateRefs(out))
	if err != nil {
		return `{"error":"failed to encode result"}`, changed
	}
	if len(b) > 64<<10 {
		return string(b[:64<<10]), changed
	}
	return string(b), changed
}
