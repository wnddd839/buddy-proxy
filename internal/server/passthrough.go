package server

import (
	"bytes"
	"encoding/json"
	"strings"
)

// chatBodyKnownKeys are the top-level chat fields consumed by the gateway.
// Unknown keys are preserved as ExtraFields for WireProfile=workbuddy-cli.
var chatBodyKnownKeys = map[string]struct{}{
	"model": {}, "messages": {}, "stream": {}, "stream_options": {},
	"tools": {}, "tool_choice": {}, "web_search_options": {},
	"temperature": {}, "top_p": {}, "max_tokens": {}, "max_completion_tokens": {},
	"reasoning_effort": {}, "reasoningEffort": {}, "reasoning": {}, "thinking": {},
	"prompt_cache_key": {}, "extra_vars": {},
}

// responsesBodyKnownKeys are the top-level /v1/responses fields consumed by the
// gateway. Unknown keys are preserved as ExtraFields for WireProfile=workbuddy-cli.
var responsesBodyKnownKeys = map[string]struct{}{
	"model": {}, "instructions": {}, "input": {}, "stream": {}, "background": {},
	"store": {}, "previous_response_id": {}, "tools": {}, "tool_choice": {},
	"parallel_tool_calls": {}, "temperature": {}, "top_p": {}, "max_output_tokens": {},
	"reasoning": {}, "text": {}, "truncation": {}, "user": {}, "metadata": {},
	"include": {}, "prompt_cache_key": {}, "service_tier": {}, "max_tool_calls": {},
	"extra_vars": {},
}

// decodeJSONUseNumber decodes raw JSON while preserving the historical
// ReadJSONLimited numeric behavior (json.Number for untyped maps/slices).
func decodeJSONUseNumber(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}

// extractPassthroughFields reads the top-level extra_vars object and any
// unknown top-level fields from the raw request. It never returns an error for
// valid JSON; invalid shapes are ignored so legacy behavior is unaffected.
func extractPassthroughFields(raw []byte, known map[string]struct{}) (extraVars, extraFields map[string]any, promptCacheKey string) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, nil, ""
	}
	if rawVars, ok := root["extra_vars"]; ok {
		var vars map[string]any
		if err := decodeJSONUseNumber(rawVars, &vars); err == nil && len(vars) > 0 {
			extraVars = vars
		}
	}
	if rawKey, ok := root["prompt_cache_key"]; ok {
		var key string
		if err := json.Unmarshal(rawKey, &key); err == nil && strings.TrimSpace(key) != "" {
			promptCacheKey = strings.TrimSpace(key)
		}
	}
	for k, rawVal := range root {
		if _, isKnown := known[k]; isKnown || k == "extra_vars" {
			continue
		}
		var v any
		if err := decodeJSONUseNumber(rawVal, &v); err != nil {
			continue
		}
		if extraFields == nil {
			extraFields = map[string]any{}
		}
		extraFields[k] = v
	}
	return extraVars, extraFields, promptCacheKey
}
