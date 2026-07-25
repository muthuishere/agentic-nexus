package gateway

import (
	"encoding/json"
	"net/http"
)

// Dialect names and their hub mount points. A toolnexus agent sets
// LLMOptions.BaseURL to <hub>+OpenAIPrefix (or AnthropicPrefix) and needs no
// other change — the dialect appends its own path (ADR 0002 decision 1, S1).
const (
	DialectOpenAI    = "openai"
	DialectAnthropic = "anthropic"

	OpenAIPrefix    = "/llm/openai/v1"
	AnthropicPrefix = "/llm/anthropic/v1"
)

// dialect is the per-provider wire difference: how the credential is injected
// and how usage is read back. ADR 0002 friction #2 is exactly this seam —
// anthropic uses x-api-key, not Authorization: Bearer.
type dialect struct {
	name   string
	prefix string
	// inject sets the provider credential on the OUTBOUND header. It is called
	// with a value read from the environment at request time; the value is never
	// retained anywhere else.
	inject func(h http.Header, key string)
	// usage parses token accounting from a response (or one SSE frame) body.
	usage func(body []byte) Usage
}

var dialects = []dialect{
	{
		name:   DialectOpenAI,
		prefix: OpenAIPrefix,
		inject: func(h http.Header, key string) {
			h.Set("Authorization", "Bearer "+key)
		},
		usage: func(body []byte) Usage {
			var parsed struct {
				Usage struct {
					PromptTokens     int `json:"prompt_tokens"`
					CompletionTokens int `json:"completion_tokens"`
					TotalTokens      int `json:"total_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(body, &parsed) != nil {
				return Usage{}
			}
			return Usage{
				PromptTokens:     parsed.Usage.PromptTokens,
				CompletionTokens: parsed.Usage.CompletionTokens,
				TotalTokens:      parsed.Usage.TotalTokens,
			}
		},
	},
	{
		name:   DialectAnthropic,
		prefix: AnthropicPrefix,
		inject: func(h http.Header, key string) {
			h.Set("x-api-key", key)
			if h.Get("anthropic-version") == "" {
				h.Set("anthropic-version", defaultAnthropicVersion)
			}
		},
		usage: func(body []byte) Usage {
			// Anthropic reports usage on the message and, when streaming, on
			// message_start (input) + message_delta (output).
			var parsed struct {
				Usage struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
				Message struct {
					Usage struct {
						InputTokens  int `json:"input_tokens"`
						OutputTokens int `json:"output_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(body, &parsed) != nil {
				return Usage{}
			}
			in, out := parsed.Usage.InputTokens, parsed.Usage.OutputTokens
			if in == 0 {
				in = parsed.Message.Usage.InputTokens
			}
			if out == 0 {
				out = parsed.Message.Usage.OutputTokens
			}
			return Usage{PromptTokens: in, CompletionTokens: out}
		},
	},
}

// defaultAnthropicVersion is sent when the caller did not pick one.
const defaultAnthropicVersion = "2023-06-01"

// forwardedHeaders is the allowlist of caller headers that reach the provider.
// Anything not listed — Authorization, x-api-key, cookies, X-Nexus-* — is
// dropped, so a caller can neither smuggle a credential upstream nor override
// the injected one.
var forwardedHeaders = []string{
	"Content-Type",
	"Accept",
	"anthropic-version",
	"anthropic-beta",
	"OpenAI-Beta",
}

// responseHeaders is the allowlist copied from the provider back to the caller.
var responseHeaders = []string{
	"Content-Type",
	"Cache-Control",
}
