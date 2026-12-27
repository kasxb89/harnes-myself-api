package model

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
)

type PricingPluginVariant struct {
	PluginKey            string                               `json:"plugin_key"`
	PluginName           string                               `json:"plugin_name"`
	Icon                 string                               `json:"icon,omitempty"`
	BillingExpr          string                               `json:"billing_expr"`
	BillingMode          string                               `json:"billing_mode"`
	BillingUsageSchema   map[string]jsplugin.UsageFieldSchema `json:"billing_usage_schema"`
	BillingUsageExamples []jsplugin.UsageExample              `json:"billing_usage_examples,omitempty"`
}

type Pricing struct {
	Kind                   string                               `json:"kind,omitempty"`
	RetailPriceRows        []map[string]any                     `json:"retail_price_rows,omitempty"`
	BillingPluginVariants  []PricingPluginVariant               `json:"billing_plugin_variants,omitempty"`
	ModelName              string                               `json:"model_name"`
	DisplayName            string                               `json:"display_name,omitempty"`
	Parameters             map[string]any                       `json:"parameters,omitempty"`
	ContextWindow          *int                                 `json:"context_window,omitempty"`
	MaxOutputTokens        *int                                 `json:"max_output_tokens,omitempty"`
	DefaultOutputTokens    *int                                 `json:"default_output_tokens,omitempty"`
	Description            string                               `json:"description,omitempty"`
	Icon                   string                               `json:"icon,omitempty"`
	Tags                   string                               `json:"tags,omitempty"`
	VendorID               int                                  `json:"vendor_id,omitempty"`
	QuotaType              int                                  `json:"quota_type"`
	ModelRatio             float64                              `json:"model_ratio"`
	ModelPrice             float64                              `json:"model_price"`
	OwnerBy                string                               `json:"owner_by"`
	CompletionRatio        float64                              `json:"completion_ratio"`
	CacheRatio             *float64                             `json:"cache_ratio,omitempty"`
	CreateCacheRatio       *float64                             `json:"create_cache_ratio,omitempty"`
	ImageRatio             *float64                             `json:"image_ratio,omitempty"`
	AudioRatio             *float64                             `json:"audio_ratio,omitempty"`
	AudioCompletionRatio   *float64                             `json:"audio_completion_ratio,omitempty"`
	EnableGroup            []string                             `json:"enable_groups"`
	SupportedEndpointTypes []constant.EndpointType              `json:"supported_endpoint_types"`
	BillingMode            string                               `json:"billing_mode,omitempty"`
	BillingExpr            string                               `json:"billing_expr,omitempty"`
	BillingUsageSchema     map[string]jsplugin.UsageFieldSchema `json:"billing_usage_schema,omitempty"`
	BillingUsageExamples   []jsplugin.UsageExample              `json:"billing_usage_examples,omitempty"`
	PricingVersion         string                               `json:"pricing_version,omitempty"`
	// OrdinaryPricing reports that requests outside the plugin variants still
	// pay the model-level price: chat requests to a plugin relaying the model,
	// or requests to ordinary channels.
	OrdinaryPricing bool `json:"ordinary_pricing,omitempty"`
}

type PricingVendor struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
}

var (
	pricingMap           []Pricing
	vendorsList          []PricingVendor
	supportedEndpointMap map[string]common.EndpointInfo
	lastGetPricingTime   time.Time
	updatePricingLock    sync.Mutex

	// 缓存映射：模型名 -> 启用分组 / 计费类型
	modelEnableGroups     = make(map[string][]string)
	modelQuotaTypeMap     = make(map[string]int)
	modelEnableGroupsLock = sync.RWMutex{}
)

var (
	modelSupportEndpointTypes = make(map[string][]constant.EndpointType)
	modelSupportEndpointsLock = sync.RWMutex{}
)

func GetPricing() []Pricing {
	if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
		updatePricingLock.Lock()
		defer updatePricingLock.Unlock()
		// Double check after acquiring the lock
		if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
			modelSupportEndpointsLock.Lock()
			defer modelSupportEndpointsLock.Unlock()
			updatePricing()
		}
	}
	return pricingMap
}

func InvalidatePricingCache() {
	updatePricingLock.Lock()
	defer updatePricingLock.Unlock()

	pricingMap = nil
	vendorsList = nil
	lastGetPricingTime = time.Time{}
}

// GetVendors 返回当前定价接口使用到的供应商信息
func GetVendors() []PricingVendor {
	if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
		// 保证先刷新一次
		GetPricing()
	}
	return vendorsList
}

func GetModelSupportEndpointTypes(model string) []constant.EndpointType {
	if model == "" {
		return make([]constant.EndpointType, 0)
	}
	modelSupportEndpointsLock.RLock()
	defer modelSupportEndpointsLock.RUnlock()
	if endpoints, ok := modelSupportEndpointTypes[model]; ok {
		return endpoints
	}
	return make([]constant.EndpointType, 0)
}

func getPricingEndpointTypesForAbility(ability AbilityWithChannel, advancedCustomConfigs map[int]*dto.AdvancedCustomConfig) []constant.EndpointType {
	if !pricingUsesRelayRoutes(ability.ChannelType) {
		return common.GetEndpointTypesByChannelType(ability.ChannelType, ability.Model)
	}
	if config := advancedCustomConfigs[ability.ChannelId]; config != nil {
		endpoints := config.SupportedEndpointTypesForModel(ability.Model)
		// A task plugin channel also serves the task models of its plugin,
		// which its relay routes may leave out.
		if len(endpoints) > 0 || ability.ChannelType == constant.ChannelTypeAdvancedCustom {
			return endpoints
		}
	}
	return common.GetEndpointTypesByChannelType(ability.ChannelType, ability.Model)
}

// pricingUsesRelayRoutes reports a channel type whose endpoints come from its
// relay routes: Advanced Custom settings, or a task plugin's meta.relay.
func pricingUsesRelayRoutes(channelType int) bool {
	return channelType == constant.ChannelTypeAdvancedCustom || channelType == constant.ChannelTypeTaskPlugin
}

// loadPricingAdvancedCustomConfigs runs inside updatePricing while
// updatePricingLock is held, and nests channelSyncLock.RLock. This defines the
// global lock order updatePricingLock -> channelSyncLock: any code path holding
// channelSyncLock must release it before touching the pricing cache (see
// InitChannelCache / CacheUpdateChannel), otherwise it deadlocks.
// The returned configs are pointers shared with the channel cache; they are
// replaced wholesale on update and never mutated in place, so reading them after
// RUnlock is safe.
func loadPricingAdvancedCustomConfigs(enableAbilities []AbilityWithChannel) map[int]*dto.AdvancedCustomConfig {
	channelIDs := make([]int, 0)
	seen := make(map[int]struct{})
	for _, ability := range enableAbilities {
		if !pricingUsesRelayRoutes(ability.ChannelType) {
			continue
		}
		if _, exists := seen[ability.ChannelId]; exists {
			continue
		}
		seen[ability.ChannelId] = struct{}{}
		channelIDs = append(channelIDs, ability.ChannelId)
	}
	if len(channelIDs) == 0 {
		return nil
	}

	configs := make(map[int]*dto.AdvancedCustomConfig, len(channelIDs))
	if common.MemoryCacheEnabled {
		channelSyncLock.RLock()
		defer channelSyncLock.RUnlock()
		for _, channelID := range channelIDs {
			if config := channel2advancedCustomConfig[channelID]; config != nil {
				configs[channelID] = config
			} else if channel := channelsIDM[channelID]; channel != nil {
				if config := channelRelayConfig(channel); config != nil {
					configs[channelID] = config
				}
			}
		}
		return configs
	}

	for _, channelID := range channelIDs {
		channel, err := CacheGetChannel(channelID)
		if err != nil {
			common.SysLog(common.LogText("load advanced custom channel settings error: channel_id=%d, error=%v", channelID, err))
			continue
		}
		if config := channelRelayConfig(channel); config != nil {
			configs[channelID] = config
			continue
		}
		if channel.Type != constant.ChannelTypeAdvancedCustom {
			continue
		}
		if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
			configs[channelID] = config
		}
	}
	return configs
}

func appendPricingEndpoint(endpoints []string, endpoint string) []string {
	if endpoint == "" || common.StringsContains(endpoints, endpoint) {
		return endpoints
	}
	return append(endpoints, endpoint)
}

func updatePricing() {
	//modelRatios := common.GetModelRatios()
	enableAbilities, err := GetAllEnableAbilityWithChannels()
	if err != nil {
		common.SysLog(common.LogText("GetAllEnableAbilityWithChannels error: %v", err))
		return
	}
	// 预加载模型元数据与供应商一次，避免循环查询
	var allMeta []Model
	_ = DB.Find(&allMeta).Error
	names := make([]string, 0, len(enableAbilities))
	for _, ability := range enableAbilities {
		names = append(names, ability.Model)
	}
	metaMap := resolveModelMetadata(allMeta, names)

	// 预加载供应商
	var vendors []Vendor
	_ = DB.Find(&vendors).Error
	vendorMap := make(map[int]*Vendor)
	for i := range vendors {
		vendorMap[vendors[i].Id] = &vendors[i]
	}

	// 初始化默认供应商映射
	initDefaultVendorMapping(metaMap, vendorMap, enableAbilities)

	// 构建对前端友好的供应商列表
	vendorsList = make([]PricingVendor, 0, len(vendorMap))
	for _, v := range vendorMap {
		vendorsList = append(vendorsList, PricingVendor{
			ID:          v.Id,
			Name:        v.Name,
			Description: v.Description,
			Icon:        v.Icon,
		})
	}

	modelGroupsMap := make(map[string]*types.Set[string])
	pluginGeneration := jsplugin.DefaultRegistry.Generation()
	// Models an ordinary channel serves: neither a task plugin channel nor a
	// legacy channel type that one of the model's plugins claims.
	ordinaryChannelModels := make(map[string]bool)

	for _, ability := range enableAbilities {
		groups, ok := modelGroupsMap[ability.Model]
		if !ok {
			groups = types.NewSet[string]()
			modelGroupsMap[ability.Model] = groups
		}
		groups.Add(ability.Group)
		if ability.ChannelType == constant.ChannelTypeTaskPlugin || ordinaryChannelModels[ability.Model] {
			continue
		}
		claimed := slices.ContainsFunc(pluginGeneration.PluginsByModel(ability.Model), func(plugin *jsplugin.LoadedPlugin) bool {
			return slices.Contains(plugin.Meta.ChannelTypes, ability.ChannelType)
		})
		if !claimed {
			ordinaryChannelModels[ability.Model] = true
		}
	}

	//这里使用切片而不是Set，因为一个模型可能支持多个端点类型，并且第一个端点是优先使用端点
	modelSupportEndpointsStr := make(map[string][]string)
	advancedCustomConfigs := loadPricingAdvancedCustomConfigs(enableAbilities)

	// 先根据已有能力填充原生端点
	for _, ability := range enableAbilities {
		endpoints := modelSupportEndpointsStr[ability.Model]
		channelTypes := getPricingEndpointTypesForAbility(ability, advancedCustomConfigs)
		for _, channelType := range channelTypes {
			if !common.StringsContains(endpoints, string(channelType)) {
				endpoints = append(endpoints, string(channelType))
			}
		}
		modelSupportEndpointsStr[ability.Model] = endpoints
	}

	// 再补充模型自定义端点：若配置有效则追加到已有推断，不再裁剪渠道真实能力
	for modelName, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]any
		if err := common.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			endpoints := modelSupportEndpointsStr[modelName]
			for k, v := range raw {
				switch v.(type) {
				case string, map[string]any:
					endpoints = appendPricingEndpoint(endpoints, k)
				}
			}
			if len(endpoints) > 0 {
				modelSupportEndpointsStr[modelName] = endpoints
			}
		}
	}

	modelSupportEndpointTypes = make(map[string][]constant.EndpointType)
	for model, endpoints := range modelSupportEndpointsStr {
		supportedEndpoints := make([]constant.EndpointType, 0)
		for _, endpointStr := range endpoints {
			endpointType := constant.EndpointType(endpointStr)
			supportedEndpoints = append(supportedEndpoints, endpointType)
		}
		modelSupportEndpointTypes[model] = supportedEndpoints
	}

	// 构建全局 supportedEndpointMap（默认 + 自定义覆盖）
	supportedEndpointMap = make(map[string]common.EndpointInfo)
	// 1. 默认端点
	for _, endpoints := range modelSupportEndpointTypes {
		for _, et := range endpoints {
			if info, ok := common.GetDefaultEndpointInfo(et); ok {
				if _, exists := supportedEndpointMap[string(et)]; !exists {
					supportedEndpointMap[string(et)] = info
				}
			}
		}
	}
	// 2. 自定义端点（models 表）覆盖默认
	for _, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]any
		if err := common.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			for k, v := range raw {
				switch val := v.(type) {
				case string:
					supportedEndpointMap[k] = common.EndpointInfo{Path: val, Method: "POST"}
				case map[string]any:
					ep := common.EndpointInfo{Method: "POST"}
					if p, ok := val["path"].(string); ok {
						ep.Path = p
					}
					if m, ok := val["method"].(string); ok {
						ep.Method = strings.ToUpper(m)
					}
					supportedEndpointMap[k] = ep
				default:
					// ignore unsupported types
				}
			}
		}
	}

	pricingMap = make([]Pricing, 0)
	presentation := CurrentClientModelPresentation()
	for model, groups := range modelGroupsMap {
		if !codebloom.PubliclyAvailable(model) {
			continue
		}
		enabled := groups.Items()
		slices.Sort(enabled)
		pricing := Pricing{
			ModelName:              model,
			DisplayName:            modelDisplayName(model),
			EnableGroup:            enabled,
			SupportedEndpointTypes: modelSupportEndpointTypes[model],
		}

		// 补充模型元数据（描述、标签、供应商、状态）
		if meta, ok := metaMap[model]; ok {
			// 若模型被禁用(status!=1)，则直接跳过，不返回给前端
			if meta.Status != 1 {
				continue
			}
			pricing.Description = meta.Description
			pricing.Icon = meta.Icon
			pricing.Tags = meta.Tags
			pricing.VendorID = meta.VendorID
		}
		modelPrice, findPrice := ratio_setting.GetModelPrice(model, false)
		if findPrice {
			pricing.ModelPrice = modelPrice
			pricing.QuotaType = 1
		} else {
			modelRatio, _, _ := ratio_setting.GetModelRatio(model)
			pricing.ModelRatio = modelRatio
			pricing.CompletionRatio = ratio_setting.GetCompletionRatio(model)
			pricing.QuotaType = 0
		}
		if cacheRatio, ok := ratio_setting.GetCacheRatio(model); ok {
			pricing.CacheRatio = &cacheRatio
		}
		if createCacheRatio, ok := ratio_setting.GetCreateCacheRatio(model); ok {
			pricing.CreateCacheRatio = &createCacheRatio
		}
		if imageRatio, ok := ratio_setting.GetImageRatio(model); ok {
			pricing.ImageRatio = &imageRatio
		}
		if ratio_setting.ContainsAudioRatio(model) {
			audioRatio := ratio_setting.GetAudioRatio(model)
			pricing.AudioRatio = &audioRatio
		}
		if ratio_setting.ContainsAudioCompletionRatio(model) {
			audioCompletionRatio := ratio_setting.GetAudioCompletionRatio(model)
			pricing.AudioCompletionRatio = &audioCompletionRatio
		}
		if billingMode := billing_setting.GetBillingMode(model); billingMode == "tiered_expr" {
			if expr, ok := billing_setting.GetBillingExpr(model); ok && strings.TrimSpace(expr) != "" {
				pricing.BillingMode = billingMode
				pricing.BillingExpr = expr
			}
		} else if target, resolved := ResolveTaskModelAlias(pluginGeneration, model); resolved && target.Declared != "" {
			if tailMode := billing_setting.GetBillingMode(target.Declared); tailMode == "tiered_expr" {
				if expr, ok := billing_setting.GetBillingExpr(target.Declared); ok && strings.TrimSpace(expr) != "" {
					pricing.BillingMode = tailMode
					pricing.BillingExpr = expr
				}
			}
		}
		if candidate, ok := codebloom.Lookup(model); ok {
			pricing.Kind = candidate.Kind
			pricing.Parameters = codebloom.ClientParameters(model)
			pricing.RetailPriceRows = codebloom.ClientPrices(model)
		} else if kind, published := codebloom.PublishedModelKind(model); published {
			pricing.Kind = kind
			pricing.Parameters = codebloom.ClientParameters(model)
		}
		usageModel := model
		if approved, ok := ycapi.Lookup(model); ok {
			pricing.Kind = approved.Kind
			pricing.DisplayName = approved.Name
			pricing.Parameters, pricing.RetailPriceRows = YcapiRuntimeCatalog(pluginGeneration, model)
		}
		plugin, ok := pluginGeneration.GetByModel(model)
		if !ok {
			if target, resolved := ResolveTaskModelAlias(pluginGeneration, model); resolved {
				plugin, ok = pluginGeneration.Get(target.PluginKey)
				usageModel = target.Declared
			}
		}
		if ok && plugin != nil {
			usageSchema, usageExamples := plugin.Meta.UsageForModel(usageModel)
			pricing.BillingUsageSchema = jsplugin.CloneUsageSchema(usageSchema)
			pricing.BillingUsageExamples = jsplugin.CloneUsageExamples(usageExamples)
			pricing.Parameters = taskPluginClientParameters(plugin.Meta.Key, plugin.Meta.Version, usageModel)
		}
		providers := pluginGeneration.PluginsByModel(model)
		hasProviderOverride, relayed := false, false
		for _, provider := range providers {
			if _, configured := billing_setting.GetPluginBillingExpr(provider.Meta.Key, model); configured {
				hasProviderOverride = true
			}
			relayed = relayed || provider.Meta.RelaysModel(model)
		}
		// The model-level price may be only a chat price: a provider also
		// relays the model, or the expression reads chat request quantities.
		// List the providers so those whose tasks it cannot price show as
		// unconfigured.
		tieredModel := pricing.BillingMode == billing_setting.BillingModeTieredExpr
		if hasProviderOverride || relayed || tieredModel && (len(providers) >= 2 || billingexpr.UsesChatQuantities(pricing.BillingExpr)) {
			_, defaultPrice := ratio_setting.GetDefaultModelPriceMap()[model]
			perCall := pricing.QuotaType == 1 || defaultPrice
			for _, provider := range providers {
				schema, examples := provider.Meta.UsageForModel(model)
				if schema == nil {
					schema = map[string]jsplugin.UsageFieldSchema{}
				}
				expression, overridden, hasExpression := billing_setting.ResolveTaskBillingExpr(provider.Meta.Key, model, "")
				relaysModel := provider.Meta.RelaysModel(model)
				mode := billing_setting.BillingModeRatio
				// Inherited ratio pricing prices the provider's tasks per call
				// only; with just a token ratio its tasks have no price.
				if hasExpression || billing_setting.GetBillingMode(model) == billing_setting.BillingModeTieredExpr || relaysModel && !perCall {
					mode = billing_setting.BillingModeTieredExpr
				}
				if mode == billing_setting.BillingModeTieredExpr && (!billing_setting.TaskExprCompatible(expression, schema) || !billing_setting.TaskPriceExpr(expression, overridden, relaysModel)) {
					expression = ""
				}
				pricing.BillingPluginVariants = append(pricing.BillingPluginVariants, PricingPluginVariant{
					PluginKey: provider.Meta.Key, PluginName: provider.Meta.Name, Icon: provider.Meta.Icon,
					BillingExpr: expression, BillingMode: mode,
					BillingUsageSchema: jsplugin.CloneUsageSchema(schema), BillingUsageExamples: jsplugin.CloneUsageExamples(examples),
				})
			}
			// An expression reading u() prices tasks only; ordinary requests
			// reject it.
			pricing.OrdinaryPricing = (relayed || ordinaryChannelModels[model]) && !(tieredModel && billingexpr.UsedVars(pricing.BillingExpr)["u"])
		}
		pricing.DisplayName = presentation.DisplayName(model, pricing.DisplayName)
		pricingMap = append(pricingMap, pricing)
	}

	// A cache rebuild must not move the version marker to a random model.
	slices.SortFunc(pricingMap, func(a, b Pricing) int { return strings.Compare(a.ModelName, b.ModelName) })
	// 防止大更新后数据不通用
	if len(pricingMap) > 0 {
		pricingMap[0].PricingVersion = "5a90f2b86c08bd983a9a2e6d66c255f4eaef9c4bc934386d2b6ae84ef0ff1f1f"
	}

	// 刷新缓存映射，供高并发快速查询
	modelEnableGroupsLock.Lock()
	modelEnableGroups = make(map[string][]string)
	modelQuotaTypeMap = make(map[string]int)
	for _, p := range pricingMap {
		modelEnableGroups[p.ModelName] = p.EnableGroup
		modelQuotaTypeMap[p.ModelName] = p.QuotaType
	}
	modelEnableGroupsLock.Unlock()

	lastGetPricingTime = time.Now()
}

// blackrxVideoClientParameters exposes input constraints separately from billing
// facts. Released clients already read this schema before constructing requests.
func blackrxVideoClientParameters(model string) map[string]any {
	var seconds []int
	switch model {
	case "lec-mj-seedance-2-5-cd-720p", "sd-25-900-2", "k2-sd2.5-720p", "lec-sz-sd2-full-480p":
		seconds = []int{30}
	case "video-sd25-480p", "model_5", "sd2.5-720p-x2":
		for value := 15; value <= 30; value++ {
			seconds = append(seconds, value)
		}
	case "bt-seedance-2.0":
		seconds = []int{10, 15}
	case "sd2-th-2.0-720p", "lec-rs-seedance-2-0-fast", "sd20-933-720p", "sd2-hn2-480-pro", "v3-sd2.0-933-720p", "sd-20-9/3/3-1", "sd-20-903":
		seconds = []int{15}
	default:
		return nil
	}
	parameters := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"seconds": map[string]any{
				"type": "integer", "enum": seconds,
				"minimum": seconds[0], "maximum": seconds[len(seconds)-1], "default": seconds[len(seconds)-1],
			},
			"resolution": map[string]any{
				"type": "string", "enum": []string{"1280x720", "720x1280", "1792x1024", "1024x1792"}, "default": "1280x720",
			},
		},
	}
	limits := blackrxVideoReferenceLimits(model)
	properties := parameters["properties"].(map[string]any)
	for index, field := range []string{"image_urls", "video_urls", "audio_urls"} {
		items := map[string]any{"type": "string", "format": "uri", "pattern": "^https?://"}
		if index > 0 {
			items = map[string]any{"anyOf": []any{items, map[string]any{"type": "string", "pattern": "^/media/"}}}
		}
		properties[field] = map[string]any{"type": "array", "items": items, "maxItems": limits[index]}
	}
	properties["n"] = map[string]any{"type": "integer", "enum": []int{1}, "default": 1}
	parameters["x-reference-limits"] = referenceLimits(limits[0], limits[1], limits[2])
	return parameters
}

// These extensions describe aggregate URL/file limits that JSON Schema's
// per-property maxItems cannot express. They never change usage or prices.
func referenceLimits(images, videos, audios int) map[string]any {
	return map[string]any{"images": images, "videos": videos, "audios": audios, "counts_include_files_and_urls": true}
}

func blackrxVideoReferenceLimits(model string) [3]int {
	switch model {
	case "k2-sd2.5-720p", "video-sd25-480p", "model_5", "sd2.5-720p-x2":
		return [3]int{30, 10, 10}
	case "lec-sz-sd2-full-480p":
		return [3]int{30, 0, 10}
	case "sd20-933-720p", "sd2-hn2-480-pro", "v3-sd2.0-933-720p":
		return [3]int{9, 3, 3}
	case "sd2-th-2.0-720p", "sd-20-9/3/3-1", "sd-20-903":
		return [3]int{9, 0, 3}
	case "bt-seedance-2.0":
		return [3]int{8, 0, 0}
	default:
		return [3]int{9, 0, 0}
	}
}

// YcapiRuntimeCatalog keeps public discovery and pricing on the parameter and
// retail contracts implemented by the same executing plugin generation.
func YcapiRuntimeCatalog(generation *jsplugin.RoutingGeneration, id string) (map[string]any, []map[string]any) {
	parameters := ycapi.LegacyClientParameters(id)
	prices := ycapi.LegacyClientPrices(id)
	if plugin, ok := generation.GetByModel(id); ok {
		parameters = taskPluginClientParameters(plugin.Meta.Key, plugin.Meta.Version, id)
		if plugin.Meta.Key == "ycapi" && (plugin.Meta.Version == "1.0.2" || plugin.Meta.Version == "1.0.3" || plugin.Meta.Version == "1.0.5" || plugin.Meta.Version == "1.0.6" || plugin.Meta.Version == "1.0.7" || plugin.Meta.Version == "1.0.8" || plugin.Meta.Version == "1.0.9" || plugin.Meta.Version == "1.0.10") {
			prices = ycapi.ClientPrices(id)
		}
	}
	return parameters, prices
}

// CodeBloomRuntimeParameters never advertises editing for an older immutable
// plugin merely because its host has learned a newer parameter schema.
func CodeBloomRuntimeParameters(generation *jsplugin.RoutingGeneration, id string) map[string]any {
	parameters := codebloom.ClientParameters(id)
	if candidate, ok := codebloom.Lookup(id); ok && candidate.Kind == "image" {
		if plugin, found := generation.GetByModel(id); found {
			return taskPluginClientParameters(plugin.Meta.Key, plugin.Meta.Version, id)
		}
	}
	return parameters
}

func taskPluginClientParameters(key, version, model string) map[string]any {
	parameters := taskPluginParameterSchema(key, version, model)
	if parameters == nil {
		return nil
	}
	kind := ""
	if key == "blackrxai-video" && version == "1.0.2" {
		kind = MediaVideo
	} else if key == "toapis-image" && version == "1.2.1" {
		kind = MediaImage
	}
	if kind != "" {
		if parallelism := GetMediaClientConcurrencyHint(key, model, kind); parallelism != nil {
			parameters["x-client-concurrency"] = map[string]any{
				"schema": 1, "atomic_admission": true, "max_parallelism": *parallelism,
				"model": model, "scope": "shared_account_pool", "reservation": false,
			}
		}
	}
	return parameters
}

func taskPluginParameterSchema(key, version, model string) map[string]any {
	switch key {
	case "codebloom-image":
		if version != "1.0.0" && version != "1.0.1" {
			return nil
		}
		if version == "1.0.1" {
			return codebloom.ImageEditClientParameters(model)
		}
		return codebloom.ClientParameters(model)
	case "ycapi":
		if version != "1.0.0" && version != "1.0.1" && version != "1.0.2" && version != "1.0.3" && version != "1.0.4" && version != "1.0.5" && version != "1.0.6" && version != "1.0.7" && version != "1.0.8" && version != "1.0.9" && version != "1.0.10" {
			return nil
		}
		parameters := ycapi.LegacyClientParameters(model)
		if version == "1.0.2" || version == "1.0.3" || version == "1.0.4" || version == "1.0.5" || version == "1.0.6" || version == "1.0.7" || version == "1.0.8" || version == "1.0.9" || version == "1.0.10" {
			parameters = ycapi.ClientParameters(model)
		}
		if version == "1.0.3" || version == "1.0.4" || version == "1.0.5" || version == "1.0.6" || version == "1.0.7" || version == "1.0.8" || version == "1.0.9" || version == "1.0.10" {
			parameters = ycapi.ImageEditClientParameters(model)
		}
		if parameters != nil {
			parameters["x-task-plugin-runtime"] = map[string]any{"key": key, "version": version, "api_version": 1}
			if (version == "1.0.3" || version == "1.0.4" || version == "1.0.5" || version == "1.0.6" || version == "1.0.7" || version == "1.0.8" || version == "1.0.9" || version == "1.0.10") && parameters["x-model-kind"] == MediaImage {
				parameters["x-image-task-submit"] = map[string]any{"schema_version": 1, "prefer": "respond-async"}
			}
		}
		if parameters != nil && version == "1.0.0" {
			// Keep the old parameter contract, but never certify recovery for
			// an installed override that predates the model-object parser.
			parameters["x-task-plugin"] = map[string]any{"key": key, "version": version, "api_version": 1}
			delete(parameters, "x-image-receipt-recovery")
		}
		return parameters
	case "blackrxai-video":
		return blackrxVideoClientParameters(model)
	case "toapis-image":
		// Older installed overrides drop every size. Do not advertise new input
		// support merely because a newer host binary was deployed.
		if model != "yunshu-internal-gpt-image-2" || version != "1.2.1" {
			return nil
		}
		ratios := []string{"1:1", "3:2", "2:3", "4:3", "3:4", "5:4", "4:5", "16:9", "9:16", "2:1", "1:2", "21:9", "9:21"}
		return map[string]any{
			"type": "object", "x-model-kind": MediaImage,
			"properties": map[string]any{
				"resolution":       map[string]any{"type": "string", "enum": []string{"1k", "2k", "4k"}, "default": "1k"},
				"size":             map[string]any{"type": "string", "enum": ratios, "default": "1:1"},
				"aspect_ratio":     map[string]any{"type": "string", "enum": ratios, "x-alias-for": "size"},
				"n":                map[string]any{"type": "integer", "enum": []int{1}, "default": 1},
				"reference_images": map[string]any{"type": "array", "items": map[string]any{"type": "string", "format": "uri", "pattern": "^https://"}, "maxItems": 6},
			},
			"x-reference-limits":     referenceLimits(6, 0, 0),
			"x-size-semantics":       "aspect_ratio",
			"x-resolution-semantics": "tariff_tier_not_exact_pixels",
		}
	case "hailuo":
		if model != "MiniMax-H3" || (version != "1.2.3" && version != "1.3.0" && version != "1.5.0-harnes.1") {
			return nil
		}
		parameters := map[string]any{
			"type": "object", "x-model-kind": MediaVideo,
			"properties": map[string]any{
				"seconds":    map[string]any{"type": "integer", "minimum": 4, "maximum": 15, "default": 5},
				"resolution": map[string]any{"type": "string", "enum": []string{"768P", "2K"}, "default": "768P"},
				"ratio":      map[string]any{"type": "string", "enum": []string{"adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"}},
			},
			"x-reference-limits":           referenceLimits(9, 3, 3),
			"x-reference-frame-max-images": 2,
			"x-reference-modes-exclusive":  true,
			"x-reference-file-max-bytes":   map[string]int{"input_reference": 20 * 1024 * 1024, "reference_image": 30 * 1024 * 1024, "reference_video": 50 * 1024 * 1024, "reference_audio": 15 * 1024 * 1024},
			"x-default-ratio":              map[string]string{"text": "16:9", "visual_reference": "adaptive"},
		}
		if parallelism := GetH3ClientConcurrencyHint(); parallelism != nil {
			parameters["x-client-concurrency"] = map[string]any{
				"schema":           1,
				"atomic_admission": true,
				"max_parallelism":  *parallelism,
				"model":            "MiniMax-H3",
				"scope":            "shared_account_pool",
				"reservation":      false,
			}
		}
		return parameters
	default:
		return nil
	}
}

// GetSupportedEndpointMap 返回全局端点到路径的映射
func GetSupportedEndpointMap() map[string]common.EndpointInfo {
	return supportedEndpointMap
}
