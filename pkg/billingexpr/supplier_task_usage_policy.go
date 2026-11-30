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

// The first profile deliberately supports only the source-proved non-long H3
// domain. Completion can change resolution, count, and durations, so all four
// resolution variants and the complete source bounds are mandatory. Unknown
// long/2K and audio liability cannot be represented by an omitted zero term.
func ValidateSupplierTaskUsageDomain(d SupplierLiabilityDomain) error {
	bad := func() error { return errors.New("unsupported supplier task usage domain") }
	t := d.TaskUsage
	if t == nil || t.Profile != "hailuo_h3" || d.Kind != "task_usage" || d.Token != nil || d.MaximumAmount != "" || d.SettlementUsagePolicy != "bounded_components" || len(d.UsageExact) != 1 || d.UsageExact["long_video"] != false || len(d.UsageBounds) != 0 || len(t.Variants) != 4 {
		return bad()
	}
	materials := map[string]bool{}
	for _, material := range t.AllowedMaterials {
		if material != "image" && material != "video" || materials[material] {
			return bad()
		}
		materials[material] = true
	}
	seen := map[string]bool{}
	for _, v := range t.Variants {
		resolution, ok := v.UsageExact["resolution"].(string)
		maximum := "30"
		if resolution == "2K" {
			maximum = "15"
		}
		if !ok || resolution != "480P" && resolution != "768P" && resolution != "1080P" && resolution != "2K" || seen[resolution] || len(v.UsageExact) != 2 || v.UsageExact["long_video"] != false || v.Multiplier != "1" || len(v.UsageBounds) != 3 || len(v.Components) != 3 {
			return bad()
		}
		seen[resolution] = true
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
