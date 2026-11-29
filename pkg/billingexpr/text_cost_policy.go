package billingexpr

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// ReviewedFlashRetailExpression is the reviewed prospective retail contract,
// including its positive-usage rounding margin. It is not a reporting rule.
const ReviewedFlashRetailExpression = `deepseek_peak() ? tier("peak", (p + cr + c > 0 ? max((p * 2 + cr * 0.04 + c * 8) * 1.2, (p * 2 + cr * 0.04 + c * 8) + 14.6) : 0) / 7.3) : tier("off_peak", (p + cr + c > 0 ? max((p * 1 + cr * 0.02 + c * 4) * 1.2, (p * 1 + cr * 0.02 + c * 4) + 14.6) : 0) / 7.3)`

// TextCostPolicy is optional administrator-only prospective procurement
// evidence. Omitted historical configurations retain their original behavior.
// The first supported policy deliberately covers one reviewed route/domain.
type TextCostPolicy struct {
	SchemaVersion       int    `json:"schema_version"`
	Policy              string `json:"policy"`
	ChannelID           int    `json:"channel_id"`
	ChannelConfigSHA256 string `json:"channel_config_sha256"`
	EvidenceSHA256      string `json:"evidence_sha256"`
	EffectiveFrom       int64  `json:"effective_from"`
	EffectiveUntil      int64  `json:"effective_until"`
	InputCNYPerMillion  string `json:"input_cny_per_million"`
	CacheCNYPerMillion  string `json:"cache_cny_per_million"`
	OutputCNYPerMillion string `json:"output_cny_per_million"`
	PeakMultiplier      string `json:"peak_multiplier"`
	CalendarSHA256      string `json:"calendar_sha256"`
	CNYPerUSD           string `json:"cny_per_usd"`
	QuotaPerUSD         string `json:"quota_per_usd"`
	RetailExpressionSHA string `json:"retail_expression_sha256"`
	RoundingPolicy      string `json:"rounding_policy"`
}

func TextCostCalendarSHA256() string { return fmt.Sprintf("%x", sha256.Sum256(deepSeekCalendarJSON)) }

func textCostDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}

func ValidateTextCostPolicy(p *TextCostPolicy) error {
	if p == nil {
		return nil
	}
	if *p == (TextCostPolicy{SchemaVersion: 1, Policy: "disabled"}) {
		return nil
	}
	if p.SchemaVersion != 1 || p.Policy != "reviewed_official_flash" || p.ChannelID <= 0 ||
		!textCostDigest(p.ChannelConfigSHA256) || !textCostDigest(p.EvidenceSHA256) ||
		p.EffectiveFrom <= 0 || p.EffectiveUntil <= p.EffectiveFrom || p.EffectiveUntil > 253402300799 ||
		p.InputCNYPerMillion != "1" || p.CacheCNYPerMillion != "0.02" || p.OutputCNYPerMillion != "4" || p.PeakMultiplier != "2" ||
		p.CalendarSHA256 != TextCostCalendarSHA256() || p.CNYPerUSD != "7.3" || p.QuotaPerUSD != "500000" ||
		p.RetailExpressionSHA != ExprHashString(ReviewedFlashRetailExpression) || p.RoundingPolicy != "expression_only_strict_margin" {
		return errors.New("Invalid reviewed text cost policy")
	}
	return nil
}

// TextCostSnapshot never contains plaintext credentials or request messages.
// It is written only to the administrator log scope by the host.
type TextCostSnapshot struct {
	Policy           TextCostPolicy `json:"policy"`
	BillingTime      int64          `json:"billing_time"`
	ModelVersion     string         `json:"model_version"`
	Group            string         `json:"group"`
	Protocol         string         `json:"protocol"`
	Tier             string         `json:"tier"`
	InputRate        string         `json:"input_rate"`
	CacheRate        string         `json:"cache_rate"`
	OutputRate       string         `json:"output_rate"`
	CredentialSHA256 string         `json:"credential_sha256"`
	BodySHA256       string         `json:"body_sha256"`
}

func FreezeTextCostPolicy(p *TextCostPolicy, at int64) (*TextCostSnapshot, error) {
	if err := ValidateTextCostPolicy(p); err != nil || p == nil || p.Policy != "reviewed_official_flash" {
		return nil, errors.New("Text cost policy is unavailable")
	}
	if at < p.EffectiveFrom || at >= p.EffectiveUntil {
		return nil, errors.New("Text cost policy is outside its reviewed interval")
	}
	instant := time.Unix(at, 0)
	if _, known := deepSeekCalendar[instant.In(deepSeekBeijing).Format("2006")]; !known {
		return nil, errors.New("Text cost calendar is not reviewed")
	}
	s := &TextCostSnapshot{Policy: *p, BillingTime: at, Tier: "off_peak", InputRate: p.InputCNYPerMillion, CacheRate: p.CacheCNYPerMillion, OutputRate: p.OutputCNYPerMillion}
	if deepSeekPeak(instant) {
		s.Tier = "peak"
		s.InputRate = "2"
		s.CacheRate = "0.04"
		s.OutputRate = "8"
	}
	return s, nil
}

// ReviewedTextCostFloor uses independent aggregate OpenAI counts. An absent
// cache count is bounded by pricing every input token at the (higher) miss
// rate; the result is explicitly an upper bound, never an actual invoice.
func ReviewedTextCostFloor(s *TextCostSnapshot, prompt, completion int, cache *int) (int, string, error) {
	if s == nil || ValidateTextCostPolicy(&s.Policy) != nil || prompt < 0 || completion < 0 || prompt > common.MaxQuota || completion > common.MaxQuota {
		return 0, "", errors.New("Text cost usage is unavailable")
	}
	frozen, err := FreezeTextCostPolicy(&s.Policy, s.BillingTime)
	if err != nil || s.InputRate != frozen.InputRate || s.CacheRate != frozen.CacheRate || s.OutputRate != frozen.OutputRate || s.Tier != frozen.Tier {
		return 0, "", errors.New("Invalid frozen text cost tier")
	}
	cr := 0
	if cache != nil {
		cr = *cache
		if cr < 0 || cr > prompt {
			return 0, "", errors.New("Invalid text cache count")
		}
	}
	cost := new(big.Rat)
	for _, term := range []struct {
		n    int
		rate string
	}{{prompt - cr, s.InputRate}, {cr, s.CacheRate}, {completion, s.OutputRate}} {
		r, ok := new(big.Rat).SetString(term.rate)
		if !ok || r.Sign() < 0 {
			return 0, "", errors.New("Invalid frozen text cost")
		}
		cost.Add(cost, new(big.Rat).Mul(r, new(big.Rat).SetInt64(int64(term.n))))
	}
	cost.Quo(cost, big.NewRat(1000000, 1))
	if prompt == 0 && completion == 0 {
		return 0, cost.RatString(), nil
	}
	qpu, _ := new(big.Rat).SetString(s.Policy.QuotaPerUSD)
	fx, _ := new(big.Rat).SetString(s.Policy.CNYPerUSD)
	q := new(big.Rat).Quo(new(big.Rat).Mul(cost, qpu), fx)
	floor := new(big.Int).Quo(q.Num(), q.Denom())
	floor.Add(floor, big.NewInt(1))
	if !floor.IsInt64() || floor.Int64() > int64(common.MaxQuota) {
		return 0, "", errors.New("Text margin exceeds quota bound")
	}
	return int(floor.Int64()), cost.RatString(), nil
}

// Public paths must never serialize this private policy by embedding a whole
// administrator definition. The normal catalog projections select fields.
func TextCostRetailMatches(p *TextCostPolicy, expression string) bool {
	return p != nil && strings.TrimSpace(expression) == ReviewedFlashRetailExpression && ExprHashString(expression) == p.RetailExpressionSHA
}
