package service

import (
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/gin-gonic/gin"
)

const mediaGenerationPrivateContextKey = "host_media_generation_v2_quote"

type mediaGenerationContext struct {
	Quote  model.MediaGenerationQuote
	Frozen MediaGenerationFrozen
}

func AttachMediaGenerationQuote(c *gin.Context, q *model.MediaGenerationQuote) error {
	if c == nil || q == nil {
		return errors.New("quote unavailable")
	}
	a, err := MediaGenerationActorFromContext(c)
	if err != nil || a.UserID != q.UserID || a.TokenID != q.TokenID || a.OwnerDigest != q.OwnerDigest {
		return errors.New("quote unavailable")
	}
	var frozen MediaGenerationFrozen
	if common.UnmarshalJsonStr(string(q.UsageFactsJSON), &frozen) != nil || frozen.Request.Model != q.Model || MediaGenerationRequestDigest(frozen.Request) != q.RequestSHA256 {
		return errors.New("quote unavailable")
	}
	if frozen.Batch != nil && !MediaGenerationBatchClientSupported(c) {
		return ErrMediaBatchClientUnsupported
	}
	route, err := MediaGenerationRouteFromContext(c)
	if err != nil || route.ChannelID != q.ChannelID || route.ConfigHash != q.ChannelConfigHash || route.CredentialDigest != q.CredentialDigest {
		return errors.New("quote_changed")
	}
	record, contract, err := mediaGenerationRecord(q.Model)
	if err != nil || model.ModelExecutionConfigurationVersion(q.Model, record) != q.ModelConfigVersion {
		return errors.New("model_version_changed")
	}
	if err = validateMediaGenerationFrozenSemantics(q, contract, frozen); err != nil {
		return err
	}
	if err = validateMediaGenerationReviewedSpecification(record.Definition, contract, frozen.Parameters, frozen.Request.Assets); err != nil {
		return err
	}
	if err := ycapi.ValidateMediaParameterConditions(contract, frozen.Parameters); err != nil {
		return err
	}
	expression, priced := billing_setting.ResolveTaskBillingExpr("ycapi", q.Model, q.Model)
	if !priced {
		return errors.New("model_price_unavailable")
	}
	if err := validateMediaGenerationStrictQuote(q, frozen, expression); err != nil {
		return err
	}
	if frozen.StrictMargin.OriginalGroupRatio != GetUserGroupRatio(common.GetContextKeyString(c, constant.ContextKeyUserGroup), q.UsingGroup) {
		return errors.New("quote_changed")
	}
	if err := validateMediaGenerationVendorCost(frozen, expression); err != nil {
		return err
	}
	batch, err := mediaGenerationBatchUsage(record.Definition, contract, frozen.Parameters, frozen.Facts, expression)
	if err != nil {
		return err
	}
	if frozen.Batch == nil && batch != nil {
		if batch.RequestedOutputCount != 1 {
			return errors.New("quote_changed")
		}
		batch = nil // original count1 quote stays legacy even under a newer client
	}
	if MediaGenerationDigest(batch) != MediaGenerationDigest(frozen.Batch) {
		return errors.New("quote_changed")
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(q.PluginKey)
	if !ok || plugin.Meta.Version != q.PluginVersion || plugin.SourceHash != q.PluginSourceHash {
		return errors.New("quote_changed")
	}
	c.Set(mediaGenerationPrivateContextKey, mediaGenerationContext{*q, frozen})
	c.Request = c.Request.WithContext(model.WithMediaGenerationQuoteBinding(c.Request.Context(), MediaGenerationBinding(q)))
	return nil
}

// MediaGenerationPluginContext can only be constructed from the private Go
// context after authentication and database quote verification. Client JSON
// named mediaGenerationV2/nativeRequest is never consulted.
func MediaGenerationPluginContext(c *gin.Context, info *relaycommon.RelayInfo) (map[string]any, error) {
	if c == nil {
		return nil, nil
	}
	raw, ok := c.Get(mediaGenerationPrivateContextKey)
	if !ok {
		return nil, nil
	}
	private, ok := raw.(mediaGenerationContext)
	if !ok || info == nil || info.PublicTaskID == "" || info.OriginModelName != private.Quote.Model || info.ChannelId != private.Quote.ChannelID || common.GenerateHMAC("media-v2-key:"+info.ApiKey) != private.Quote.CredentialDigest {
		return nil, errors.New("invalid media quote context")
	}
	var params map[string]any
	if common.UnmarshalJsonStr(string(private.Quote.NativeParamsJSON), &params) != nil {
		return nil, errors.New("invalid media quote parameters")
	}
	maximum := 1
	if private.Frozen.Batch != nil {
		if !validMediaGenerationBatch(private.Frozen.Batch) {
			return nil, errors.New("invalid media batch context")
		}
		maximum = private.Frozen.Batch.RequestedOutputCount
	}
	native, err := ycapi.BuildMediaRuntimeRequest(private.Quote.Model, params, private.Quote.SupplierLane, info.PublicTaskID, private.Frozen.Request.Intent, maximum)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"nativeRequest": native, "usageFacts": private.Frozen.Facts, "kind": private.Quote.Kind, "retailCny": private.Quote.RetailCNY}
	if private.Frozen.VendorCost != nil {
		result["vendorCost"] = private.Frozen.VendorCost
	}
	if private.Frozen.Batch != nil {
		result["batch"] = private.Frozen.Batch
	}
	return result, nil
}
func ValidateMediaGenerationQuotedPrice(c *gin.Context, info *relaycommon.RelayInfo) error {
	raw, ok := c.Get(mediaGenerationPrivateContextKey)
	if !ok {
		return nil
	}
	private, ok := raw.(mediaGenerationContext)
	if !ok || info == nil || info.ChannelId != private.Quote.ChannelID || info.OriginModelName != private.Quote.Model || common.GenerateHMAC("media-v2-key:"+info.ApiKey) != private.Quote.CredentialDigest {
		return errors.New("quote_changed")
	}
	p := private.Frozen.StrictMargin
	snapshot := info.TieredBillingSnapshot
	if p == nil || snapshot == nil || snapshot.ExprHash != p.SourceExpressionSHA || MediaGenerationDigest(snapshot.UsageFacts) != MediaGenerationDigest(private.Frozen.Facts) || snapshot.GroupRatio != p.OriginalGroupRatio {
		return errors.New("quote_changed")
	}
	if err := validateMediaGenerationStrictQuote(&private.Quote, private.Frozen, snapshot.ExprString); err != nil {
		return err
	}
	// The quoted effective expression already includes any necessary replacement
	// and positive quota term. Never select a new policy during completion.
	copy := *snapshot
	copy.ExprString, copy.ExprHash = p.Expression, billingexpr.ExprHashString(p.Expression)
	copy.ExprVersion = billingexpr.ExprVersion(p.Expression)
	copy.BillingTime = p.BillingTime
	copy.NativeCostCNYPerUSD = p.CNYPerUSD
	copy.GroupRatio = p.EffectiveGroupRatio
	copy.QuotaPerUnit = common.QuotaPerUnit
	copy.EstimatedQuotaAfterGroup = int(private.Quote.ReserveQuota)
	value, trace, err := billingexpr.RunExprWithRequest(p.Expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: private.Frozen.Facts, EvaluationTime: time.Unix(p.BillingTime, 0)})
	if err != nil {
		return errors.New("quote_changed")
	}
	copy.EstimatedQuotaBeforeGroup = value * copy.QuotaPerUnit
	copy.EstimatedTier = trace.MatchedTier
	info.TieredBillingSnapshot = &copy
	info.PriceData.Quota, info.PriceData.QuotaToPreConsume = int(private.Quote.ReserveQuota), int(private.Quote.ReserveQuota)
	info.PriceData.FreeModel = false
	info.PriceData.GroupRatioInfo.GroupRatio = p.EffectiveGroupRatio
	if p.EffectiveGroupRatio != p.OriginalGroupRatio {
		info.PriceData.GroupRatioInfo.HasSpecialRatio = false
		info.PriceData.GroupRatioInfo.GroupSpecialRatio = -1
	}
	return nil
}
