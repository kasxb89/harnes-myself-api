package service

import (
	"net/http"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/gin-gonic/gin"
)

const ModelConfigurationHeader = "X-Yunshu-Model-Config-Version"
const ModelConfigurationResultHeader = "X-Yunshu-Model-Config-Result"
const modelConfigurationCaptureKey = "model_configuration_capture"

func CheckModelBillingConfiguration(c *gin.Context, name string) *types.NewAPIError {
	if model.ModelBillingConfigured(name) {
		return nil
	}
	return modelConfigurationRejection(c, "model_price_unavailable")
}

func BindCapturedTextRoutes(c *gin.Context, info *relaycommon.RelayInfo) {
	BindCapturedSupplierLiability(c, info)
	info.TextRouteBindings = nil
	info.TextCostPolicy = nil
	info.TextCostSnapshot = nil
	info.TextCostObservation = nil
	value, exists := c.Get(modelConfigurationCaptureKey)
	if !exists {
		return
	}
	capture := value.(modelConfigurationCapture)
	if capture.Record == nil || capture.Record.Definition.Kind != "text" {
		return
	}
	if policy := capture.Record.Definition.TextCostPolicy; policy != nil && policy.Policy != "disabled" {
		copy := *policy
		info.TextCostPolicy = &copy
	}
	info.TextRouteBindings = make([]relaycommon.TextRouteBinding, 0, len(capture.Record.Definition.Routes))
	for _, route := range capture.Record.Definition.Routes {
		if route.Enabled {
			info.TextRouteBindings = append(info.TextRouteBindings, relaycommon.TextRouteBinding{ChannelID: route.ChannelID, Group: route.Group, UpstreamModel: route.UpstreamModel, Protocol: route.TextProtocol})
		}
	}
}

// BindCapturedSupplierLiability keeps prospective cost evidence private and
// request-local for every legacy family. Sticky funding/attempt fences are not
// cleared when a later route or fallback omits its policy.
func BindCapturedSupplierLiability(c *gin.Context, info *relaycommon.RelayInfo) {
	legacyRequired := info.SupplierLiabilityPolicy != nil || info.SupplierLiabilitySnapshot != nil || info.SupplierLiabilityFundingRequired || info.SupplierLiabilityProviderAttempted
	info.SupplierLiabilityPolicy = nil
	info.SupplierLiabilitySnapshot = nil
	value, ok := c.Get(modelConfigurationCaptureKey)
	if !ok {
		return
	}
	capture := value.(modelConfigurationCapture)
	if capture.Record != nil {
		if !legacyRequired && capturedNativeSupplierPolicyScope(c, info, capture) {
			return
		}
		// Captured published definitions are immutable; guards never mutate it.
		// Explicit disable is absence for a fresh request. Sticky request flags
		// still prevent a later fallback from shedding an earlier active policy.
		if policy := capture.Record.Definition.SupplierLiabilityPolicy; policy != nil && policy.Policy != "disabled" {
			info.SupplierLiabilityPolicy = policy
		}
	}
}

// Native quotes own an independently frozen, strictly checked whole-order
// tariff. Only AttachMediaGenerationQuote installs both this private typed
// context and the authenticated operation binding. JSON/spec/header markers
// cannot opt a legacy request out, nor can a fallback shed a sticky fence.
func capturedNativeSupplierPolicyScope(c *gin.Context, info *relaycommon.RelayInfo, capture modelConfigurationCapture) bool {
	if c == nil || c.Request == nil || info == nil || info.ChannelMeta == nil || info.Billing != nil || info.TextCostProviderAttempted || capture.Record == nil || capture.Record.Definition.MediaExecution == nil || capture.Version == "" {
		return false
	}
	value, exists := c.Get(mediaGenerationPrivateContextKey)
	private, typed := value.(mediaGenerationContext)
	if !exists || !typed || private.Quote.QuoteID == "" || private.Quote.OperationKey == "" || private.Quote.TaskID != "" || private.Quote.ExpiresAt <= time.Now().Unix() || private.Quote.Model != capture.Name || private.Quote.ModelConfigVersion != capture.Version || private.Frozen.Request.Model != capture.Name || private.Frozen.Request.ModelVersion != capture.Version || info.OriginModelName != capture.Name || info.UserId != private.Quote.UserID || info.TokenId != private.Quote.TokenID || info.ChannelId != private.Quote.ChannelID || common.GenerateHMAC("media-v2-key:"+info.ApiKey) != private.Quote.CredentialDigest {
		return false
	}
	binding, bound := model.MediaGenerationQuoteBindingFromContext(c.Request.Context())
	if !bound || binding != MediaGenerationBinding(&private.Quote) {
		return false
	}
	expression, priced := billing_setting.ResolveTaskBillingExpr("ycapi", capture.Name, capture.Name)
	return priced && validateMediaGenerationStrictQuote(&private.Quote, private.Frozen, expression) == nil
}

// An explicit binding chooses the existing host adapter, independently of the
// stable public model ID. Legacy records retain their original prefix policy.
// The captured routes survive configuration changes and channel retries.
func YCAPITextModel(info *relaycommon.RelayInfo) (ycapi.Model, bool) {
	if info.TextRouteBindings != nil {
		for _, route := range info.TextRouteBindings {
			if info.ChannelMeta == nil || route.ChannelID != info.ChannelId || info.UsingGroup != "" && info.UsingGroup != "auto" && route.Group != info.UsingGroup {
				continue
			}
			switch route.Protocol {
			case "openai":
				return ycapi.Model{}, false
			case "ycapi_fixed_lane":
				entry, ok := ycapi.Lookup(route.UpstreamModel)
				if !ok {
					entry, ok = ycapi.Lookup("ycapi-" + route.UpstreamModel)
				}
				return entry, ok && entry.Kind == "text"
			}
		}
	}
	entry, ok := ycapi.Lookup(info.OriginModelName)
	return entry, ok && entry.Kind == "text"
}

type modelConfigurationCapture struct {
	Name, Version string
	Record        *model.PublishedModelConfiguration
}

func modelConfigurationRejection(c *gin.Context, code string) *types.NewAPIError {
	if !c.GetBool("model_configuration_billing_started") && H3SubmissionFromContext(c) == nil && MediaSubmissionFromContext(c) == nil {
		c.Set("model_configuration_unsent", true)
		c.Header("X-New-Api-Task-Id", "")
		c.Header(ModelConfigurationResultHeader, "rejected-before-billing")
	}
	return types.WithOpenAIError(types.OpenAIError{Code: code, Type: "invalid_request_error", Message: "Model configuration changed or the selected parameters are unavailable. Refresh the model list before a new operation."}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// Capture is request-local. Existing task retrieval never calls it. An absent
// header is compatible with old clients, but a supplied stale header fails shut.
func CaptureModelConfiguration(c *gin.Context, name string) *types.NewAPIError {
	return captureModelConfiguration(c, name, false)
}

// Only the registered native handlers may prepare free assets, quotes and
// channel selection. This never authorizes charging: the shared relay/lock
// calls CaptureModelConfiguration again after AttachMediaGenerationQuote.
func CaptureMediaGenerationConfiguration(c *gin.Context, name string) *types.NewAPIError {
	if c.Request == nil || c.Request.Method != http.MethodPost || !slices.Contains([]string{"/v1/media-v2/assets", "/v1/media-v2/quotes", "/v1/media-v2/tasks"}, c.FullPath()) {
		return modelConfigurationRejection(c, "native_tool_required")
	}
	return captureModelConfiguration(c, name, true)
}

func validateCapturedLegacyMediaPolicy(c *gin.Context, capture modelConfigurationCapture) *types.NewAPIError {
	if capture.Record != nil && capture.Record.Definition.MediaExecution != nil && capture.Record.Definition.MediaExecution.LegacyPolicy == "native_only" {
		if _, verified := modelConfigurationRequestControls(c, capture); !verified {
			return modelConfigurationRejection(c, "native_tool_required")
		}
	}
	return nil
}

func captureModelConfiguration(c *gin.Context, name string, nativePreparation bool) *types.NewAPIError {
	if value, ok := c.Get(modelConfigurationCaptureKey); ok {
		capture := value.(modelConfigurationCapture)
		if capture.Name == name {
			if !nativePreparation {
				return validateCapturedLegacyMediaPolicy(c, capture)
			}
			return nil
		}
		if capture.Version != "" || c.GetHeader(ModelConfigurationHeader) != "" {
			return modelConfigurationRejection(c, "model_config_changed")
		}
	}
	release := model.ModelConfigurationReadLock()
	defer release()
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil {
		return modelConfigurationRejection(c, "model_config_unavailable")
	}
	capture := modelConfigurationCapture{Name: name}
	if record, ok := records[name]; ok {
		if !record.Definition.Enabled {
			return modelConfigurationRejection(c, "model_not_available")
		}
		capture.Record = &record
		capture.Version = model.ModelExecutionConfigurationVersion(name, record)
		if capture.Version == "" {
			return modelConfigurationRejection(c, "model_config_unavailable")
		}
	}
	requested := c.GetHeader(ModelConfigurationHeader)
	if requested != "" && (capture.Version == "" || requested != capture.Version) {
		return modelConfigurationRejection(c, "model_config_changed")
	}
	if !nativePreparation {
		if err := validateCapturedLegacyMediaPolicy(c, capture); err != nil {
			return err
		}
	}
	c.Set(modelConfigurationCaptureKey, capture)
	if capture.Version != "" {
		c.Header(ModelConfigurationHeader, capture.Version)
	}
	return nil
}

// LockModelConfiguration freezes the pricing read and reservation boundary.
// The caller must release before any provider HTTP request.
func LockModelConfiguration(c *gin.Context, name string, request any, usage ...map[string]any) (func(), *types.NewAPIError) {
	if err := CaptureModelConfiguration(c, name); err != nil {
		return func() {}, err
	}
	release := model.ModelConfigurationReadLock()
	fail := func(code string) (func(), *types.NewAPIError) {
		release()
		return func() {}, modelConfigurationRejection(c, code)
	}
	value, _ := c.Get(modelConfigurationCaptureKey)
	capture := value.(modelConfigurationCapture)
	records, err := model.CurrentPublishedModelConfigurations()
	if err != nil {
		return fail("model_config_unavailable")
	}
	record, managed := records[name]
	current := ""
	if managed {
		current = model.ModelExecutionConfigurationVersion(name, record)
	}
	if current != capture.Version || managed && !record.Definition.Enabled {
		return fail("model_config_changed")
	}
	if managed && common.GetContextKeyInt(c, constant.ContextKeyChannelId) > 0 {
		channel := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
		group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
		if !slices.ContainsFunc(record.Definition.Routes, func(route model.ModelConfigurationRoute) bool {
			return route.Enabled && route.ChannelID == channel && (group == "" || group == "auto" || route.Group == group) && model.IsChannelEnabledForGroupModel(route.Group, name, channel)
		}) {
			return fail("model_config_changed")
		}
	}
	controls, nativeQuote := modelConfigurationRequestControls(c, capture)
	if controls != nil && request != nil {
		encoded, err := common.Marshal(request)
		if err != nil {
			return fail("model_parameters_invalid")
		}
		var parameters map[string]any
		if common.Unmarshal(encoded, &parameters) != nil {
			return fail("model_parameters_invalid")
		}
		// Native quotes already bind canonical parameters to frozen usage facts;
		// the legacy alias overlay would replace native string enums with numbers.
		if len(usage) > 0 && !nativeQuote {
			parameters = model.ModelConfigurationUsageParameters(parameters, usage[0])
		}
		if model.ModelParameterValues(controls, parameters) != nil {
			return fail("model_parameters_invalid")
		}
	}
	return release, nil
}

func modelConfigurationRequestControls(c *gin.Context, capture modelConfigurationCapture) (map[string]any, bool) {
	if capture.Record == nil {
		return nil, false
	}
	// Only AttachMediaGenerationQuote installs this typed, verified context.
	// Client JSON and legacy task parameters cannot select the native namespace.
	if value, exists := c.Get(mediaGenerationPrivateContextKey); exists {
		if native, ok := value.(mediaGenerationContext); ok && native.Quote.Model == capture.Name && native.Quote.ModelConfigVersion == capture.Version {
			return mediaGenerationNativeControls(capture.Record.Definition), true
		}
	}
	return capture.Record.Definition.Parameters, false
}

func CapturedModelConfigurationVersion(c *gin.Context) string {
	value, ok := c.Get(modelConfigurationCaptureKey)
	if !ok {
		return ""
	}
	return value.(modelConfigurationCapture).Version
}
