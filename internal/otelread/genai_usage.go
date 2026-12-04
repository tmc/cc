package otelread

import (
	"fmt"
	"math"

	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/otlpwire"
)

// spanUsage converts the producer's prompt count to cc's disjoint buckets.
// Zero is a reported count. A span without any token counts has no Usage.
func spanUsage(attrs map[string]any, resource []otlpwire.KeyValue) (*ccmodel.Usage, error) {
	const (
		input      = "gen_ai.usage.input_tokens"
		write      = "gen_ai.usage.cache_write.input_tokens"
		creation   = "gen_ai.usage.cache_creation.input_tokens"
		write5m    = "cc.usage.cache_write_5m"
		write1h    = "cc.usage.cache_write_1h"
		convention = "cc.usage.input_inclusive"
	)
	var u ccmodel.Usage
	var detail ccmodel.CacheCreationDetail
	var oldWrite int
	var present bool
	for _, field := range []struct {
		name string
		dst  *int
	}{
		{input, &u.InputTokens},
		{"gen_ai.usage.output_tokens", &u.OutputTokens},
		{"gen_ai.usage.cache_read.input_tokens", &u.CacheReadInputTokens},
		{write, &u.CacheCreationInputTokens},
		{creation, &oldWrite},
		{write5m, &detail.Ephemeral5mInputTokens},
		{write1h, &detail.Ephemeral1hInputTokens},
	} {
		v, ok := attrs[field.name]
		if !ok {
			continue
		}
		n, ok := v.(int64) // otlpwire.AnyValue.Value decodes intValue as int64.
		if !ok || n < 0 || n > math.MaxInt {
			return nil, fmt.Errorf("invalid token count for %s", field.name)
		}
		*field.dst = int(n)
		present = true
	}
	if !present {
		return nil, nil
	}
	u.ServiceTier, _ = attrs["gen_ai.response.service_tier"].(string)
	if _, ok := attrs[creation]; ok {
		if _, ok := attrs[write]; ok && oldWrite != u.CacheCreationInputTokens {
			return nil, fmt.Errorf("cc.usage.inconsistent: %s disagrees with %s", creation, write)
		}
		u.CacheCreationInputTokens = oldWrite
	}
	if attrs[write5m] != nil || attrs[write1h] != nil {
		u.CacheCreation = &detail
		if detail.Ephemeral5mInputTokens > math.MaxInt-detail.Ephemeral1hInputTokens {
			return nil, fmt.Errorf("cc.usage.inconsistent: cache write count overflows int")
		}
		minWrite := detail.Ephemeral5mInputTokens + detail.Ephemeral1hInputTokens
		if attrs[creation] == nil && attrs[write] == nil {
			u.CacheCreationInputTokens = minWrite
		} else if minWrite > u.CacheCreationInputTokens {
			return nil, fmt.Errorf("cc.usage.inconsistent: cache write lifetimes exceed total cache writes")
		}
	}

	// GenAI v0.1.0 includes cache reads and writes. Seshi exports the
	// uncached input instead. An explicit convention overrides that default.
	inclusive := true
	explicit, hasRule := attrs[convention]
	for _, kv := range resource {
		switch kv.Key {
		case "seshi.schema":
			inclusive = false
		case convention:
			if !hasRule {
				explicit, hasRule = kv.Value.Value(), true
			}
		}
	}
	if hasRule {
		var ok bool
		if inclusive, ok = explicit.(bool); !ok {
			return nil, fmt.Errorf("invalid boolean for %s", convention)
		}
	}
	if attrs[input] != nil && inclusive {
		if u.CacheReadInputTokens > u.InputTokens || u.CacheCreationInputTokens > u.InputTokens-u.CacheReadInputTokens {
			return nil, fmt.Errorf("cc.usage.inconsistent: input tokens %d below cache reads %d plus writes %d",
				u.InputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens)
		}
		u.InputTokens -= u.CacheReadInputTokens + u.CacheCreationInputTokens
	}
	// Consumers sum the four buckets with int arithmetic.
	total := u.InputTokens
	for _, count := range []int{u.CacheReadInputTokens, u.CacheCreationInputTokens, u.OutputTokens} {
		if count > math.MaxInt-total {
			return nil, fmt.Errorf("cc.usage.inconsistent: total token count overflows int")
		}
		total += count
	}
	return &u, nil
}
