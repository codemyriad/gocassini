package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// LLMConfig holds settings for an OpenAI-compatible chat completions endpoint,
// used for meeting summaries and generated insights.
type LLMConfig struct {
	APIKey     string
	BaseURL    string // e.g. "https://openrouter.ai/api/v1"
	Model      string // e.g. "openai/gpt-4o-mini"
	TimeoutSec int
	MaxTokens  int
	// Disabled turns this capability off regardless of the rest of the
	// config. It is explicit rather than inferred from a missing key,
	// because a self-hosted endpoint legitimately has no key.
	Disabled bool
}

// Default request bounds, used when a config leaves them unset. The timeout is
// generous because a CPU-bound local model is far slower than a hosted one.
const (
	defaultLLMTimeoutSec = 900
	defaultLLMMaxTokens  = 4096
)

// DefaultLLMConfig returns an LLMConfig with the default model and request
// bounds. The endpoint fields are left to the caller.
func DefaultLLMConfig() LLMConfig {
	return LLMConfig{
		Model:      "openai/gpt-4o-mini",
		TimeoutSec: defaultLLMTimeoutSec,
		MaxTokens:  defaultLLMMaxTokens,
	}
}

// IsConfigured returns true if the config has enough to make API calls.
//
// An API key is deliberately not required: a self-hosted OpenAI-compatible
// server (llama.cpp, vLLM, Ollama) usually has none, and demanding one here
// silently disabled the whole capability for those endpoints.
func (c LLMConfig) IsConfigured() bool {
	return !c.Disabled && c.BaseURL != ""
}

// Segment is a contiguous block of speech from one speaker.
type Segment struct {
	SpeakerID string
	StartMS   int64
	EndMS     int64
	Text      string
	Words     []Word
}

// APIError is the endpoint's own refusal: it answered, and the answer was no.
//
// Typed rather than formatted into a string because a caller has to be able to
// tell "the provider said no" — a missing key, a quota, a model that does not
// exist — from "the call never completed", which is a timeout or a dead host.
// Those need different words in front of a user and, for `cassini insight run`,
// different exit codes. The message is unchanged from the fmt.Errorf it
// replaced, so nothing that reads the text sees a difference.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API returned %d: %s", e.StatusCode, e.Body)
}

// TruncatedError is a reply the model stopped writing before it was done: the
// endpoint answered 200 and `finish_reason` was "length", so the bytes in
// `content` end wherever the output limit fell, and nothing in them says so.
//
// Typed, because it must never be recorded as a success: a summary or an insight
// that ends mid-sentence with no mark on it is worse than a failure, and it is
// the one provider failure a larger max_tokens on the endpoint fixes (D-740).
type TruncatedError struct {
	MaxTokens int
}

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("the answer was cut off at the model's output limit (max_tokens=%d)", e.MaxTokens)
}

// ChatCompletion sends one system and user message to the configured
// OpenAI-compatible endpoint and returns the reply.
//
// Exported because the meeting summary is no longer the only caller: the
// insight seam (D-656) assembles its own prompt from a context bundle and has
// no transcript structs to hand BuildMeetingSummary. Sending prompt text is the
// smallest thing that seam needs from this package, so it is the only thing it
// gets.
func ChatCompletion(ctx context.Context, cfg LLMConfig, system, user string) (string, error) {
	return chatCompletion(ctx, &http.Client{}, cfg, system, user, chatOptions{})
}

type chatOptions struct {
	maxBytes        int64
	disableThinking bool
}

func chatCompletion(ctx context.Context, client *http.Client, cfg LLMConfig, system, user string, opts chatOptions) (string, error) {
	maxTokens := cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultLLMMaxTokens
	}

	payload := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"temperature": 0,
		"max_tokens":  maxTokens,
	}
	if opts.disableThinking {
		payload["chat_template_kwargs"] = map[string]bool{"enable_thinking": false}
	}
	reqBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	timeoutSec := cfg.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultLLMTimeoutSec
	}
	timeout := time.Duration(timeoutSec) * time.Second
	client.Timeout = timeout

	url := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		// Omitted entirely when unset: some self-hosted servers reject an
		// empty bearer token rather than ignoring it.
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	req.Header.Set("HTTP-Referer", "https://github.com/gocassini")
	req.Header.Set("X-Title", "gocassini")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("HTTP POST to %s: %w", url, err)
	}
	defer resp.Body.Close()

	maxBytes := opts.maxBytes
	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(reader, maxBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("read completion: %w", err)
	}
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		return "", fmt.Errorf("completion response exceeds %d bytes", maxBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return "", &APIError{StatusCode: resp.StatusCode, Body: truncate(string(body), 400)}
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("parse API response: %w", err)
	}
	if len(result.Choices) == 0 {
		return "", fmt.Errorf("no choices in API response")
	}
	// "length" is the one finish reason that leaves a plausible-looking body
	// behind. The content is discarded with the error: a caller that wrote it
	// down anyway would be publishing half a document with no mark on it.
	if result.Choices[0].FinishReason == "length" {
		return "", &TruncatedError{MaxTokens: maxTokens}
	}
	return result.Choices[0].Message.Content, nil
}
