package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/modelpricebook"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

func TestConfiguredModelPricebookNativeQuoteUsesCurrentEvidenceAndExpression(t *testing.T) {
	db, _ := newAuditTestDatabase(t, "sqlite", "")
	useLogExportDatabases(t, db, db, common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.Option{}, &model.Model{}))
	previousRegistry, previousFX := jsplugin.DefaultRegistry, operation_setting.USDExchangeRate
	jsplugin.DefaultRegistry, operation_setting.USDExchangeRate = jsplugin.NewRegistry(), 7.3
	common.OptionMapRWMutex.RLock()
	previousOptions := common.OptionMap
	previousPublished, hadPublished := common.OptionMap[model.ModelConfigurationKey]
	common.OptionMapRWMutex.RUnlock()
	t.Cleanup(func() {
		jsplugin.DefaultRegistry, operation_setting.USDExchangeRate = previousRegistry, previousFX
		common.OptionMapRWMutex.Lock()
		if previousOptions == nil {
			common.OptionMap = nil
		} else if hadPublished {
			common.OptionMap[model.ModelConfigurationKey] = previousPublished
		} else {
			delete(common.OptionMap, model.ModelConfigurationKey)
		}
		common.OptionMapRWMutex.Unlock()
	})
	source, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{})
	require.NoError(t, err)
	contract, known := ycapi.LookupMediaContract("ycapi-gpt-image-2.6-flare")
	require.True(t, known)
	_, legacy := ycapi.Lookup(contract.ID)
	require.False(t, legacy, "the native-only card must not depend on the legacy catalog")
	const expression = `tier("native", u("vendor_credits") * 1.2 / 7.3)`
	params := map[string]any{"mode": "text-to-image", "resolution": "1K", "quality": "low", "aspect_ratio": "1:1", "count": float64(1), "output_format": "png"}
	facts := map[string]any{"vendor_credits": float64(2), "image_count": float64(1), "input_image_count": float64(0), "input_video_seconds": float64(0), "input_audio_seconds": float64(0), "generate_audio": false, "draft": false, "intent": "text", "spec": "media-v2", "mode": "text-to-image", "resolution": "1K", "quality": "low", "aspect_ratio": "1:1"}
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "image", Enabled: true, Routes: []model.ModelConfigurationRoute{{ChannelID: 19, Group: "default", UpstreamModel: contract.ID, Enabled: true}}, Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic-admin:only", Intents: []string{"text"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: service.MediaGenerationDigest(contract), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract", LegacyPolicy: "native_only"}}
	schema, _ := plugin.Meta.UsageForModels(contract.ID)
	def.MediaExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, LaneID: def.MediaExecution.LaneID, ContractSHA256: def.MediaExecution.ContractSHA256, QualificationSHA256: def.MediaExecution.QualificationSHA256, ExpressionSHA256: billingexpr.ExprHashString(expression), MetadataSHA256: service.MediaGenerationPriceExampleMetadataSHA(def, schema), CheckedAt: "2026-11-29", Rows: []model.ModelMediaPriceExample{{ID: "synthetic-only", Parameters: params, UsageFacts: facts, BillingUnit: "per_image", Quantity: 1, QuoteRequestSHA256: strings.Repeat("b", 64), QuoteResponseSHA256: strings.Repeat("c", 64)}}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	document := model.ModelConfigurationDocument{SchemaVersion: 1, Published: map[string]model.PublishedModelConfiguration{contract.ID: {Version: strings.Repeat("e", 64), Definition: def}}}
	base := "https://ycapi.token6688.com"
	require.NoError(t, db.Create(&model.Channel{Id: 19, Name: "Synthetic native inventory", Type: 1, Status: 1, Models: contract.ID + ",ycapi-never-declared", BaseURL: &base}).Error)
	require.NoError(t, db.Create(&[]model.Ability{{ChannelId: 19, Model: contract.ID, Group: "default", Enabled: true}, {ChannelId: 19, Model: "ycapi-never-declared", Group: "default", Enabled: true}}).Error)
	for key, value := range map[string]string{"billing_setting.billing_mode": `{"` + contract.ID + `":"tiered_expr"}`, "billing_setting.billing_expr": `{"` + contract.ID + `":` + fmt.Sprintf("%q", expression) + `}`} {
		require.NoError(t, db.Create(&model.Option{Key: key, Value: value}).Error)
	}
	read := func() configuredPricebookRow {
		raw, err := common.Marshal(document)
		require.NoError(t, err)
		common.OptionMapRWMutex.Lock()
		if common.OptionMap == nil {
			common.OptionMap = map[string]string{}
		}
		common.OptionMap[model.ModelConfigurationKey] = string(raw)
		common.OptionMapRWMutex.Unlock()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/model-pricebook", nil)
		GetConfiguredModelPricebook(c)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var response struct {
			Data struct {
				Rows []configuredPricebookRow `json:"rows"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		var selected *configuredPricebookRow
		for i := range response.Data.Rows {
			row := &response.Data.Rows[i]
			if row.ModelName == "ycapi-never-declared" {
				assert.Equal(t, "excluded", row.State)
			}
			if row.ModelName == contract.ID && row.ChannelID == 19 {
				selected = row
			}
		}
		require.NotNil(t, selected)
		return *selected
	}
	row := read()
	assert.Equal(t, "enabled", row.State)
	assert.Nil(t, row.Pricing, "zero-valued default usage must not masquerade as the native price")
	assert.Nil(t, row.ApprovedQuote, "credits without conversion evidence cannot be advertised as CNY")
	def.MediaExecution.PriceExamples.CostConversion = &model.ModelMediaPriceCostConversion{
		SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", CNYPerUSD: "7.3", BalanceEvidenceSHA256: strings.Repeat("e", 64),
	}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	row = read()
	require.Nil(t, row.Pricing)
	require.NotNil(t, row.ApprovedQuote)
	assert.Equal(t, "frozen_credit_to_cny", row.ApprovedQuote.Basis)
	assert.Equal(t, "CNY", row.ApprovedQuote.Currency)
	require.Len(t, row.ApprovedQuote.Prices, 1)
	price := row.ApprovedQuote.Prices[0]
	assert.InDelta(t, 2*7.3/7.2, price.ProcurementCNY, 1e-12)
	assert.Equal(t, "CNY / image", price.Unit)
	assert.Equal(t, "output", price.Direction)
	assert.Equal(t, params, price.Params)
	snap := &billingexpr.BillingSnapshot{ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 1, QuotaPerUnit: common.QuotaPerUnit, TaskUsageBilling: true, BillingTime: time.Now().Unix()}
	result, err := billingexpr.ComputeTieredQuotaWithRequest(snap, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
	require.NoError(t, err)
	require.NotNil(t, price.RetailCNY)
	// This positive affine tariff has zero intercept. Its frozen, positive
	// vendor-credit quote includes exactly one quota for the rounding margin.
	assert.InDelta(t, float64(result.ActualQuotaAfterGroup+1)/common.QuotaPerUnit*7.3, *price.RetailCNY, 1e-12)
	assert.Greater(t, *price.RetailCNY, price.ProcurementCNY)
	assert.Contains(t, row.ApprovedQuote.Source, "免费整单报价及冻结换算")
	assert.Contains(t, row.ApprovedQuote.Source, "旧接口原价保留")
	def.MediaExecution.PriceExamples.ExpressionSHA256 = strings.Repeat("d", 64)
	row = read()
	assert.Equal(t, "enabled", row.State)
	assert.Nil(t, row.ApprovedQuote, "stale evidence is hidden rather than priced as zero")
	assert.Nil(t, row.Pricing)
	def.MediaExecution.PriceExamples.ExpressionSHA256 = billingexpr.ExprHashString(expression)
	require.NoError(t, db.Model(&model.Option{}).Where("key = ?", "billing_setting.billing_mode").Update("value", `{"`+contract.ID+`":"ratio"}`).Error)
	row = read()
	assert.Nil(t, row.ApprovedQuote, "an inactive expression is not an approved current price")
	assert.Nil(t, row.Pricing)
	delete(document.Published, contract.ID)
	row = read()
	assert.Equal(t, "not_configured", row.State, "an unpublished native-only card is not an enabled model")
	assert.Nil(t, row.ApprovedQuote)
	assert.Nil(t, row.Pricing)
}

func TestOfficialReferenceMediaInheritanceMatchesNativeSpecifications(t *testing.T) {
	for _, tc := range []struct{ name, kind string }{{"ycapi-gemini-3-pro-image", "image"}, {"ycapi-minimax-h3", "video"}} {
		t.Run(tc.name, func(t *testing.T) {
			inherited := model.BuiltinModelOfficialReferenceRows(tc.name)
			require.NotEmpty(t, inherited)
			matches := 0
			for _, spec := range unifiedRetailSpecifications(ycapi.LegacyClientParameters(tc.name)) {
				retail := []map[string]any{{"params": spec, "unit": "CNY / " + map[string]string{"image": "image", "video": "second"}[tc.kind], "retail_cny": "1"}}
				projected := applyOfficialPriceReferences(tc.name, tc.kind, nil, retail)
				if _, exists := projected[0]["official_reference"]; !exists {
					continue
				}
				matches++
				// A retail edit preserves the dated reference for this exact spec.
				retail[0]["retail_cny"] = "2"
				changed := applyOfficialPriceReferences(tc.name, tc.kind, nil, retail)
				assert.Equal(t, projected[0]["official_reference"], changed[0]["official_reference"])
				assert.Equal(t, "2", changed[0]["retail_cny"])
				withdrawn := applyOfficialPriceReferences(tc.name, tc.kind, &model.ModelOfficialReferenceConfiguration{Mode: "disabled"}, changed)
				assert.NotContains(t, withdrawn[0], "official_reference")
				assert.Contains(t, changed[0], "official_reference", "projection does not mutate cached input rows")
				bad := map[string]any{}
				for key, value := range spec {
					bad[key] = value
				}
				bad["resolution"] = "unreviewed-specification"
				retail[0]["params"] = bad
				assert.NotContains(t, applyOfficialPriceReferences(tc.name, tc.kind, nil, retail)[0], "official_reference")
			}
			require.Positive(t, matches, "at least one actual native specification must inherit its reviewed reference")
		})
	}
}

func TestOfficialReferenceLinearTextTariffsRejectContextAndFixedGuesses(t *testing.T) {
	input, output, ok := linearTextTariff(`tier("base", p * 1.25 + c * 5 + cr * 0.1)`)
	require.True(t, ok)
	assert.Equal(t, "1.25", input.String())
	assert.Equal(t, "5", output.String())
	for _, expression := range []string{`p * c`, `len > 1000 ? tier("long", p*2+c*4) : tier("base", p+c)`, `tier("base", fixed(0.1))`, `p + c + 1`, `p * (1 / c)`, `p * header("x-price")`} {
		_, _, ok := linearTextTariff(expression)
		assert.False(t, ok, expression)
	}
}

func TestConfiguredModelPricebookDatabase(t *testing.T) {
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	if previousOptions == nil {
		t.Cleanup(func() {
			common.OptionMapRWMutex.Lock()
			common.OptionMap = nil
			common.OptionMapRWMutex.Unlock()
		})
	}
	kind := os.Getenv("TEST_MODEL_PROFIT_DIALECT")
	if kind == "" {
		kind = "sqlite"
	}
	db, _ := newAuditTestDatabase(t, kind, os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN"))
	typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
	useLogExportDatabases(t, db, db, typ, typ)
	require.NoError(t, i18n.Init())
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.Option{}, &model.Model{}, &model.Vendor{}, &model.User{}, &model.UserSession{}))
	model.InvalidatePricingCache()
	t.Cleanup(model.InvalidatePricingCache)
	base := "https://private-user:secret-url-password@metaso.cn/api/minimax?api_key=secret-query"
	channels := []model.Channel{
		{Id: 16, Name: "Metaso H3", Type: 35, Status: 1, Models: "MiniMax-H3,MiniMax-H3", Key: "secret-channel-key", BaseURL: &base},
		{Id: 17, Name: "Disabled old channel", Type: 1, Status: 2, Models: "retired-old-model", Key: "secret-old-key"},
		{Id: 18, Name: "New YCAPI channel", Type: 1, Status: 1, Models: "ycapi-minimax-h3,ycapi-removed-model", Key: "secret-new-key"},
	}
	require.NoError(t, db.Create(&channels).Error)
	require.NoError(t, db.Create(&[]model.Model{{ModelName: "registry-only-model", Status: 1}, {ModelName: "disabled-metadata-model", Status: 2}}).Error)
	require.NoError(t, db.Create(&[]model.Ability{{ChannelId: 16, Model: "MiniMax-H3", Group: "default", Enabled: true}, {ChannelId: 16, Model: "MiniMax-H3", Group: "product", Enabled: true}, {ChannelId: 17, Model: "retired-old-model", Group: "default", Enabled: false}}).Error)
	price := 0.0897396
	expired := time.Now().Unix() - 100
	future := time.Now().Unix() + 86400
	_, err := model.SaveModelProfitCostRules(context.Background(), model.ModelProfitCostRules{SchemaVersion: 1, Rules: []model.ModelProfitCostRule{
		{ChannelID: 16, ModelName: "MiniMax-H3", EffectiveFrom: 1, Kind: "second", UnitCostCNY: &price, Source: "public reference estimate, not an account invoice"},
		{ChannelID: 16, ModelName: "MiniMax-H3", EffectiveFrom: 2, EffectiveUntil: &expired, Kind: "second", UnitCostCNY: &price, Source: "expired"},
		{ChannelID: 16, ModelName: "MiniMax-H3", EffectiveFrom: future, Kind: "second", UnitCostCNY: &price, Source: "future"},
	}})
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.Option{Key: "ModelRatio", Value: `{"retired-old-model":1}`}).Error)
	var beforeChannels []model.Channel
	require.NoError(t, db.Order("id").Find(&beforeChannels).Error)
	var before []model.Option
	require.NoError(t, db.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&before).Error)
	users := []model.User{{Username: "pb-user", AffCode: "pb-user", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1}, {Username: "pb-admin", AffCode: "pb-admin", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, AuthVersion: 1}, {Username: "pb-root", AffCode: "pb-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1}}
	require.NoError(t, db.Create(&users).Error)
	router := gin.New()
	router.GET("/api/model-pricebook", middleware.RootAuth(), GetConfiguredModelPricebook)
	assert.Equal(t, http.StatusUnauthorized, accessTokenRequest(router, http.MethodGet, "/api/model-pricebook", "", "", "").Code)
	for _, user := range users {
		_, jwt := createAccessTokenTestSession(t, user.Id, "pricebook-session-"+user.Username)
		response := accessTokenRequest(router, http.MethodGet, "/api/model-pricebook", jwt, "", "")
		if user.Role < common.RoleRootUser {
			assert.Equal(t, http.StatusForbidden, response.Code)
			continue
		}
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		assert.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
		var envelope struct {
			Success bool `json:"success"`
			Data    struct {
				Rows []configuredPricebookRow `json:"rows"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &envelope))
		require.True(t, envelope.Success)
		assert.Contains(t, response.Body.String(), "registry-only-model")
		assert.Contains(t, response.Body.String(), "ycapi-minimax-h3")
		quotes, err := modelpricebook.Snapshot()
		require.NoError(t, err)
		candidates, err := codebloom.Models()
		require.NoError(t, err)
		// The inventory includes all approved quotes plus the four fixture
		// identities without a quote: retired, excluded, and two metadata rows.
		require.Len(t, envelope.Data.Rows, len(quotes)+4)
		row := envelope.Data.Rows[0]
		assert.Equal(t, "MiniMax-H3", row.ModelName)
		assert.Equal(t, "metaso.cn", row.UpstreamHost)
		assert.Equal(t, []string{"default", "product"}, row.EnabledGroups)
		require.NotNil(t, row.CostRule)
		assert.Equal(t, "public reference estimate, not an account invoice", row.CostRule.Source)
		assert.Equal(t, price, *row.CostRule.UnitCostCNY)
		assert.Nil(t, envelope.Data.Rows[1].CostRule)
		assert.Empty(t, envelope.Data.Rows[1].EnabledGroups)
		assert.Equal(t, "enabled", row.State)
		require.NotNil(t, row.ApprovedQuote)
		assert.Equal(t, "public_reference_estimate", row.ApprovedQuote.Basis)
		assert.Equal(t, 0.0897396, row.ApprovedQuote.Prices[0].ProcurementCNY)
		assert.Len(t, row.ApprovedQuote.Prices, 16)
		assert.Equal(t, 0.1794792, row.ApprovedQuote.Prices[2].ProcurementCNY)
		require.NotNil(t, row.ApprovedQuote.Prices[2].RetailCNY)
		assert.Equal(t, 0.60000014, *row.ApprovedQuote.Prices[2].RetailCNY)
		assert.Equal(t, "disabled", envelope.Data.Rows[1].State)
		require.NotNil(t, envelope.Data.Rows[1].Pricing)
		assert.Equal(t, 1.0, envelope.Data.Rows[1].Pricing.ModelRatio)
		approved := 0
		codebloomCandidates := 0
		for _, entry := range envelope.Data.Rows {
			if entry.ApprovedQuote != nil {
				approved++
			}
			if entry.ChannelID == 0 && entry.Origin == "candidate" {
				assert.Equal(t, "not_configured", entry.State)
			}
			if entry.ModelName == "ycapi-removed-model" {
				assert.Equal(t, "excluded", entry.State)
			}
			if candidate, ok := codebloom.Lookup(entry.ModelName); ok {
				codebloomCandidates++
				assert.Equal(t, "not_configured", entry.State)
				assert.Equal(t, "codebloom.club", entry.UpstreamHost)
				assert.Nil(t, entry.Pricing, "unapproved retail must not use runtime fallback prices")
				assert.Nil(t, entry.CostRule, "account-credit quote is not an active cash-cost rule")
				require.NotNil(t, entry.ApprovedQuote)
				assert.Equal(t, "qq-"+candidate.UpstreamID, entry.ApprovedQuote.Name)
				assert.Equal(t, "account_credit_snapshot", entry.ApprovedQuote.Basis)
				assert.Equal(t, "CNY_ACCOUNT_CREDIT", entry.ApprovedQuote.Currency)
				require.NotEmpty(t, entry.ApprovedQuote.Prices)
				if entry.ModelName == "ys-gpt-image-2.5" {
					require.Len(t, entry.ApprovedQuote.Prices, 1)
					assert.Equal(t, 0.075, entry.ApprovedQuote.Prices[0].ProcurementCNY)
					require.NotNil(t, entry.ApprovedQuote.Prices[0].RetailCNY)
					assert.Equal(t, 0.175, *entry.ApprovedQuote.Prices[0].RetailCNY)
				}
				for _, price := range entry.ApprovedQuote.Prices {
					require.NotNil(t, price.RetailCNY, "the approved markup must cover every cost tier")
					assert.Greater(t, *price.RetailCNY, price.ProcurementCNY)
				}
			}
		}
		assert.Equal(t, len(candidates), codebloomCandidates, "include every reviewed CodeBloom identity")
		assert.Equal(t, len(quotes), approved)
		for _, secret := range []string{"secret-channel-key", "secret-url-password", "secret-query", "secret-old-key", "secret-new-key"} {
			assert.NotContains(t, response.Body.String(), secret)
		}
	}
	var after []model.Option
	require.NoError(t, db.Order(clause.OrderByColumn{Column: clause.Column{Name: "key"}}).Find(&after).Error)
	assert.Equal(t, before, after, "reading prices must not change options or cost history")
	var afterChannels []model.Channel
	require.NoError(t, db.Order("id").Find(&afterChannels).Error)
	assert.Equal(t, beforeChannels, afterChannels, "reading prices must not change channel state or credentials")
}
