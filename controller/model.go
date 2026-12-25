package controller

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/ai360"
	"github.com/QuantumNous/new-api/relay/channel/lingyiwanwu"
	"github.com/QuantumNous/new-api/relay/channel/minimax"
	"github.com/QuantumNous/new-api/relay/channel/moonshot"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

// https://platform.openai.com/docs/api-reference/models/list

var openAIModels []dto.OpenAIModels
var openAIModelsMap map[string]dto.OpenAIModels
var channelId2Models map[int][]string

func init() {
	// https://platform.openai.com/docs/models/model-endpoint-compatibility
	for i := range constant.APITypeDummy {
		if i == constant.APITypeAIProxyLibrary {
			continue
		}
		adaptor := relay.GetAdaptor(i)
		channelName := adaptor.GetChannelName()
		modelNames := adaptor.GetModelList()
		for _, modelName := range modelNames {
			openAIModels = append(openAIModels, dto.OpenAIModels{
				Id:      modelName,
				Object:  "model",
				Created: 1626777600,
				OwnedBy: channelName,
			})
		}
	}
	for _, modelName := range ai360.ModelList {
		openAIModels = append(openAIModels, dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: ai360.ChannelName,
		})
	}
	for _, modelName := range moonshot.ModelList {
		openAIModels = append(openAIModels, dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: moonshot.ChannelName,
		})
	}
	for _, modelName := range lingyiwanwu.ModelList {
		openAIModels = append(openAIModels, dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: lingyiwanwu.ChannelName,
		})
	}
	for _, modelName := range minimax.ModelList {
		openAIModels = append(openAIModels, dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: minimax.ChannelName,
		})
	}
	for modelName, _ := range constant.MidjourneyModel2Action {
		openAIModels = append(openAIModels, dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: "midjourney",
		})
	}
	openAIModelsMap = make(map[string]dto.OpenAIModels)
	for _, aiModel := range openAIModels {
		openAIModelsMap[aiModel.Id] = aiModel
	}
	channelId2Models = make(map[int][]string)
	for i := 1; i <= constant.ChannelTypeDummy; i++ {
		apiType, success := common.ChannelType2APIType(i)
		if !success || apiType == constant.APITypeAIProxyLibrary {
			if models := channelTypePluginModels(i); len(models) > 0 {
				channelId2Models[i] = models
			}
			continue
		}
		meta := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: i,
		}}
		adaptor := relay.GetAdaptor(apiType)
		adaptor.Init(meta)
		channelId2Models[i] = adaptor.GetModelList()
		if len(channelId2Models[i]) == 0 {
			if models := channelTypePluginModels(i); len(models) > 0 {
				channelId2Models[i] = models
			}
		}
	}
	openAIModels = lo.UniqBy(openAIModels, func(m dto.OpenAIModels) string {
		return m.Id
	})
}

// channelTypePluginModels lists the models of every plugin declaring a
// built-in channel type, each once, in plugin key order.
func channelTypePluginModels(channelType int) []string {
	var models []string
	for _, plugin := range jsplugin.DefaultRegistry.PluginsByChannelType(channelType) {
		for _, name := range plugin.Meta.Models {
			if !slices.Contains(models, name) {
				models = append(models, name)
			}
		}
	}
	return models
}

func channelOwnerName(channelType int) string {
	apiType, success := common.ChannelType2APIType(channelType)
	if !success {
		return strings.ToLower(constant.GetChannelTypeName(channelType))
	}
	adaptor := relay.GetAdaptor(apiType)
	if adaptor == nil {
		return strings.ToLower(constant.GetChannelTypeName(channelType))
	}
	adaptor.Init(&relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType: channelType,
	}})
	if name := strings.TrimSpace(adaptor.GetChannelName()); name != "" {
		return name
	}
	return strings.ToLower(constant.GetChannelTypeName(channelType))
}

func getPreferredModelOwners(modelNames []string, groups []string) map[string]string {
	channelTypes, err := model.GetPreferredModelOwnerChannelTypes(modelNames, groups)
	if err != nil {
		common.SysLog(common.LogText("GetPreferredModelOwnerChannelTypes error: %v", err))
		return map[string]string{}
	}

	ownerByChannelType := make(map[int]string)
	owners := make(map[string]string, len(channelTypes))
	for modelName, channelType := range channelTypes {
		owner, ok := ownerByChannelType[channelType]
		if !ok {
			owner = channelOwnerName(channelType)
			ownerByChannelType[channelType] = owner
		}
		if owner != "" {
			owners[modelName] = owner
		}
	}
	return owners
}

func buildOpenAIModel(modelName string, ownerByModel map[string]string) dto.OpenAIModels {
	var oaiModel dto.OpenAIModels
	if staticModel, ok := openAIModelsMap[modelName]; ok {
		oaiModel = staticModel
	} else {
		oaiModel = dto.OpenAIModels{
			Id:      modelName,
			Object:  "model",
			Created: 1626777600,
			OwnedBy: "custom",
		}
	}
	if owner, ok := ownerByModel[modelName]; ok && owner != "" {
		oaiModel.OwnedBy = owner
	}
	oaiModel.SupportedEndpointTypes = model.GetModelSupportEndpointTypes(modelName)
	return oaiModel
}

type modelListGroups struct {
	userGroup   string
	tokenGroup  string
	ownerGroups []string
}

func getModelListGroups(c *gin.Context) (modelListGroups, error) {
	tokenGroup := common.GetContextKeyString(c, constant.ContextKeyTokenGroup)
	userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	if userGroup == "" && (tokenGroup == "" || tokenGroup == "auto") {
		var err error
		userGroup, err = model.GetUserGroup(c.GetInt("id"), false)
		if err != nil {
			return modelListGroups{}, err
		}
	}

	if tokenGroup == "auto" {
		return modelListGroups{
			userGroup:   userGroup,
			tokenGroup:  tokenGroup,
			ownerGroups: service.GetRequestAutoGroups(c, userGroup),
		}, nil
	}

	group := userGroup
	if tokenGroup != "" {
		group = tokenGroup
	}
	return modelListGroups{
		userGroup:   userGroup,
		tokenGroup:  tokenGroup,
		ownerGroups: []string{group},
	}, nil
}

func ListModels(c *gin.Context, modelType int) {
	c.Header("Cache-Control", "private, no-store")
	c.Writer.Header().Add("Vary", service.ModelLimitsVersionHeader)
	service.RefreshBlackrxCatalog(c.Request.Context())

	userModelNames := make([]string, 0)
	groups, err := getModelListGroups(c)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "get user group failed",
		})
		return
	}
	ownerGroups := groups.ownerGroups
	modelLimitEnable := common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled)
	var tokenModelLimit map[string]bool
	if modelLimitEnable {
		s, ok := common.GetContextKey(c, constant.ContextKeyTokenModelLimit)
		if ok {
			tokenModelLimit, _ = s.(map[string]bool)
		}
		if tokenModelLimit == nil {
			tokenModelLimit = map[string]bool{}
		}
	}
	models := service.GetGroupsEnabledModels(ownerGroups)
	models = service.FilterUnavailableCatalogModels(models, ownerGroups)
	models, err = legacySelectableModelNames(models)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "model_config_unavailable", "message": "Model configuration is unavailable"}})
		return
	}
	for _, modelName := range models {
		if modelLimitEnable {
			matchingName := ratio_setting.RoutingMatchModelName(modelName)
			if !tokenModelLimit[modelName] && !tokenModelLimit[matchingName] {
				continue
			}
		}
		if !helper.HasModelBillingConfig(modelName) {
			continue
		}
		userModelNames = append(userModelNames, modelName)
	}

	ownerByModel := map[string]string{}
	if len(ownerGroups) > 0 {
		ownerByModel = getPreferredModelOwners(userModelNames, ownerGroups)
	}
	userOpenAiModels := make([]dto.OpenAIModels, 0, len(userModelNames))
	capacities, err := service.ModelCapacitiesForGroups(userModelNames, ownerGroups)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "model_capacity_unavailable", "message": "Model capacity configuration is unavailable"}})
		return
	}
	for _, modelName := range userModelNames {
		capacity := service.CatalogModelCapacity(capacities[modelName], c.GetHeader(service.ModelLimitsVersionHeader) == "2")
		if capacity.Managed && len(capacity.Routes) == 0 {
			continue
		}
		entry := buildOpenAIModel(modelName, ownerByModel)
		entry.ContextWindow = capacity.ContextWindow
		entry.MaxOutputTokens = capacity.MaxOutputTokens
		entry.DefaultOutputTokens = capacity.DefaultOutputTokens
		userOpenAiModels = append(userOpenAiModels, entry)
	}

	switch modelType {
	case constant.ChannelTypeAnthropic:
		useranthropicModels := make([]dto.AnthropicModel, len(userOpenAiModels))
		for i, model := range userOpenAiModels {
			useranthropicModels[i] = dto.AnthropicModel{
				ID:          model.Id,
				CreatedAt:   time.Unix(int64(model.Created), 0).UTC().Format(time.RFC3339),
				DisplayName: model.Id,
				Type:        "model",
			}
		}
		firstID := ""
		lastID := ""
		if len(useranthropicModels) > 0 {
			firstID = useranthropicModels[0].ID
			lastID = useranthropicModels[len(useranthropicModels)-1].ID
		}
		serveCatalogJSON(c, gin.H{
			"data":     useranthropicModels,
			"first_id": firstID,
			"has_more": false,
			"last_id":  lastID,
		})
	case constant.ChannelTypeGemini:
		userGeminiModels := make([]dto.GeminiModel, len(userOpenAiModels))
		for i, model := range userOpenAiModels {
			userGeminiModels[i] = dto.GeminiModel{
				Name:        model.Id,
				DisplayName: model.Id,
			}
		}
		serveCatalogJSON(c, gin.H{
			"models":        userGeminiModels,
			"nextPageToken": nil,
		})
	default:
		pluginGeneration := jsplugin.DefaultRegistry.Generation()
		var h3Parameters map[string]any
		for _, entry := range userOpenAiModels {
			if entry.Id == "MiniMax-H3" {
				for _, price := range service.NarrowH3PricingParameters(c.Request.Context(), model.GetPricing(), ownerGroups) {
					if price.ModelName == "MiniMax-H3" {
						h3Parameters = price.Parameters
						break
					}
				}
				break
			}
		}
		presentation := model.CurrentClientModelPresentation()
		publicModels := make([]any, 0, len(userOpenAiModels))
		for _, entry := range userOpenAiModels {
			if approved, ok := ycapi.Lookup(entry.Id); ok {
				data, _ := common.Marshal(entry)
				var value map[string]any
				if common.Unmarshal(data, &value) != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				value["kind"] = approved.Kind
				value["display_name"] = presentation.DisplayName(entry.Id, approved.Name)
				parameters, prices := model.YcapiRuntimeCatalog(pluginGeneration, entry.Id)
				if approved.Kind == "text" {
					capacity := model.EffectiveModelCapacity{ContextWindow: entry.ContextWindow, MaxOutputTokens: entry.MaxOutputTokens, DefaultOutputTokens: entry.DefaultOutputTokens}
					var err error
					parameters, err = service.WithEffectiveTextCatalogCapacity(entry.Id, parameters, capacity)
					if err != nil {
						c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "model_capacity_unavailable", "message": "Model capacity configuration is unavailable"}})
						return
					}
				} else {
					parameters = model.WithMediaClientConcurrencyHint(parameters, "ycapi", entry.Id, approved.Kind)
				}
				value["parameters"] = parameters
				value["retail_price_rows"] = prices
				publicModels = append(publicModels, value)
			} else if candidate, ok := codebloom.Lookup(entry.Id); ok {
				data, err := common.Marshal(entry)
				if err != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				var value map[string]any
				if common.Unmarshal(data, &value) != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				value["kind"], value["display_name"] = candidate.Kind, presentation.DisplayName(entry.Id, model.ClientModelDisplayName(entry.Id))
				parameters := model.CodeBloomRuntimeParameters(pluginGeneration, entry.Id)
				if candidate.Kind == "text" {
					capacity := model.EffectiveModelCapacity{ContextWindow: entry.ContextWindow, MaxOutputTokens: entry.MaxOutputTokens, DefaultOutputTokens: entry.DefaultOutputTokens}
					parameters, err = service.WithEffectiveTextCatalogCapacity(entry.Id, parameters, capacity)
					if err != nil {
						c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "model_capacity_unavailable", "message": "Model capacity configuration is unavailable"}})
						return
					}
				} else if candidate.Kind == "image" {
					parameters = model.WithMediaClientConcurrencyHint(parameters, "codebloom-image", entry.Id, candidate.Kind)
				}
				value["parameters"] = parameters
				value["retail_price_rows"] = codebloom.ClientPrices(entry.Id)
				publicModels = append(publicModels, value)
			} else if kind, published := codebloom.PublishedModelKind(entry.Id); published && kind == "text" {
				data, err := common.Marshal(entry)
				if err != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				var value map[string]any
				if common.Unmarshal(data, &value) != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				capacity := model.EffectiveModelCapacity{ContextWindow: entry.ContextWindow, MaxOutputTokens: entry.MaxOutputTokens, DefaultOutputTokens: entry.DefaultOutputTokens}
				parameters, err := service.WithEffectiveTextCatalogCapacity(entry.Id, codebloom.ClientParameters(entry.Id), capacity)
				if err != nil {
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"code": "model_capacity_unavailable", "message": "Model capacity configuration is unavailable"}})
					return
				}
				value["kind"], value["display_name"], value["parameters"] = kind, presentation.DisplayName(entry.Id, model.ClientModelDisplayName(entry.Id)), parameters
				publicModels = append(publicModels, value)
			} else if entry.Id == "MiniMax-H3" {
				data, _ := common.Marshal(entry)
				var value map[string]any
				if common.Unmarshal(data, &value) != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				value["display_name"] = presentation.DisplayName(entry.Id, model.ClientModelDisplayName(entry.Id))
				if h3Parameters != nil {
					value["kind"], value["parameters"] = "video", h3Parameters
				}
				publicModels = append(publicModels, value)
			} else if label := presentation.DisplayName(entry.Id, ""); label != "" {
				publicModels = append(publicModels, struct {
					dto.OpenAIModels
					DisplayName string `json:"display_name"`
				}{entry, label})
			} else {
				publicModels = append(publicModels, entry)
			}
		}
		projected, revision, err := projectUnifiedModelCatalog(c, publicModels, "id", ownerGroups)
		if err != nil {
			c.JSON(503, gin.H{"error": gin.H{"code": "model_config_unavailable", "message": "Model configuration is unavailable"}})
			return
		}
		response := gin.H{"success": true, "data": projected, "object": "list"}
		if revision != "" {
			response["model_config_revision"] = revision
		}
		serveCatalogJSON(c, response)
	}
}

func ChannelListModels(c *gin.Context) {
	c.JSON(200, gin.H{
		"success": true,
		"data":    openAIModels,
	})
}

func DashboardListModels(c *gin.Context) {
	modelsByChannel := make(map[int][]string, len(channelId2Models))
	for channelType, models := range channelId2Models {
		modelsByChannel[channelType] = append([]string(nil), models...)
	}
	for channelType := 1; channelType <= constant.ChannelTypeDummy; channelType++ {
		if models := channelTypePluginModels(channelType); len(models) > 0 {
			modelsByChannel[channelType] = models
		}
	}
	c.JSON(200, gin.H{
		"success": true,
		"data":    modelsByChannel,
	})
}

func EnabledListModels(c *gin.Context) {
	service.RefreshBlackrxCatalog(c.Request.Context())
	c.JSON(200, gin.H{
		"success": true,
		"data":    service.FilterUnavailableCatalogModels(model.GetEnabledModels(), nil),
	})
}

func RetrieveModel(c *gin.Context, modelType int) {
	modelId := c.Param("model")
	if aiModel, ok := openAIModelsMap[modelId]; ok {
		switch modelType {
		case constant.ChannelTypeAnthropic:
			c.JSON(200, dto.AnthropicModel{
				ID:          aiModel.Id,
				CreatedAt:   time.Unix(int64(aiModel.Created), 0).UTC().Format(time.RFC3339),
				DisplayName: aiModel.Id,
				Type:        "model",
			})
		default:
			c.JSON(200, aiModel)
		}
	} else {
		openAIError := types.OpenAIError{
			Message: fmt.Sprintf("The model '%s' does not exist", modelId),
			Type:    "invalid_request_error",
			Param:   "model",
			Code:    "model_not_found",
		}
		c.JSON(200, gin.H{
			"error": openAIError,
		})
	}
}
