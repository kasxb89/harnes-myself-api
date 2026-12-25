package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
)

func filterPricingByUsableGroups(pricing []model.Pricing, usableGroup map[string]string) []model.Pricing {
	if len(pricing) == 0 {
		return pricing
	}
	if len(usableGroup) == 0 {
		return []model.Pricing{}
	}

	filtered := make([]model.Pricing, 0, len(pricing))
	for _, item := range pricing {
		// The pricing cache is shared by all viewers.
		groups := make([]string, 0, len(item.EnableGroup))
		for _, group := range item.EnableGroup {
			if _, ok := usableGroup[group]; ok || group == "all" {
				groups = append(groups, group)
			}
		}
		if len(groups) > 0 {
			item.EnableGroup = groups
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func GetPricing(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Writer.Header().Add("Vary", service.ModelLimitsVersionHeader)
	service.RefreshBlackrxCatalog(c.Request.Context())
	userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	usableGroup := service.GetUserUsableGroups(userGroup)
	pricing := filterPricingByUsableGroups(model.GetPricing(), usableGroup)
	groups := make([]string, 0, len(usableGroup))
	for usable := range usableGroup {
		groups = append(groups, usable)
	}
	names := make([]string, 0, len(pricing))
	for _, item := range pricing {
		names = append(names, item.ModelName)
	}
	available := make(map[string]bool, len(names))
	// Visibility has already been narrowed to usable groups. Include the
	// wildcard channel in the availability check without widening account groups.
	for _, name := range service.FilterUnavailableCatalogModels(names, append(groups, "all")) {
		available[name] = true
	}
	filteredPricing := make([]model.Pricing, 0, len(pricing))
	for _, item := range pricing {
		if available[item.ModelName] && model.ModelBillingConfigured(item.ModelName) {
			filteredPricing = append(filteredPricing, item)
		}
	}
	pricing = service.NarrowBlackrxPricingParameters(filteredPricing, groups)
	pricing = service.NarrowH3PricingParameters(c.Request.Context(), pricing, groups)
	capacityGroups := service.CapacityAccountGroups(c)
	if len(capacityGroups) == 1 && capacityGroups[0] == "" {
		// Anonymous pricing has no selected request group. Keep its existing
		// conservative view across the publicly usable groups.
		capacityGroups = groups
	}
	var err error
	pricing, err = service.ProjectPricingModelCapacities(pricing, capacityGroups, c.GetHeader(service.ModelLimitsVersionHeader) == "2")
	if err != nil {
		c.JSON(503, gin.H{"error": gin.H{"code": "model_capacity_unavailable", "message": "Model capacity configuration is unavailable"}})
		return
	}
	groupRatio := ratio_setting.GetGroupRatioCopy()
	for group := range groupRatio {
		if _, ok := usableGroup[group]; !ok {
			delete(groupRatio, group)
			continue
		}
		if userGroup != "" {
			if ratio, ok := ratio_setting.GetGroupGroupRatio(userGroup, group); ok {
				groupRatio[group] = ratio
			}
		}
	}
	for i := range pricing {
		switch pricing[i].ModelName {
		case "ys-grok-imagine-image-2.0", "ys-grok-imagine-image", "ys-gemini-3.1-flash-image-preview":
			if len(pricing[i].RetailPriceRows) != 1 {
				continue
			}
			// These qualified routes enforce n=1 and retain one image. Publish
			// the equivalent per-image retail display without changing the
			// source's per-request account cost or cached pricing rows.
			pricing[i].RetailPriceRows = []map[string]any{{
				"params":     map[string]any{"mode": "text-to-image", "count": 1},
				"retail_cny": pricing[i].RetailPriceRows[0]["retail_cny"],
				"unit":       "CNY / image",
			}}
		}
	}

	rows := make([]any, len(pricing))
	for i, row := range pricing {
		rows[i] = row
	}
	projected, revision, err := projectUnifiedModelCatalog(c, rows, "model_name", capacityGroups)
	if err != nil {
		c.JSON(503, gin.H{"error": gin.H{"code": "model_config_unavailable", "message": "Model configuration is unavailable"}})
		return
	}
	// The unified projection can remove disabled, native-only or unavailable
	// models. Their names must not leak through the public ordering lists.
	if len(projected) != len(pricing) {
		pricing = make([]model.Pricing, 0, len(projected))
		for _, raw := range projected {
			switch row := raw.(type) {
			case model.Pricing:
				pricing = append(pricing, row)
			case map[string]any:
				if name, _ := row["model_name"].(string); name != "" {
					pricing = append(pricing, model.Pricing{ModelName: name})
				}
			}
		}
	}
	response := gin.H{
		"success":            true,
		"data":               projected,
		"vendors":            model.GetVendors(),
		"group_ratio":        groupRatio,
		"usable_group":       usableGroup,
		"supported_endpoint": model.GetSupportedEndpointMap(),
		"auto_groups":        service.GetUserAutoGroup(userGroup),
		"model_order":        service.BuildModelSquareOrder(pricing),
		"pricing_version":    "a42d372ccf0b5dd13ecf71203521f9d2",
	}
	if revision != "" {
		response["model_config_revision"] = revision
	}
	serveCatalogJSON(c, response)
}

type modelSquareUsage struct {
	ModelName  string `json:"model_name"`
	Icon       string `json:"icon,omitempty"`
	VendorName string `json:"vendor_name,omitempty"`
	VendorIcon string `json:"vendor_icon,omitempty"`
	Requests   int64  `json:"requests"`
	Tokens     int64  `json:"tokens"`
}

// GetModelSquareUsage lists every model of the model square, whichever group
// can see it, with its usage for the order preview.
func GetModelSquareUsage(c *gin.Context) {
	days := c.DefaultQuery("days", "7")
	if err := operation_setting.ValidateModelSquareOption("model_square_setting.sort_days", days); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	dayCount, _ := strconv.Atoi(days)
	totals, err := service.GetModelUsageTotals(dayCount)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	usage := make(map[string]model.ModelUsageTotal, len(totals))
	for _, total := range totals {
		usage[total.ModelName] = total
	}
	pricing := model.GetPricing()
	vendors := make(map[int]model.PricingVendor)
	for _, vendor := range model.GetVendors() {
		vendors[vendor.ID] = vendor
	}
	rows := make([]modelSquareUsage, 0, len(pricing))
	for _, item := range pricing {
		vendor := vendors[item.VendorID]
		total := usage[item.ModelName]
		rows = append(rows, modelSquareUsage{
			ModelName:  item.ModelName,
			Icon:       item.Icon,
			VendorName: vendor.Name,
			VendorIcon: vendor.Icon,
			Requests:   total.Requests,
			Tokens:     total.Tokens,
		})
	}
	common.ApiSuccess(c, rows)
}

func ResetModelRatio(c *gin.Context) {
	defaultStr := ratio_setting.DefaultModelRatio2JSONString()
	err := model.UpdateOption("ModelRatio", defaultStr)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	err = ratio_setting.UpdateModelRatioByJSONString(defaultStr)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Model ratios reset", nil)
}
