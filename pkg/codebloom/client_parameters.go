package codebloom

import (
	"slices"
	"strconv"
	"strings"
)

// PubliclyAvailable is the sale fence for exact reviewed candidates and the
// retired CodeBloom namespace. The ys prefix is shared with existing models.
// Explicit normal administrator publication may enable a candidate without
// changing its retained paid capability qualifications.
// Existing providers retain their ordinary availability rules.
func PubliclyAvailable(id string) bool {
	if isFreshImageProtocolModel(id) {
		m, ok := Lookup(id)
		_, published := PublishedModelKind(id)
		return ok && m.ActivationReady || published
	}
	if slices.Contains(liveText.ReviewedModelIDs, id) {
		m, ok := Lookup(id)
		_, published := PublishedModelKind(id)
		return ok && m.ActivationReady || published
	}
	for _, candidate := range approved.Models {
		if candidate.ID == id {
			m, ok := Lookup(id)
			_, published := PublishedModelKind(id)
			return ok && m.ActivationReady || published
		}
	}
	return !strings.HasPrefix(id, "codebloom-")
}

// ClientParameters describes reviewed request controls for offline candidate
// previews. Availability is checked separately before either public catalog.
func ClientParameters(id string) map[string]any {
	m, ok := Lookup(id)
	if !ok {
		kind, published := PublishedModelKind(id)
		if !published || kind != "text" {
			return nil
		}
		m.Kind = kind
	}
	if m.Kind == "text" {
		if m.ActivationReady {
			revision, checkedAt := "codebloom-live-20261102", "2026-11-02"
			if m.CapabilityStatus["billable_usage_scope"] == "standard_short_context_input_output" {
				revision, checkedAt = "codebloom-standard-20261110", m.CapabilityStatus["standard_checked_at"]
			}
			reasoning := "unverified"
			mode := "unknown"
			if m.ReasoningObserved {
				reasoning, mode = "supported", "automatic"
			}
			return map[string]any{"type": "object", "properties": map[string]any{}, "x-model-kind": "text", "x-text-capabilities": map[string]any{
				"schema_version": 2, "revision": revision, "checked_at": checkedAt, "tools": true, "vision": true, "reasoning": m.ReasoningObserved, "stream": true,
				"verification":     map[string]string{"tools": "supported", "vision": "supported", "reasoning": reasoning},
				"input_modalities": []string{"text", "image"}, "reasoning_mode": mode,
				"tools_config":            map[string]any{"protocol": "openai-chat", "roundtrip_verified": true, "verified_tool_choices": []string{"function", "none"}, "parallel_calls": "unverified"},
				"vision_config":           map[string]any{"verified_transports": []string{"data_url"}, "verified_mime_types": []string{"image/png"}, "billing": "input_tokens"},
				"reasoning_omit_behavior": "provider_default",
				"reasoning_controls":      map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
				"operational_status":      "available", "default_output_tokens": 8192, "default_output_tokens_source": "gateway_policy",
				"native_max_input_tokens": nil, "native_max_output_tokens": nil,
			}}
		}
		capabilities := map[string]any{
			"schema_version": 2, "tools": false, "vision": false, "reasoning": false, "stream": true,
			"verification":     map[string]string{"tools": "unverified", "vision": "unverified", "reasoning": "unverified"},
			"input_modalities": []string{"text"}, "reasoning_controls": map[string]any{}, "operational_status": "pending_verification",
		}
		if metadata, published := publishedModelMetadata(id); published {
			capabilities["revision"], capabilities["checked_at"] = metadata.Version, metadata.CheckedAt
			capabilities["operational_status"] = "available"
			capabilities["tools_config"] = map[string]any{"protocol": "openai-chat", "roundtrip_verified": false, "verified_tool_choices": []string{}, "parallel_calls": "unverified"}
			capabilities["vision_config"] = map[string]any{"verified_transports": []string{}, "verified_mime_types": []string{}, "billing": "unverified"}
			capabilities["reasoning_mode"] = "unknown"
			capabilities["reasoning_omit_behavior"] = "provider_default"
			capabilities["reasoning_controls"] = map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
		}
		return map[string]any{"type": "object", "properties": map[string]any{}, "x-model-kind": "text", "x-text-capabilities": capabilities}
	}
	properties := map[string]any{
		"n":    map[string]any{"type": "integer", "enum": []int{1}, "default": 1},
		"size": false, "resolution": false, "quality": false, "aspect_ratio": false, "seed": false,
		"output_format": false, "moderation": false, "format": false,
		"reference_images": map[string]any{"type": "array", "maxItems": 0},
		"image":            false, "mask": false, "background": false, "response_format": map[string]any{"type": "string", "enum": []string{"url", "b64_json"}, "default": "url"},
	}
	if m.Transport == "images_generations" {
		properties["size"] = map[string]any{"type": "string", "enum": []string{"1024x1024"}, "default": "1024x1024"}
	}
	if isFreshImageProtocolModel(id) {
		format := properties["response_format"].(map[string]any)
		format["x-native-response-format"] = "url"
		format["description"] = "Compatibility preference. Retained image results are returned as URLs."
	}
	return map[string]any{"type": "object", "additionalProperties": false, "properties": properties,
		"x-model-kind": "image", "x-task-plugin": map[string]any{"key": "codebloom-image", "version": "1.0.0", "api_version": 1},
		"x-reference-limits": map[string]any{"images": 0, "videos": 0, "audios": 0, "counts_include_files_and_urls": true},
	}
}

// ImageEditClientParameters accompanies the executing 1.0.1 adapter only.
// The 1.0.0 wire marker remains readable by already released desktop clients.
func ImageEditClientParameters(id string) map[string]any {
	parameters := ClientParameters(id)
	if parameters == nil {
		return nil
	}
	m, _ := Lookup(id)
	if m.Kind != "image" {
		return parameters
	}
	parameters["x-task-plugin-runtime"] = map[string]any{"key": "codebloom-image", "version": "1.0.1", "api_version": 1}
	if !slices.Contains(ImageEditModels(), id) {
		return parameters
	}
	parameters["properties"].(map[string]any)["reference_images"] = map[string]any{"type": "array", "maxItems": 1, "items": map[string]any{"type": "string"}}
	parameters["x-reference-limits"].(map[string]any)["images"] = 1
	parameters["x-image-edit"] = map[string]any{"schema_version": 1, "max_reference_bytes": 5 * 1024 * 1024}
	return parameters
}

// ClientPrices projects approved user prices only. Account credit procurement,
// supplier multipliers and credentials never enter a client response.
func ClientPrices(id string) []map[string]any {
	if catalogError != nil || textQualificationError != nil || imageQualificationError != nil {
		return nil
	}
	for _, proof := range liveText.Models {
		if proof.ID != id || proof.StandardPrices == nil {
			continue
		}
		rows := make([]map[string]any, 0, 2)
		for _, direction := range []string{"input", "output"} {
			rows = append(rows, map[string]any{"params": map[string]any{}, "direction": direction, "unit": "CNY / million tokens", "retail_cny": proof.StandardPrices[direction].Retail})
		}
		return rows
	}
	m, ok := Lookup(id)
	if !ok {
		return nil
	}
	rows := make([]map[string]any, 0, len(m.CostComponents))
	for _, price := range m.CostComponents {
		if price.RetailCNY == nil {
			return nil
		}
		rows = append(rows, map[string]any{"params": price.Params, "direction": price.Direction, "unit": price.Unit, "retail_cny": strconv.FormatFloat(*price.RetailCNY, 'f', -1, 64)})
	}
	return rows
}
