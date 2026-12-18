package ycapi

import (
	"fmt"
	"math"
	"slices"

	"github.com/QuantumNous/new-api/relaykit/dto"
)

// MediaMaterialConditions describes reviewed material relationships that the
// supplier states only in prose. It is gateway policy, not part of the native
// MediaContract or its qualification hash. Omit it for unaffected models.
type MediaMaterialConditions struct {
	SchemaVersion int                 `json:"schema_version"`
	Rules         []MediaMaterialRule `json:"rules"`
}

// MediaMaterialRule activates when every parameter matches an allowed literal.
// Exactly one constraint is present. Missing material roles have count zero.
type MediaMaterialRule struct {
	ID                string           `json:"id"`
	When              map[string][]any `json:"when"`
	AssetField        string           `json:"asset_field"`
	DisallowedCounts  []int            `json:"disallowed_counts,omitempty"`
	RequiresAnyAssets []string         `json:"requires_any_assets,omitempty"`
	Message           string           `json:"message"`
}

// MediaContractMaterialConditions returns a detached, versioned policy for both
// the public catalog and the free-quote validator. Clients need no model IDs.
func MediaContractMaterialConditions(contract MediaContract) *MediaMaterialConditions {
	var rule MediaMaterialRule
	switch contract.NativeID {
	case "muse-image":
		// The original two-reference delivery returned 1600px WebP rather
		// than the requested 2K JPEG. Exclude only that observed tuple.
		rule = MediaMaterialRule{ID: "muse-multi-reference-2k-jpeg-delivery-unavailable", When: map[string][]any{
			"mode": {"multi-reference"}, "resolution": {"2K"}, "size": {"1:1"}, "count": {float64(1)}, "output_format": {"jpeg"},
		}, AssetField: "images", DisallowedCounts: []int{2}, Message: "This two-reference 2K JPEG delivery specification is unavailable"}
	case "magi-2-special":
		// Its mode description says a single image is always a first frame.
		rule = MediaMaterialRule{ID: "reference-image-count", When: map[string][]any{"mode": {"reference"}},
			AssetField: "images", DisallowedCounts: []int{1}, Message: "A single source image requires explicit first-frame mode"}
	case "minimax-h3", "wan-3-0":
		// Its audio description requires at least one image or video reference.
		rule = MediaMaterialRule{ID: "reference-audio-requires-visual", When: map[string][]any{"mode": {"reference"}},
			AssetField: "audios", RequiresAnyAssets: []string{"images", "videos"}, Message: "Reference audio requires a source image or video"}
	}
	rules, err := mediaContractOptionImageConditions(contract)
	if err != nil {
		// Unknown source constraints must block only this model's new work,
		// rather than silently publishing a weaker condition to older clients.
		return &MediaMaterialConditions{SchemaVersion: 0}
	}
	if rule.ID != "" {
		rules = append([]MediaMaterialRule{rule}, rules...)
	}
	if !contract.previousRules && contract.NativeID == "wan-3-0-special" {
		// The new economy option explicitly excludes video and audio sources.
		// Keep the selected resolution and originals; do not auto-upgrade it.
		for _, name := range []string{"videos", "audios"} {
			maximum := 0
			if field, ok := contract.Parameters[name]; ok && field.MaxItems != nil {
				maximum = *field.MaxItems
			}
			var counts []int
			for count := 1; count <= maximum; count++ {
				counts = append(counts, count)
			}
			if len(counts) > 0 {
				rules = append(rules, MediaMaterialRule{ID: "economy-no-" + name,
					When: map[string][]any{"resolution": {"480p"}}, AssetField: name,
					DisallowedCounts: counts, Message: "This economy resolution does not support video or audio references"})
			}
		}
	}
	if len(rules) == 0 {
		return nil
	}
	return &MediaMaterialConditions{SchemaVersion: 1, Rules: rules}
}

// mediaContractOptionImageConditions translates supplier option/mode image
// bounds into the existing finite material-policy vocabulary. Both the old
// client and the validator apply the same rules without inferring model IDs.
func mediaContractOptionImageConditions(contract MediaContract) ([]MediaMaterialRule, error) {
	names := make([]string, 0, len(contract.Parameters))
	for name := range contract.Parameters {
		names = append(names, name)
	}
	slices.Sort(names)
	var rules []MediaMaterialRule
	for _, name := range names {
		control := contract.Parameters[name]
		for index, option := range control.Options {
			if option.ImagesWhen == nil {
				continue
			}
			images, declared := contract.Parameters["images"]
			if !declared || !mediaParameterIsAsset(contract, "images", images) || len(option.ImagesWhen) == 0 ||
				control.Type != "enum" || !mediaEnumContains(control.Enum, option.Value) {
				return nil, mediaInvalid(name, "option image constraints are unavailable")
			}
			maximum := dto.MaxImageN
			if images.MaxItems != nil {
				maximum = min(maximum, *images.MaxItems)
			}
			if maximum < 0 {
				return nil, mediaInvalid(name, "option image constraints are unavailable")
			}
			modes := make([]string, 0, len(option.ImagesWhen))
			for mode := range option.ImagesWhen {
				modes = append(modes, mode)
			}
			slices.Sort(modes)
			for _, mode := range modes {
				bounds := option.ImagesWhen[mode]
				if !mediaEnumContains(contract.Parameters["mode"].Enum, mode) || len(bounds) == 0 || len(bounds) > 2 {
					return nil, mediaInvalid(name, "option image constraints are unavailable")
				}
				minimum, limit := float64(0), float64(maximum)
				for key, raw := range bounds {
					value, ok := raw.(float64)
					if !ok || !mediaFinite(value) || value < 0 || math.Trunc(value) != value || (key != "min" && key != "max") {
						return nil, mediaInvalid(name, "option image constraints are unavailable")
					}
					if key == "min" {
						minimum = value
					} else {
						limit = value
					}
				}
				if minimum > limit {
					return nil, mediaInvalid(name, "option image constraints are unavailable")
				}
				var disallowed []int
				for count := 0; count <= maximum; count++ {
					if float64(count) < minimum || float64(count) > limit {
						disallowed = append(disallowed, count)
					}
				}
				if len(disallowed) == 0 {
					continue
				}
				when := map[string][]any{name: {option.Value}, "mode": {mode}}
				if name == "mode" && !mediaValuesEqual(option.Value, mode) {
					continue // The two predicates cannot both match.
				}
				rules = append(rules, MediaMaterialRule{ID: fmt.Sprintf("option-images-%s-%d-%s", name, index, mode),
					When: when, AssetField: "images", DisallowedCounts: disallowed,
					Message: "Source image count does not match the selected option and mode"})
			}
		}
	}
	return rules, nil
}

// validateMediaMaterialConditions applies the same rules published to clients
// after normal parameter defaults and verified material bindings are resolved.
// It never changes a parameter, material, intent, UUID, quote or billing fact.
func validateMediaMaterialConditions(conditions *MediaMaterialConditions, params map[string]any, counts map[string]int) error {
	if conditions == nil {
		return nil
	}
	if conditions.SchemaVersion != 1 {
		return mediaInvalid("conditions", "material condition version is unavailable")
	}
	for _, rule := range conditions.Rules {
		if rule.ID == "" || rule.AssetField == "" || rule.Message == "" ||
			(len(rule.DisallowedCounts) > 0) == (len(rule.RequiresAnyAssets) > 0) ||
			slices.ContainsFunc(rule.DisallowedCounts, func(count int) bool { return count < 0 }) {
			return mediaInvalid("conditions", "material condition is unavailable")
		}
		active := true
		for parameter, allowed := range rule.When {
			if !mediaEnumContains(allowed, params[parameter]) {
				active = false
				break
			}
		}
		if !active {
			continue
		}
		if slices.Contains(rule.DisallowedCounts, counts[rule.AssetField]) {
			return mediaInvalid(rule.AssetField, rule.Message)
		}
		if len(rule.RequiresAnyAssets) > 0 && counts[rule.AssetField] > 0 &&
			!slices.ContainsFunc(rule.RequiresAnyAssets, func(field string) bool { return counts[field] > 0 }) {
			return mediaInvalid(rule.AssetField, rule.Message)
		}
	}
	return nil
}
