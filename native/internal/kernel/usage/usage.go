// Package usage normalizes model provider accounting into the KernelUsage contract.
// A single provider stream yields one final record. Add only independent records.
package usage

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Usage mirrors src/kernel/contracts.js. Input excludes both cache reads and writes.
// Reasoning is already included in Output. Total can differ from the sum of fields.
type Usage struct {
	Input             float64 `json:"input"`
	Output            float64 `json:"output"`
	CacheRead         float64 `json:"cacheRead"`
	CacheMiss         float64 `json:"cacheMiss"`
	CacheWrite        float64 `json:"cacheWrite"`
	TotalPromptTokens float64 `json:"totalPromptTokens"`
	Total             float64 `json:"total"`
	Cost              float64 `json:"cost"`
	CacheHitRatePct   float64 `json:"cacheHitRatePct"`
	Reasoning         float64 `json:"reasoning"`
}

// Chat normalizes a full Chat Completions usage snapshot, including compatible
// providers with explicit hit/miss counts. A newer snapshot replaces the old one.
func Chat(raw map[string]any) Usage {
	u := Usage{
		CacheRead:  number(raw["prompt_cache_hit_tokens"], detail(raw, "prompt_tokens_details")["cached_tokens"], raw["cache_read_input_tokens"]),
		CacheWrite: number(raw["prompt_cache_write_tokens"], raw["cache_creation_input_tokens"]),
		Output:     number(raw["completion_tokens"], raw["output_tokens"]),
		Reasoning:  number(detail(raw, "completion_tokens_details")["reasoning_tokens"]),
		Total:      number(raw["total_tokens"]),
	}
	u.Input = number(raw["prompt_cache_miss_tokens"])
	if u.Input == 0 {
		prompt := number(raw["prompt_tokens"], raw["input_tokens"])
		u.Input = max(0, prompt-u.CacheRead-u.CacheWrite)
	}
	return u.finalize()
}

// Responses normalizes the usage of a terminal OpenAI Responses event.
func Responses(raw map[string]any) Usage {
	input := detail(raw, "input_tokens_details")
	u := Usage{
		CacheRead:  number(input["cached_tokens"]),
		CacheWrite: number(input["cache_write_tokens"]),
		Output:     number(raw["output_tokens"]),
		Reasoning:  number(detail(raw, "output_tokens_details")["reasoning_tokens"]),
		Total:      number(raw["total_tokens"]),
	}
	u.Input = max(0, number(raw["input_tokens"])-u.CacheRead-u.CacheWrite)
	return u.finalize()
}

// Anthropic applies one message_start or message_delta usage patch to a copy
// of the current record. Missing fields persist, explicit null or zero resets.
func Anthropic(previous Usage, raw map[string]any) Usage {
	if raw == nil {
		return previous
	}
	apply := func(dst *float64, fields map[string]any, key string) {
		if value, ok := fields[key]; ok {
			*dst = number(value)
		}
	}
	u := previous
	apply(&u.Input, raw, "input_tokens")
	apply(&u.CacheRead, raw, "cache_read_input_tokens")
	apply(&u.CacheWrite, raw, "cache_creation_input_tokens")
	apply(&u.Output, raw, "output_tokens")
	apply(&u.Reasoning, detail(raw, "output_tokens_details"), "thinking_tokens")
	u.Total, u.Cost = 0, 0
	return u.finalize()
}

func (u Usage) finalize() Usage {
	u.CacheMiss = u.Input
	u.TotalPromptTokens = u.Input + u.CacheRead + u.CacheWrite
	if u.Total == 0 {
		u.Total = u.TotalPromptTokens + u.Output
	}
	u.CacheHitRatePct = hitRate(u.CacheRead, u.TotalPromptTokens)
	return u
}

// Add preserves reported totals and recomputes a weighted hit rate.
func (u Usage) Add(v Usage) Usage {
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheMiss += v.CacheMiss
	u.CacheWrite += v.CacheWrite
	u.TotalPromptTokens += v.TotalPromptTokens
	u.Total += v.Total
	u.Cost += v.Cost
	u.Reasoning += v.Reasoning
	u.CacheHitRatePct = hitRate(u.CacheRead, u.TotalPromptTokens)
	return u
}

func hitRate(read, prompt float64) float64 {
	if prompt <= 0 {
		return 0
	}
	return read / prompt * 100
}

func detail(raw map[string]any, key string) map[string]any {
	fields, _ := raw[key].(map[string]any)
	return fields
}

// Pick the first non-null alias before conversion. Accept JSON numbers from
// both Decoder modes and decimal strings from compatible gateways.
func number(aliases ...any) float64 {
	for _, value := range aliases {
		var n float64
		switch v := value.(type) {
		case nil:
			continue
		case float64:
			n = v
		case int:
			n = float64(v)
		case json.Number:
			n, _ = v.Float64()
		case string:
			n, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
		case bool:
			if v {
				n = 1
			}
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0
		}
		return n
	}
	return 0
}
