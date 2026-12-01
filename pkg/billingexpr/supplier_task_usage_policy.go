package billingexpr

import "errors"

// SupplierTaskUsageLiability is a finite nominal component tariff, not an
// executable supplier cost expression. The host separately verifies the exact
// plugin source and proves the original retail tariff over every reachable
// completion fact in these bounds before the first reservation.
type SupplierTaskUsageLiability struct {
	Profile          string                     `json:"profile"`
	AllowedMaterials []string                   `json:"allowed_materials,omitempty"`
	Variants         []SupplierTaskUsageVariant `json:"variants"`
}

type SupplierTaskUsageVariant struct {
	UsageExact  map[string]any                    `json:"usage_exact"`
	UsageBounds map[string]SupplierLiabilityBound `json:"usage_bounds"`
	Components  []SupplierTaskUsageComponent      `json:"components"`
	Multiplier  string                            `json:"multiplier"`
}

type SupplierTaskUsageComponent struct {
	UsageKey     string `json:"usage_key"`
	Unit         string `json:"unit"`
	Amount       string `json:"amount"`
	FreeQuantity string `json:"free_quantity"`
}

// H3 derives its long condition from the validated submitted duration. The
// tariff doubles every component for long requests; it never makes a 2K long
// request valid. Completion can change resolution, count, and durations, so all
// four short variants remain valid; the combined form requires all eight
// resolution/duration-band pairs without changing the original short variants.
// A long request can keep its original duration when a 2K completion omits seconds, so that private
// cost upper bound extends to 30; it does not declare a 2K long-video tariff.
// Unknown audio liability cannot be represented by an omitted zero term.
func ValidateSupplierTaskUsageDomain(d SupplierLiabilityDomain) error {
	bad := func() error { return errors.New("unsupported supplier task usage domain") }
	t := d.TaskUsage
	combinedDurations := t != nil && len(d.UsageExact) == 0 && len(t.Variants) == 8
	if t == nil || t.Profile != "hailuo_h3" || d.Kind != "task_usage" || d.Token != nil || d.MaximumAmount != "" || d.SettlementUsagePolicy != "bounded_components" || len(d.UsageBounds) != 0 || !combinedDurations && (len(d.UsageExact) != 1 || d.UsageExact["long_video"] != false || len(t.Variants) != 4) {
		return bad()
	}
	materials := map[string]bool{}
	for _, material := range t.AllowedMaterials {
		if material != "image" && material != "video" || materials[material] {
			return bad()
		}
		materials[material] = true
	}
	seen := map[string]map[bool]bool{}
	for _, v := range t.Variants {
		resolution, ok := v.UsageExact["resolution"].(string)
		longVideo, knownLongVideo := v.UsageExact["long_video"].(bool)
		multiplier := "1"
		if longVideo {
			multiplier = "2"
		}
		maximum := "30"
		if resolution == "2K" && !longVideo {
			maximum = "15"
		}
		if !ok || resolution != "480P" && resolution != "768P" && resolution != "1080P" && resolution != "2K" || seen[resolution][longVideo] || len(v.UsageExact) != 2 || !knownLongVideo || longVideo && !combinedDurations || v.Multiplier != multiplier || len(v.UsageBounds) != 3 || len(v.Components) != 3 {
			return bad()
		}
		if seen[resolution] == nil {
			seen[resolution] = map[bool]bool{}
		}
		seen[resolution][longVideo] = true
		want := map[string]SupplierLiabilityBound{"seconds": {Min: "4", Max: maximum}, "input_images": {Min: "0", Max: "9"}, "input_video_seconds": {Min: "0", Max: "15"}}
		for key, bound := range want {
			if v.UsageBounds[key] != bound {
				return bad()
			}
		}
		components := map[string]bool{}
		for _, component := range v.Components {
			unit, free := "second", "0"
			if component.UsageKey == "input_images" {
				unit, free = "count", "5"
			}
			if _, known := want[component.UsageKey]; !known || components[component.UsageKey] || component.Unit != unit || component.FreeQuantity != free {
				return bad()
			}
			if _, err := SupplierLiabilityDecimal(component.Amount, true); err != nil {
				return bad()
			}
			components[component.UsageKey] = true
		}
	}
	return nil
}
