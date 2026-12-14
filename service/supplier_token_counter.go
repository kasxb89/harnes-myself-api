package service

import (
	"math/big"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
)

// This snapshot belongs only to a freshly admitted request. It is not read
// from current configuration during settlement and never changes its charge.
type supplierTokenCounterSnapshot struct {
	Token                  billingexpr.SupplierTokenLiability
	Currency               string
	PerUSD                 string
	CNYPerUSD              string
	QuotaPerUSD            string
	RetailExpressionSHA256 string
}

// supplierTokenCounterMarginProven uses a deliberately conservative envelope.
// Input, read prefix and write prefix can each reach raw prompt length; read
// and write need not be disjoint. Customer P plus its separately priced cache
// buckets is at least raw prompt length, including its existing zero clamp.
// Therefore EACH priced input bucket must cover input+read+max(write TTL).
// This loses precision but cannot hide a supplier bucket in customer P.
func supplierTokenCounterMarginProven(expression string, group float64, domain *billingexpr.SupplierLiabilityDomain, policy *billingexpr.SupplierLiabilityPolicy) bool {
	if domain == nil || policy == nil || !billingexpr.ValidSupplierTokenCounterRecipe(domain.Token) || domain.Token.CounterRecipe != billingexpr.SupplierTokenCounterPrefixUpperV1 {
		return false
	}
	token := *domain.Token
	input, inputOK := supplierRat(token.InputAmount)
	read, readOK := supplierRat(token.CacheReadAmount)
	write, writeOK := supplierTokenMaximumWriteRate(&token)
	if !inputOK || !readOK || !writeOK {
		return false
	}
	envelope := new(big.Rat).Add(input, read)
	envelope.Add(envelope, write)
	token.InputAmount = envelope.RatString()
	token.CacheReadAmount = token.InputAmount
	token.CacheWriteAmount = token.InputAmount
	token.CacheWrite1HAmount = token.InputAmount
	token.CacheMode = "write_ttl"
	token.CounterRecipe, token.CacheWrite12HAmount = "", ""
	copy := *domain
	copy.Token = &token
	return supplierTokenMarginProven(expression, group, &copy, policy)
}

func supplierTokenMaximumWriteRate(token *billingexpr.SupplierTokenLiability) (*big.Rat, bool) {
	maximum := new(big.Rat)
	for _, text := range []string{token.CacheWriteAmount, token.CacheWrite1HAmount, token.CacheWrite12HAmount} {
		rate, ok := supplierRat(text)
		if !ok {
			return nil, false
		}
		if rate.Cmp(maximum) > 0 {
			maximum.Set(rate)
		}
	}
	return maximum, true
}

type supplierTokenCounterView struct {
	Prompt, Completion, Read, Write int
	Write30m, Write12h              *int
	ReadUnreported, WriteUnreported bool
}

// The private view preserves new producer fields without changing the legacy
// customer normalizer. Unreported counts use their reviewed upper bound, never
// an implicit zero. Alias totals use max, not a sum of duplicate spellings.
func supplierTokenCounters(usage *dto.Usage, maximum int64) (supplierTokenCounterView, bool) {
	var view supplierTokenCounterView
	if usage == nil || usage.BillingUsage == nil || usage.BillingUsage.Estimated || usage.BillingUsage.OpenAIUsage == nil || usage.BillingUsage.Semantic != dto.BillingUsageSemanticOpenAI {
		return view, false
	}
	raw := usage.BillingUsage.OpenAIUsage
	if raw.PromptTokens > 0 && raw.InputTokens > 0 && raw.PromptTokens != raw.InputTokens || raw.CompletionTokens > 0 && raw.OutputTokens > 0 && raw.CompletionTokens != raw.OutputTokens {
		return view, false
	}
	canonical, ok := usage.BillingUsage.CanonicalUsage()
	if !ok || canonical.PromptTokens < 0 || canonical.CompletionTokens < 0 || int64(canonical.PromptTokens) > maximum || int64(canonical.CompletionTokens) > maximum {
		return view, false
	}
	if raw.TotalTokens < 0 || raw.TotalTokens != 0 && int64(raw.TotalTokens) != int64(canonical.PromptTokens)+int64(canonical.CompletionTokens) || canonical.CompletionTokenDetails.ImageTokens != 0 || canonical.CompletionTokenDetails.AudioTokens != 0 || canonical.ClaudeCacheCreation1hTokens != 0 || canonical.ClaudeCacheCreation5mTokens != 0 {
		return view, false
	}
	// Customer canonicalization intentionally gives prompt-details precedence.
	// Cost evidence must instead inspect BOTH original producer objects: an
	// explicit prompt zero must not erase an input-details liability.
	view, ok = supplierTokenPrefixCounters(raw.PromptTokensDetails, canonical.PromptTokens)
	if !ok {
		return view, false
	}
	view.Completion = canonical.CompletionTokens
	if raw.InputTokensDetails != nil {
		other, valid := supplierTokenPrefixCounters(*raw.InputTokensDetails, view.Prompt)
		if !valid {
			return view, false
		}
		if view.ReadUnreported && !other.ReadUnreported {
			view.Read = other.Read
		} else if !view.ReadUnreported && !other.ReadUnreported {
			view.Read = max(view.Read, other.Read)
		}
		view.ReadUnreported = view.ReadUnreported && other.ReadUnreported
		if view.WriteUnreported && !other.WriteUnreported {
			view.Write = other.Write
		} else if !view.WriteUnreported && !other.WriteUnreported {
			view.Write = max(view.Write, other.Write)
		}
		view.WriteUnreported = view.WriteUnreported && other.WriteUnreported
		if other.Write30m != nil && (view.Write30m == nil || *other.Write30m > *view.Write30m) {
			value := *other.Write30m
			view.Write30m = &value
		}
		if other.Write12h != nil && (view.Write12h == nil || *other.Write12h > *view.Write12h) {
			value := *other.Write12h
			view.Write12h = &value
		}
	}
	remaining := view.Write
	for _, count := range []*int{view.Write30m, view.Write12h} {
		if count != nil {
			if *count > remaining {
				return view, false
			}
			remaining -= *count
		}
	}
	return view, true
}

func supplierTokenPrefixCounters(details dto.InputTokenDetails, prompt int) (supplierTokenCounterView, bool) {
	view := supplierTokenCounterView{Prompt: prompt}
	if details.PrivateCacheCounterConflict || details.ImageTokens != 0 || details.AudioTokens != 0 || details.TextTokens < 0 || details.TextTokens > prompt || details.CachedTokens < 0 || details.CacheWriteTokens < 0 || details.CachedCreationTokens < 0 || details.CacheCreationInputTokens < 0 {
		return view, false
	}
	if cached := details.CachedTokensDetails; cached != nil {
		if cached.ImageTokens != nil && *cached.ImageTokens != 0 || cached.AudioTokens != nil && *cached.AudioTokens != 0 || cached.TextTokens != nil && (*cached.TextTokens < 0 || *cached.TextTokens > prompt) {
			return view, false
		}
	}
	view.Read = details.CachedTokens
	view.ReadUnreported = view.Read == 0 // legacy scalar has no presence bit
	if view.ReadUnreported {
		view.Read = prompt
	}
	view.Write = max(details.CacheWriteTokens, details.CachedCreationTokens, details.CacheCreationInputTokens)
	view.WriteUnreported = view.Write == 0 && len(details.PrivateCacheCreationInputTokens) == 0
	if len(details.PrivateCacheCreationInputTokens) != 0 {
		var count *int
		if common.Unmarshal(details.PrivateCacheCreationInputTokens, &count) != nil || count == nil || *count < 0 {
			return view, false
		}
		view.Write = max(view.Write, *count)
	}
	if view.WriteUnreported {
		view.Write = prompt
	}
	if view.Read > prompt || view.Write > prompt {
		return view, false
	}
	if len(details.PrivateCacheWriteTokensDetails) != 0 {
		var split map[string]any
		if common.Unmarshal(details.PrivateCacheWriteTokensDetails, &split) != nil || split == nil {
			return view, false
		}
		for key := range split {
			if key != "ttl_30m_tokens" && key != "ttl_12h_tokens" {
				return view, false
			}
		}
		var counts struct {
			Short *int `json:"ttl_30m_tokens"`
			Long  *int `json:"ttl_12h_tokens"`
		}
		if common.Unmarshal(details.PrivateCacheWriteTokensDetails, &counts) != nil {
			return view, false
		}
		view.Write30m, view.Write12h = counts.Short, counts.Long
	} else if typed := details.CacheWriteTokensDetails; typed != nil {
		// A locally constructed rc.52 usage value need not have a wire sidecar.
		view.Write30m, view.Write12h = &typed.TTL30mTokens, &typed.TTL12hTokens
	}
	remaining := view.Write
	for _, count := range []*int{view.Write30m, view.Write12h} {
		if count != nil {
			if *count < 0 || *count > remaining {
				return view, false
			}
			remaining -= *count
		}
	}
	return view, true
}

func supplierTokenCounterCostCNY(snapshot *supplierTokenCounterSnapshot, view supplierTokenCounterView) (*big.Rat, bool) {
	if snapshot == nil || !billingexpr.ValidSupplierTokenCounterRecipe(&snapshot.Token) || snapshot.Token.CounterRecipe != billingexpr.SupplierTokenCounterPrefixUpperV1 || snapshot.Token.Units != 1000000 || snapshot.Token.MaximumTokens <= 0 || snapshot.Token.MaximumTokens > int64(common.MaxQuota) || view.Prompt < 0 || view.Completion < 0 || int64(view.Prompt) > snapshot.Token.MaximumTokens || int64(view.Completion) > snapshot.Token.MaximumTokens || view.Read < 0 || view.Read > view.Prompt || view.Write < 0 || view.Write > view.Prompt {
		return nil, false
	}
	token := &snapshot.Token
	input, inputOK := supplierRat(token.InputAmount)
	output, outputOK := supplierRat(token.OutputAmount)
	read, readOK := supplierRat(token.CacheReadAmount)
	write, writeOK := supplierTokenMaximumWriteRate(token)
	if !inputOK || !outputOK || !readOK || !writeOK {
		return nil, false
	}
	// All prompt tokens retain input liability in this upper bound. Do not
	// subtract read/write prefixes or guess their overlap/default TTL.
	cost := new(big.Rat).Mul(input, big.NewRat(int64(view.Prompt), 1))
	cost.Add(cost, new(big.Rat).Mul(output, big.NewRat(int64(view.Completion), 1)))
	cost.Add(cost, new(big.Rat).Mul(read, big.NewRat(int64(view.Read), 1)))
	cost.Add(cost, new(big.Rat).Mul(write, big.NewRat(int64(view.Write), 1)))
	cost.Quo(cost, big.NewRat(token.Units, 1))
	fx, ok := supplierRat(snapshot.CNYPerUSD)
	if !ok || fx.Sign() <= 0 {
		return nil, false
	}
	switch snapshot.Currency {
	case "CNY":
	case "USD":
		cost.Mul(cost, fx)
	case "CREDIT":
		per, ok := supplierRat(snapshot.PerUSD)
		if !ok || per.Sign() <= 0 {
			return nil, false
		}
		cost.Mul(cost, fx).Quo(cost, per)
	default:
		return nil, false
	}
	return cost, true
}

// The reviewed v1 prefix contract treats the new alias and the 12h split as
// supplier evidence only. Preserve its original retail counts without changing
// the raw producer usage, the cost audit, or ordinary rc.52 tariffs.
func supplierCounterRetailUsage(info *relaycommon.RelayInfo, usage *dto.Usage) *dto.Usage {
	if info == nil || usage == nil || info.TieredBillingSnapshot == nil {
		return usage
	}
	snapshot, _ := info.SupplierLiabilitySnapshot.(*supplierTextLiabilitySnapshot)
	if snapshot == nil || snapshot.CounterCost == nil ||
		snapshot.CounterCost.Token.CounterRecipe != billingexpr.SupplierTokenCounterPrefixUpperV1 ||
		snapshot.CounterCost.RetailExpressionSHA256 != info.TieredBillingSnapshot.ExprHash {
		return usage
	}
	retail := *usage
	retail.PromptTokensDetails.CacheCreationInputTokens = 0
	retail.PromptTokensDetails.CacheWriteTokensDetails = nil
	return &retail
}

func auditSupplierTokenCounterMargin(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage, quota int) map[string]any {
	if info == nil {
		return nil
	}
	snapshot, ok := info.SupplierLiabilitySnapshot.(*supplierTextLiabilitySnapshot)
	if !ok || snapshot.CounterCost == nil {
		return nil
	}
	frozen := snapshot.CounterCost
	admin := map[string]any{"status": "UNKNOWN", "actual_supplier_invoice": false, "cost_is_upper_bound": true, "counter_recipe": frozen.Token.CounterRecipe, "domain_id": snapshot.DomainID, "evidence_sha256": snapshot.EvidenceSHA256, "body_sha256": snapshot.BodySHA256, "model_version": snapshot.ModelVersion, "retail_expression_sha256": frozen.RetailExpressionSHA256}
	billing := info.TieredBillingSnapshot
	if c == nil || c.Request != nil && c.Request.Context().Err() != nil || common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) || billing == nil || billing.ExprHash != frozen.RetailExpressionSHA256 || billingexpr.ExprHashString(billing.ExprString) != billing.ExprHash || billing.GroupRatio != snapshot.GroupRatio || billing.BillingTime != snapshot.BillingTime {
		return admin
	}
	view, ok := supplierTokenCounters(usage, frozen.Token.MaximumTokens)
	if !ok {
		return admin
	}
	cost, ok := supplierTokenCounterCostCNY(frozen, view)
	fx, fxOK := supplierRat(frozen.CNYPerUSD)
	qpu, quotaOK := supplierRat(frozen.QuotaPerUSD)
	if !ok || !fxOK || !quotaOK || qpu.Sign() <= 0 || quota < 0 {
		return admin
	}
	admin["cost_bound_cny_rational"] = cost.RatString()
	admin["read_count_unreported"] = view.ReadUnreported
	admin["write_count_unreported"] = view.WriteUnreported
	if view.Write30m != nil {
		admin["observed_write_30m_tokens"] = *view.Write30m
	}
	if view.Write12h != nil {
		admin["observed_write_12h_tokens"] = *view.Write12h
	}
	retail := new(big.Rat).Mul(big.NewRat(int64(quota), 1), fx)
	retail.Quo(retail, qpu)
	admin["status"] = "INVARIANT_NOT_PROVEN"
	if view.Prompt+view.Completion == 0 && quota == 0 {
		admin["status"] = "ZERO_USAGE_UNCHANGED"
	} else if retail.Cmp(cost) > 0 {
		admin["status"] = "REVIEWED_USAGE_COST_UPPER_BOUND"
	}
	return admin
}
