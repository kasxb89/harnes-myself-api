package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/plugins"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Zero padding is generated in bounded chunks; even the maximum supported
// original is never represented by a whole-file byte slice in this test.
type mediaV2UploadPaddingReader struct{}

func previousNativeMediaContract(t *testing.T, name string) ycapi.MediaContract {
	t.Helper()
	contracts, err := ycapi.PreviousMediaContracts()
	require.NoError(t, err)
	for _, contract := range contracts {
		if contract.ID == name || contract.NativeID == name {
			return contract
		}
	}
	t.Fatalf("the released DF contract is absent: %s", name)
	return ycapi.MediaContract{}
}

func TestMediaGenerationV2NativeOnlyBlocksStaticLegacyPOSTBeforeFees(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("ycapi-seedance-2-0-promo")
	require.True(t, ok)
	legacyModel, legacy := ycapi.Lookup(contract.ID)
	require.True(t, legacy, "reproduce the actual static-legacy versus original-public intersection gap")
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract})
	current, err := model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	definition := current.Entries[0].Definition
	definition.MediaExecution.LegacyPolicy = "native_only"
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("native-whole-order", u("vendor_credits") * 1.2 / 7.3)`}
	require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, definition))
	current, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{contract.ID}, ""))
	var outbound atomic.Int64
	client, oldTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("legacy native-only request must be unsent")
	})
	t.Cleanup(func() { client.Transport = oldTransport })
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	require.NotEmpty(t, legacyModel.Offers)
	offer := legacyModel.Offers[0].Params
	legacyBody, err := common.Marshal(map[string]any{"model": contract.ID, "prompt": "Synthetic forbidden legacy request", "seconds": offer["duration"], "quality": offer["quality"], "resolution": offer["resolution"], "aspect_ratio": offer["aspect_ratio"]})
	require.NoError(t, err)
	for _, route := range []string{"/v1/videos"} {
		response := f.request(t, http.MethodPost, route, string(legacyBody), "h3routermember")
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), "native_tool_required")
		assert.Empty(t, response.Header().Get("X-New-Api-Task-Id"))
	}
	assert.Zero(t, outbound.Load(), "no supplier quote, upload or invoke escaped")
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var rows int64
		require.NoError(t, f.db.Model(table).Count(&rows).Error)
		assert.Zero(t, rows, "no task, wallet funding, event or consume row created by a rejected legacy POST")
	}
	var consumeRows int64
	require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&consumeRows).Error)
	assert.Zero(t, consumeRows)
	catalog := f.request(t, http.MethodGet, "/v1/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, catalog.Code)
	assert.NotContains(t, catalog.Body.String(), contract.ID)
}

func (mediaV2UploadPaddingReader) Read(p []byte) (int, error) {
	if len(p) > 1<<20 {
		return 0, fmt.Errorf("upload source requires bounded reads")
	}
	clear(p)
	return len(p), nil
}

// One new synthetic native operation exercises the same persisted configuration,
// quote, task and financial records on every explicitly disposable SQL dialect.
func TestMediaGenerationV2NewExecutionFinancialDBRoundTrip(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	// The shared fixture omits main.go global middleware. Use the normal request
	// ID middleware before this case registers its in-process full router.
	f.engine = gin.New()
	f.engine.Use(middleware.RequestId())
	SetRouter(f.engine, WebAssets{})
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", strconv.Itoa(50<<20))
	originalFX := operation_setting.USDExchangeRate
	operation_setting.USDExchangeRate = 7.3
	t.Cleanup(func() { operation_setting.USDExchangeRate = originalFX })
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	// This historical financial fixture keeps its released contract and producer.
	// The new parameter rollout has its own current-controller qualification.
	contract := previousNativeMediaContract(t, "ycapi-wan-3-0")
	base, lane := "https://ycapi.token6688.com", contract.NativeID+"@synthetic-db:head"
	channel := model.Channel{Id: 981, Type: constant.ChannelTypeTaskPlugin, Key: "synthetic-db-provider-only", Name: "New 06fc synthetic DB qualification", Models: contract.ID, Group: "default", Status: common.ChannelStatusEnabled, BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	channel.SetOtherSettings(kitdto.ChannelOtherSettings{DisableTaskPollingSleep: true})
	require.NoError(t, channel.Insert())
	model.InitChannelCache()
	snapshot, err := model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	definition := snapshot.Entries[0].Definition
	definition.Kind, definition.Enabled, definition.Source = "video", true, "new06fc synthetic SQL qualification only; not supplier price evidence"
	definition.Parameters = nil
	definition.Routes = []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: contract.ID, Enabled: true}}
	expression := `u("spec") == "media-v2" && u("input_image_count") == 0 && u("input_video_seconds") == 0 && u("input_audio_seconds") == 0 ? tier("official480", u("total_output_seconds") * 0.3 / 7.3) : tier("quoted", u("vendor_credits") * 1.2 / 7.3)`
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}
	execution := &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: lane, LanePolicy: "reviewed_model_scheduler", LegacyPolicy: "native_only", Intents: []string{"text"}, ParameterPolicy: "reviewed_contract", QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: service.MediaGenerationDigest(contract), CheckedAt: "2026-11-29"}
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"duration":{"type":"string","enum":["5"]}}}`, &execution.GoNativeParameters))
	execution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "reviewed_native_whole_order", MaxCount: 2, Meter: "output_count", Modes: []string{"text-to-video"}, AdmissionUnit: "native_operation", DurationBasis: "unmetered", OutputContract: "ordered_unique_media_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(expression), LaneID: lane, ContractSHA256: execution.ContractSHA256, QualificationSHA256: execution.QualificationSHA256, EvidenceSHA256: strings.Repeat("b", 64), CheckedAt: execution.CheckedAt}
	execution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "reviewed_official_rate", ExpressionSHA256: billingexpr.ExprHashString(expression), LaneID: lane, ContractSHA256: execution.ContractSHA256, QualificationSHA256: execution.QualificationSHA256, EvidenceSHA256: strings.Repeat("c", 64), CheckedAt: execution.CheckedAt, RateRules: []model.ModelMediaOfficialRateRule{{OfficialModel: contract.NativeID, OfficialSKU: "wan3.0-video", OfficialRegion: "cn-beijing", Currency: "CNY", SourceURL: "https://help.aliyun.com/zh/model-studio/wan3-0-video", Resolution: "480p", CNYPerSecond: "0.3", Meter: "total_output_seconds", AssetPolicy: "none"}}}
	definition.MediaExecution = execution
	params := map[string]any{"mode": "text-to-video", "duration": "5", "count": float64(2), "resolution": "480p", "aspect_ratio": "16:9"}
	usage := map[string]any{"spec": "media-v2", "intent": "text", "mode": "text-to-video", "seconds": float64(5), "total_output_seconds": float64(10), "output_count": float64(2), "vendor_credits": float64(20), "resolution": "480p", "input_image_count": float64(0), "input_video_seconds": float64(0), "input_audio_seconds": float64(0)}
	schema, _ := plugin.Meta.UsageForModels(contract.ID)
	execution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, LaneID: lane, ContractSHA256: execution.ContractSHA256, QualificationSHA256: execution.QualificationSHA256, ExpressionSHA256: billingexpr.ExprHashString(expression), MetadataSHA256: service.MediaGenerationPriceExampleMetadataSHA(definition, schema), CheckedAt: execution.CheckedAt, Rows: []model.ModelMediaPriceExample{{ID: "synthetic-sql-only", Parameters: params, BillingUnit: "per_second", Quantity: 10, UsageFacts: usage, QuoteRequestSHA256: strings.Repeat("d", 64), QuoteResponseSHA256: strings.Repeat("e", 64)}}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(definition))
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{contract.ID}, ""))
	var option model.Option
	require.NoError(t, f.db.Session(&gorm.Session{NewDB: true}).Where(&model.Option{Key: model.ModelConfigurationKey}).Take(&option).Error)
	var reopened model.ModelConfigurationDocument
	require.NoError(t, common.UnmarshalJsonStr(option.Value, &reopened))
	require.Equal(t, service.MediaGenerationDigest(execution), service.MediaGenerationDigest(reopened.Published[contract.ID].Definition.MediaExecution), "actual SQL JSON reread preserves all new private fields")
	// Old nested saves omit new optional fields, while explicit clears and
	// downgrades remain distinguishable after a normal persisted draft read.
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	older := snapshot.Entries[0].Definition
	partial := *older.MediaExecution
	partial.ParameterPolicy, partial.LanePolicy, partial.LegacyPolicy = "", "", ""
	partial.GoNativeParameters, partial.PriceExamples, partial.RetailPolicy, partial.BatchPolicy = nil, nil, nil, nil
	older.MediaExecution = &partial
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, older))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.Equal(t, service.MediaGenerationDigest(execution), service.MediaGenerationDigest(snapshot.Entries[0].Draft.Definition.MediaExecution))
	cleared := snapshot.Entries[0].Draft.Definition
	clearExecution := *cleared.MediaExecution
	clearExecution.GoNativeParameters = map[string]any{}
	clearExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, Rows: []model.ModelMediaPriceExample{}}
	cleared.MediaExecution = &clearExecution
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, cleared))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.Empty(t, snapshot.Entries[0].Draft.Definition.MediaExecution.GoNativeParameters)
	require.Empty(t, snapshot.Entries[0].Draft.Definition.MediaExecution.PriceExamples.Rows)
	downgrade := snapshot.Entries[0].Draft.Definition
	downgradeExecution := *downgrade.MediaExecution
	downgradeExecution.ParameterPolicy, downgradeExecution.LanePolicy = "legacy_fixed_specifications", "fixed_lane"
	downgradeExecution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "disabled"}
	downgradeExecution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "disabled"}
	downgrade.MediaExecution = &downgradeExecution
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, downgrade))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.Equal(t, "legacy_fixed_specifications", snapshot.Entries[0].Draft.Definition.MediaExecution.ParameterPolicy)
	require.Equal(t, "fixed_lane", snapshot.Entries[0].Draft.Definition.MediaExecution.LanePolicy)
	// End the artificial narrowing with the explicit clear that was tested
	// above. The later real candidate's omitted controls must inherit this
	// normal cleared state, not the synthetic duration-only demonstration.
	restored := definition
	restoredExecution := *execution
	restoredExecution.GoNativeParameters = map[string]any{}
	restoredExample := *execution.PriceExamples
	restored.MediaExecution = &restoredExecution
	restoredExample.MetadataSHA256 = service.MediaGenerationPriceExampleMetadataSHA(restored, schema)
	restoredExecution.PriceExamples = &restoredExample
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, restored))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{contract.ID}, ""))
	model.RefreshPricing()
	var estimates, dryRuns, balances, invokes, polls atomic.Int64
	var unknownRate atomic.Bool
	client, originalTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	t.Cleanup(func() { client.Transport = originalTransport })
	providerID := "new-db-" + uuid.NewString()
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "ycapi.token6688.com", r.URL.Host, "all supplier requests are synthetic/intercepted")
		body := map[string]any{}
		switch r.URL.Path {
		case "/v1/pricing-estimate":
			estimates.Add(1)
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			body = map[string]any{"model": contract.NativeID, "modality": "video", "effective_total_rmb": float64(20), "required_freeze_rmb": float64(20), "billing_mode": "fixed_amount", "price_basis": map[string]any{"output_duration_sec": "5"}, "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": lane, "is_delivery_head": true}}}
			if pinned, exists := request["pinned_lane_id"]; exists {
				require.Equal(t, lane, pinned)
			} else {
				body["effective_total_rmb"], body["required_freeze_rmb"] = float64(100), float64(100)
				body["channels"] = []any{map[string]any{"lane": lane, "is_delivery_head": true}, map[string]any{"lane": contract.NativeID + "@synthetic-db:unused", "is_delivery_head": false}}
			}
		case "/api/v1/model-runtime/dry-run":
			dryRuns.Add(1)
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			require.Equal(t, lane, request["lane_id"])
			body = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": lane, "modality": "video", "wire": map[string]any{"channel_id": lane, "method": "POST", "body": request["params"]}}
		case "/v1/skills/balance":
			balances.Add(1)
			body = map[string]any{"credits": map[string]any{"unit": "CREDIT", "per_usd": 7.2}}
			if unknownRate.Load() {
				body = map[string]any{"credits": map[string]any{"unit": "CREDIT"}}
			}
		case "/api/v1/model-runtime/invoke":
			invokes.Add(1)
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			require.Equal(t, lane, request["lane_id"])
			body = map[string]any{"task_id": providerID, "status": "pending", "is_final": false, "model": map[string]any{"public_model": contract.UpstreamPublicID}}
		case "/v1/tasks/" + providerID:
			poll := polls.Add(1)
			outputs := []any{map[string]any{"url": "https://cdn.synthetic.invalid/a.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "A", "output_index": 0}}
			if poll > 1 {
				outputs = append(outputs, map[string]any{"url": "https://cdn.synthetic.invalid/b.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "B", "output_index": 1})
			}
			body = map[string]any{"task_id": providerID, "status": "completed", "is_final": true, "actual_cost_micro_usd": 1000000, "model": map[string]any{"public_model": contract.UpstreamPublicID}, "data": outputs}
		default:
			return nil, fmt.Errorf("new SQL fixture denies unexpected outbound %s", r.URL.Path)
		}
		raw, e := common.Marshal(body)
		require.NoError(t, e)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})
	requestHTTP := func(method, path string, value any) *httptest.ResponseRecorder {
		var raw []byte
		if value != nil {
			var e error
			raw, e = common.Marshal(value)
			require.NoError(t, e)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer sk-h3routermember")
		r.Header.Set(service.MediaGenerationBatchClientVersionHeader, "2")
		r.Header.Set("X-Yunshu-Media-Pricing-Version", "2")
		w := httptest.NewRecorder()
		f.engine.ServeHTTP(w, r)
		return w
	}
	assertNoAdmission := func() {
		t.Helper()
		var taskCount, fundingCount int64
		require.NoError(t, f.db.Model(&model.Task{}).Where("user_id = ?", 792).Count(&taskCount).Error)
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 792).Count(&fundingCount).Error)
		require.Zero(t, taskCount)
		require.Zero(t, fundingCount)
		require.Zero(t, invokes.Load())
	}
	decodeError := func(w *httptest.ResponseRecorder, status int, code string) map[string]any {
		t.Helper()
		require.Equal(t, status, w.Code, w.Body.String())
		var body map[string]any
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, false, body["success"])
		require.Equal(t, code, body["error"].(map[string]any)["code"])
		require.NotEmpty(t, body["request_id"])
		for _, field := range []string{"retryable", "task_accepted", "upstream_called", "rejected_before_billing"} {
			require.NotContains(t, body, field)
		}
		return body
	}
	records, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	operation := uuid.NewString()
	parameters := maps.Clone(params)
	parameters["prompt"] = "New06fc synthetic SQL strict-margin roundtrip only"
	request := service.MediaGenerationRequest{ClientOperationID: operation, Model: contract.ID, ModelVersion: model.ModelExecutionConfigurationVersion(contract.ID, records[contract.ID]), Intent: ycapi.MediaIntentText, Parameters: parameters, Assets: map[string][]string{}}
	walletInitial, tokenInitial := mediaGenerationMemberBalance(t, f)
	unknownRequest := request
	unknownRequest.ClientOperationID, unknownRequest.Parameters = uuid.NewString(), maps.Clone(parameters)
	unknownRequest.Parameters["prompt"] = "New06fc synthetic unknown supplier conversion only"
	unknownRate.Store(true)
	unknownResponse := requestHTTP(http.MethodPost, "/v1/media-v2/quotes", unknownRequest)
	unknownBody := decodeError(unknownResponse, 422, "price_policy_unavailable")
	require.Equal(t, "当前模型价格暂不可用，请联系管理员。", unknownBody["error"].(map[string]any)["message"])
	assertNoAdmission()
	unknownCounters := map[string]any{"supplier_estimates": estimates.Load(), "supplier_dry_runs": dryRuns.Load(), "supplier_balance_reads": balances.Load(), "supplier_invokes": invokes.Load(), "task_rows": 0, "funding_requests": 0}
	walletUnchanged, tokenUnchanged := mediaGenerationMemberBalance(t, f)
	require.Equal(t, walletInitial, walletUnchanged)
	require.Equal(t, tokenInitial, tokenUnchanged)
	unknownRate.Store(false)
	quoteResponse := requestHTTP(http.MethodPost, "/v1/media-v2/quotes", request)
	require.Equal(t, 200, quoteResponse.Code, quoteResponse.Body.String())
	var quoteEnvelope struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(quoteResponse.Body.Bytes(), &quoteEnvelope))
	var quote model.MediaGenerationQuote
	require.NoError(t, f.db.Session(&gorm.Session{NewDB: true}).Where("quote_id = ?", quoteEnvelope.Data.QuoteID).Take(&quote).Error)
	var frozen service.MediaGenerationFrozen
	require.NoError(t, common.UnmarshalJsonStr(string(quote.UsageFactsJSON), &frozen))
	require.NotNil(t, frozen.VendorCost)
	require.NotNil(t, frozen.StrictMargin)
	require.Equal(t, "cost_plus20_margin", frozen.StrictMargin.Policy, "old official loss permission is replaced before any funding")
	require.Equal(t, "7.3", frozen.StrictMargin.CNYPerUSD)
	require.EqualValues(t, 1666668, quote.ReserveQuota)
	require.Equal(t, "24.3333528", quote.RetailCNY, "approved price includes exact rounded reserve and disclosed positive quota term")
	require.Equal(t, quote.RetailCNY, quoteEnvelope.Data.RetailCNY)
	require.Equal(t, "20", frozen.VendorCost.MaximumCredits, "discovery100 cannot replace exact head20")
	require.Equal(t, "7.2", frozen.VendorCost.PerUSD, "supplier conversion remains independent of platform7.3 FX")
	require.Equal(t, lane, quote.SupplierLane)
	require.EqualValues(t, 10, frozen.Facts["total_output_seconds"])
	require.EqualValues(t, 2, frozen.Batch.RequestedOutputCount)
	originalFrozenJSON := quote.UsageFactsJSON
	// Simulate an unaccepted pre-policy quote in this owned DB only. Both cache
	// reuse and task admission must reject without free calls, funding or sends.
	cachedRequest := request
	cachedRequest.ClientOperationID, cachedRequest.Parameters = uuid.NewString(), maps.Clone(parameters)
	cachedRequest.Parameters["prompt"] = "New06fc synthetic cached old policy only"
	cachedResponse := requestHTTP(http.MethodPost, "/v1/media-v2/quotes", cachedRequest)
	require.Equal(t, 200, cachedResponse.Code, cachedResponse.Body.String())
	var cachedEnvelope struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(cachedResponse.Body.Bytes(), &cachedEnvelope))
	var cached model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", cachedEnvelope.Data.QuoteID).Take(&cached).Error)
	var oldFrozen service.MediaGenerationFrozen
	require.NoError(t, common.UnmarshalJsonStr(string(cached.UsageFactsJSON), &oldFrozen))
	oldFrozen.StrictMargin = nil
	oldJSON, err := common.Marshal(oldFrozen)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("quote_id = ?", cached.QuoteID).Update("usage_facts_json", string(oldJSON)).Error)
	beforeRejectEstimates, beforeRejectDryRuns, beforeRejectBalances := estimates.Load(), dryRuns.Load(), balances.Load()
	cachedQuoteResponse := requestHTTP(http.MethodPost, "/v1/media-v2/quotes", cachedRequest)
	decodeError(cachedQuoteResponse, 409, "quote_changed")
	cachedSubmit := map[string]any{"quote_id": cached.QuoteID, "client_operation_id": cachedRequest.ClientOperationID, "request_sha256": cached.RequestSHA256}
	cachedTaskResponse := requestHTTP(http.MethodPost, "/v1/media-v2/tasks", cachedSubmit)
	decodeError(cachedTaskResponse, 409, "quote_changed")
	require.Equal(t, beforeRejectEstimates, estimates.Load())
	require.Equal(t, beforeRejectDryRuns, dryRuns.Load())
	require.Equal(t, beforeRejectBalances, balances.Load())
	assertNoAdmission()
	cachedCounters := map[string]any{"supplier_estimates": estimates.Load(), "supplier_dry_runs": dryRuns.Load(), "supplier_balance_reads": balances.Load(), "supplier_invokes": invokes.Load(), "task_rows": 0, "funding_requests": 0}
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	require.Equal(t, walletInitial, walletBefore)
	require.Equal(t, tokenInitial, tokenBefore)
	submit := map[string]any{"quote_id": quote.QuoteID, "client_operation_id": operation, "request_sha256": quote.RequestSHA256}
	accepted := requestHTTP(http.MethodPost, "/v1/media-v2/tasks", submit)
	require.Equal(t, 200, accepted.Code, accepted.Body.String())
	var acceptedEnvelope map[string]any
	require.NoError(t, common.Unmarshal(accepted.Body.Bytes(), &acceptedEnvelope))
	taskID := acceptedEnvelope["data"].(map[string]any)["task"].(map[string]any)["id"].(string)
	reserved := f.task(t, taskID)
	require.EqualValues(t, quote.ReserveQuota, reserved.Quota)
	require.NotNil(t, reserved.PrivateData.BillingContext)
	require.NotNil(t, reserved.PrivateData.BillingContext.TieredSnapshot)
	require.Equal(t, frozen.StrictMargin.Expression, reserved.PrivateData.BillingContext.TieredSnapshot.ExprString)
	service.RunTaskPollingOnce(t.Context(), nil)
	partialReceipt := f.task(t, taskID)
	require.EqualValues(t, model.TaskStatusInProgress, partialReceipt.Status, "current plugin retains incomplete original batch for original-task polling")
	require.Equal(t, reserved.Quota, partialReceipt.Quota, "one of two original payloads cannot settle the order")
	require.Contains(t, string(partialReceipt.PrivateData.PluginState), "https://cdn.synthetic.invalid/a.mp4")
	partialResponse := requestHTTP(http.MethodGet, "/v1/media-v2/tasks/"+taskID, nil)
	require.Equal(t, 200, partialResponse.Code, partialResponse.Body.String())
	var partialEnvelope map[string]any
	require.NoError(t, common.Unmarshal(partialResponse.Body.Bytes(), &partialEnvelope))
	partialTask := partialEnvelope["data"].(map[string]any)["task"].(map[string]any)
	require.Empty(t, partialTask["artifacts"], "retained partial source URLs do not imply complete downloadable output")
	require.EqualValues(t, 1, partialTask["batch"].(map[string]any)["received_main_output_count"])
	walletPartial, tokenPartial := mediaGenerationMemberBalance(t, f)
	require.Equal(t, reserved.Quota, walletBefore-walletPartial)
	require.Equal(t, reserved.Quota, tokenBefore-tokenPartial)
	// A later GET of the same supplier task discovers the second original item.
	// Changing current FX cannot change this accepted order's captured cost FX.
	operation_setting.USDExchangeRate = 9.1
	service.RunTaskPollingOnce(t.Context(), nil)
	finished := f.task(t, taskID)
	require.EqualValues(t, model.TaskStatusSuccess, finished.Status)
	require.EqualValues(t, 600001, finished.Quota, "one measured supplier USD plus frozen20% and disclosed1quota; never count/seconds twice")
	require.EqualValues(t, 1, invokes.Load())
	require.EqualValues(t, 2, polls.Load())
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	require.Equal(t, finished.Quota, walletBefore-walletAfter)
	require.Equal(t, finished.Quota, tokenBefore-tokenAfter)
	var funding []model.WalletFundingRequest
	require.NoError(t, f.db.Where("user_id = ?", 792).Find(&funding).Error)
	require.Len(t, funding, 1, "one native whole-order transaction")
	require.EqualValues(t, finished.Quota, funding[0].Quota)
	var events []model.WalletFundingEvent
	require.NoError(t, f.db.Where("funding_request_id = ?", funding[0].ID).Order("id").Find(&events).Error)
	require.Len(t, events, 2)
	require.EqualValues(t, quote.ReserveQuota, events[0].DeltaQuota)
	require.EqualValues(t, finished.Quota-int(quote.ReserveQuota), events[1].DeltaQuota)
	require.EqualValues(t, finished.Quota, events[0].DeltaQuota+events[1].DeltaQuota)
	fundingBefore := service.MediaGenerationDigest(funding)
	publicLogs, total, err := model.GetUserLogs(792, model.LogFilter{ModelName: contract.ID}, 0, 10)
	require.NoError(t, err)
	require.EqualValues(t, 2, total, "one reservation consume and one exact refund")
	logCounts, signedQuota := map[int]int{}, 0
	for _, log := range publicLogs {
		logCounts[log.Type]++
		switch log.Type {
		case model.LogTypeConsume:
			require.EqualValues(t, quote.ReserveQuota, log.Quota)
			signedQuota += log.Quota
		case model.LogTypeRefund:
			require.EqualValues(t, int(quote.ReserveQuota)-finished.Quota, log.Quota)
			signedQuota -= log.Quota // Usage-log refunds store a positive amount.
		}
	}
	require.Equal(t, map[int]int{model.LogTypeConsume: 1, model.LogTypeRefund: 1}, logCounts)
	require.Equal(t, finished.Quota, signedQuota)
	publicJSON, err := common.Marshal(publicLogs)
	require.NoError(t, err)
	for _, field := range []string{"vendor_credits", "vendorCost", "vendorBilling", "maximum_credits", "native_supplier_usage", "expr_b64"} {
		assert.NotContains(t, string(publicJSON), field, "ordinary logs cannot disclose supplier usage or private frozen tariff")
	}
	profit, err := model.GetModelProfits(t.Context(), model.ModelProfitFilter{Start: time.Now().Add(-time.Minute).Unix(), End: time.Now().Add(time.Minute).Unix(), ModelName: contract.ID})
	require.NoError(t, err)
	require.NotNil(t, profit.Summary.UpstreamCostCNY)
	assert.InDelta(t, 7.3, *profit.Summary.UpstreamCostCNY, 0.000001, "one measured supplier USD uses the accepted frozen FX7.3, never CREDIT7.2 or currentFX9.1")
	assert.InDelta(t, float64(finished.Quota)/common.QuotaPerUnit*9.1, profit.Summary.RevenueCNY, 0.000001, "legacy revenue display uses report currentFX; strict admission compares frozen USD/quota independently")
	assert.Greater(t, float64(finished.Quota)/common.QuotaPerUnit*7.3, *profit.Summary.UpstreamCostCNY)
	assert.EqualValues(t, 1, profit.Summary.KnownCostRequests)
	require.NoError(t, f.db.Where("quote_id = ?", quote.QuoteID).Take(&quote).Error)
	require.Equal(t, originalFrozenJSON, quote.UsageFactsJSON, "admission and both original polls preserve the approved quote")
	// Compatibility setup only: remove the new optional field from an already
	// accepted synthetic quote. Receipt-first must not apply new admission gates
	// or rewrite this old shape. This is not an old-binary persistence proof.
	legacyAccepted := frozen
	legacyAccepted.StrictMargin = nil
	legacyAcceptedJSON, err := common.Marshal(legacyAccepted)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("quote_id = ?", quote.QuoteID).Update("usage_facts_json", string(legacyAcceptedJSON)).Error)
	acceptedOriginalGET := requestHTTP(http.MethodGet, "/v1/media-v2/tasks/"+taskID, nil)
	require.Equal(t, 200, acceptedOriginalGET.Code, acceptedOriginalGET.Body.String())
	var finalEnvelope map[string]any
	require.NoError(t, common.Unmarshal(acceptedOriginalGET.Body.Bytes(), &finalEnvelope))
	finalTask := finalEnvelope["data"].(map[string]any)["task"].(map[string]any)
	require.Equal(t, "succeeded", finalTask["status"])
	require.Len(t, finalTask["artifacts"].([]any), 2, "all original batch items are publicly projected only after completeness")
	require.Equal(t, "complete", finalTask["batch"].(map[string]any)["completeness"])
	require.EqualValues(t, 2, finalTask["batch"].(map[string]any)["received_main_output_count"])
	// Original accepted receipts never create, invoke or settle a second task.
	replay := requestHTTP(http.MethodPost, "/v1/media-v2/tasks", submit)
	require.Equal(t, 200, replay.Code, replay.Body.String())
	require.Contains(t, replay.Body.String(), taskID)
	require.Contains(t, replay.Body.String(), `"replayed":true`)
	service.RunTaskPollingOnce(t.Context(), nil)
	require.EqualValues(t, 1, invokes.Load())
	require.EqualValues(t, 2, polls.Load())
	require.NoError(t, f.db.Where("user_id = ?", 792).Find(&funding).Error)
	require.Equal(t, fundingBefore, service.MediaGenerationDigest(funding))
	require.NoError(t, f.db.Where("quote_id = ?", quote.QuoteID).Take(&quote).Error)
	require.Equal(t, string(legacyAcceptedJSON), string(quote.UsageFactsJSON))
	walletFinal, tokenFinal := mediaGenerationMemberBalance(t, f)
	assert.Equal(t, walletAfter, walletFinal)
	assert.Equal(t, tokenAfter, tokenFinal)
	if output := os.Getenv("YC_STRICT_MARGIN_ERROR_OUTPUT"); output != "" {
		// This explicit opt-in exports only synthetic public requests/responses,
		// never headers carrying fixture authorization or task private data.
		require.True(t, filepath.IsAbs(output) && filepath.Base(output) == "ACTUAL-GO-PRICE-ERROR-R01.json" && strings.HasSuffix(filepath.Dir(output), "/yunshu-release-20261130/local-margin"))
		exchange := func(method, path string, input any, w *httptest.ResponseRecorder, counters map[string]any) map[string]any {
			raw, e := common.Marshal(input)
			require.NoError(t, e)
			return map[string]any{"method": method, "path": path, "request_body": input, "request_body_sha256": fmt.Sprintf("%x", sha256.Sum256(raw)), "status": w.Code, "response_body": w.Body.String(), "response_body_sha256": fmt.Sprintf("%x", sha256.Sum256(w.Body.Bytes())), "response_headers": map[string]string{"Content-Type": w.Header().Get("Content-Type"), "Cache-Control": w.Header().Get("Cache-Control")}, "observed_counters": counters}
		}
		proof := map[string]any{"schema_version": 1, "scope_id": "06fc4894-1bfa-4f99-94ad-0dcf2d11f1ee", "synthetic_only": true, "production_or_supplier_execution": false, "source_binding": "Root must bind final full source commit independently; this is an actual in-process Go/router recording", "quote_unknown_rate": exchange(http.MethodPost, "/v1/media-v2/quotes", unknownRequest, unknownResponse, unknownCounters), "cached_old_policy_quote": exchange(http.MethodPost, "/v1/media-v2/quotes", cachedRequest, cachedQuoteResponse, cachedCounters), "cached_old_policy_task": exchange(http.MethodPost, "/v1/media-v2/tasks", cachedSubmit, cachedTaskResponse, cachedCounters), "accepted_original_get_without_new_policy": exchange(http.MethodGet, "/v1/media-v2/tasks/"+taskID, nil, acceptedOriginalGET, map[string]any{"supplier_invokes": invokes.Load(), "supplier_polls": polls.Load(), "funding_requests": len(funding), "consume_rows": logCounts[model.LogTypeConsume], "refund_rows": logCounts[model.LogTypeRefund]}), "accepted_replay_without_new_policy": exchange(http.MethodPost, "/v1/media-v2/tasks", submit, replay, map[string]any{"supplier_invokes": invokes.Load(), "supplier_polls": polls.Load(), "funding_requests": len(funding)}), "reserve_quota": quote.ReserveQuota, "actual_quota": finished.Quota, "refund_quota": int(quote.ReserveQuota) - finished.Quota, "frozen_cost_fx": frozen.StrictMargin.CNYPerUSD, "all_statements_limited_to_synthetic_case": true}
		raw, e := common.Marshal(proof)
		require.NoError(t, e)
		file, e := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, e)
		_, e = file.Write(append(raw, '\n'))
		require.NoError(t, e)
		require.NoError(t, file.Sync())
		require.NoError(t, file.Close())
	}
	// The accepted-order proof above deliberately changed current FX. New
	// synthetic display evidence below explicitly uses FX7.3 and must be current.
	operation_setting.USDExchangeRate = 7.3
	// Read the immutable historical75 file only as a schema/legacy-route seed.
	// Rebind a NEW in-memory synthetic SQL-shape fixture to the exact released
	// DF contracts below; none of its hashes are supplier qualification evidence.
	// This creates no operation and calls no supplier.
	candidateRaw, err := os.ReadFile("../deploy/reviews/yc-full-native-20261129.json")
	require.NoError(t, err)
	require.Equal(t, "761aca71a2aac4827822d076f0909e0fc6533134c6508fc3052fb747c73eed11", fmt.Sprintf("%x", sha256.Sum256(candidateRaw)))
	var candidate struct {
		RequestID   string                     `json:"request_id"`
		Definitions []model.ModelConfiguration `json:"definitions"`
	}
	require.NoError(t, common.Unmarshal(candidateRaw, &candidate))
	require.Equal(t, "0a8d7977-1006-43b2-b6fe-fe8e625533b2", candidate.RequestID)
	require.Len(t, candidate.Definitions, 75)
	previousContracts, err := ycapi.PreviousMediaContracts()
	require.NoError(t, err)
	previousByID := map[string]ycapi.MediaContract{}
	for _, released := range previousContracts {
		previousByID[released.ID] = released
	}
	rebound := 0
	for i := range candidate.Definitions {
		def := &candidate.Definitions[i]
		current, exists := previousByID[def.ModelName]
		require.True(t, exists)
		e := def.MediaExecution
		require.NotNil(t, e)
		contractSHA := service.MediaGenerationDigest(current)
		if e.ContractSHA256 != contractSHA {
			rebound++
		}
		def.Source = "NEW06fc SYNTHETIC SQL-shape fixture only; not supplier or paid qualification"
		e.ContractSHA256, e.QualificationSHA256, e.CheckedAt = contractSHA, service.MediaGenerationDigest([]string{"06fc synthetic fixture only", def.ModelName, contractSHA}), "2026-11-30"
		if e.RetailPolicy != nil && e.RetailPolicy.Policy != "disabled" {
			e.RetailPolicy.ContractSHA256, e.RetailPolicy.QualificationSHA256, e.RetailPolicy.CheckedAt = contractSHA, e.QualificationSHA256, e.CheckedAt
			e.RetailPolicy.EvidenceSHA256 = service.MediaGenerationDigest([]string{"synthetic retail shape only", def.ModelName})
		}
		if e.BatchPolicy != nil && e.BatchPolicy.Policy != "disabled" {
			e.BatchPolicy.ContractSHA256, e.BatchPolicy.QualificationSHA256, e.BatchPolicy.CheckedAt = contractSHA, e.QualificationSHA256, e.CheckedAt
			e.BatchPolicy.EvidenceSHA256 = service.MediaGenerationDigest([]string{"synthetic whole-order shape only", def.ModelName})
		}
		if e.PriceExamples != nil && len(e.PriceExamples.Rows) > 0 {
			p := e.PriceExamples
			p.ContractSHA256, p.QualificationSHA256, p.CheckedAt = contractSHA, e.QualificationSHA256, e.CheckedAt
			currentSchema, _ := plugin.Meta.UsageForModels(def.ModelName)
			p.MetadataSHA256 = service.MediaGenerationPriceExampleMetadataSHA(*def, currentSchema)
			p.CostConversion = &model.ModelMediaPriceCostConversion{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", CNYPerUSD: "7.3", BalanceEvidenceSHA256: service.MediaGenerationDigest([]string{"synthetic balance conversion only", def.ModelName})}
			for j := range p.Rows {
				row := &p.Rows[j]
				row.QuoteRequestSHA256 = service.MediaGenerationDigest([]any{"synthetic quote request only", def.ModelName, row.Parameters})
				row.QuoteResponseSHA256 = service.MediaGenerationDigest([]any{"synthetic quote facts only", def.ModelName, row.UsageFacts})
			}
		}
	}
	require.Equal(t, 4, rebound, "only the four released DF canonical changes differ from the immutable seed")
	names := make([]string, 0, len(candidate.Definitions))
	for _, def := range candidate.Definitions {
		names = append(names, def.ModelName)
	}
	candidateBase := "https://ycapi.token6688.com"
	candidateChannel := model.Channel{Id: 46, Type: constant.ChannelTypeTaskPlugin, Key: "new-synthetic-candidate-provider", Name: "New06fc synthetic candidate validation only", Models: strings.Join(names, ","), Group: "default,product", Status: common.ChannelStatusEnabled, BaseURL: &candidateBase}
	candidateChannel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, candidateChannel.Insert())
	model.InitChannelCache()
	outside := model.ModelConfiguration{ModelName: "dbqa-outside-0a8d", Kind: "text", DisplayName: "Synthetic outside-scope sentinel", Enabled: false, Source: "New06fc normal configuration preservation sentinel", Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("outside", p * 0.1 + c * 0.2)`}}
	snapshot, err = model.GetModelConfigurationSnapshot(outside.ModelName)
	require.NoError(t, err)
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, outside))
	snapshot, err = model.GetModelConfigurationSnapshot(outside.ModelName)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{outside.ModelName}, ""))
	beforeCandidate, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	outsideDigest := service.MediaGenerationDigest(beforeCandidate[outside.ModelName])
	expectedDefinitions := map[string]string{}
	for _, def := range candidate.Definitions {
		snapshot, err = model.GetModelConfigurationSnapshot(def.ModelName)
		require.NoError(t, err, def.ModelName)
		err = model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, def)
		require.NoError(t, err, "controlled candidate normal draft validation: %s", def.ModelName)
		snapshot, err = model.GetModelConfigurationSnapshot(def.ModelName)
		require.NoError(t, err, def.ModelName)
		// Normal omitted-field inheritance preserves the first task's prior
		// administrator narrowing. Compare actual accepted drafts, never force
		// missing candidate fields to overwrite those existing controls.
		expectedDefinitions[def.ModelName] = service.MediaGenerationDigest(snapshot.Entries[0].Draft.Definition)
	}
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, names, ""), "single normal publication of the75 accepted controlled drafts")
	require.NoError(t, f.db.Session(&gorm.Session{NewDB: true}).Where(&model.Option{Key: model.ModelConfigurationKey}).Take(&option).Error)
	require.NoError(t, common.UnmarshalJsonStr(option.Value, &reopened))
	for name, expected := range expectedDefinitions {
		published, exists := reopened.Published[name]
		require.True(t, exists, name)
		assert.Equal(t, expected, service.MediaGenerationDigest(published.Definition), "actual SQL75-definition reread: %s", name)
	}
	assert.Equal(t, outsideDigest, service.MediaGenerationDigest(reopened.Published[outside.ModelName]), "the normal candidate publish preserves scope-external configuration")
	catalog := requestHTTP(http.MethodGet, "/v1/media-v2/models", nil)
	require.Equal(t, 200, catalog.Code, catalog.Body.String())
	if output := os.Getenv("YC_FULL_NATIVE_DB_CATALOG_OUTPUT"); output != "" {
		require.True(t, filepath.IsAbs(output) && strings.Contains(output, "dbqa-0a8d-"))
		file, e := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, e)
		_, e = file.Write(catalog.Body.Bytes())
		require.NoError(t, e)
		require.NoError(t, file.Close())
	}
	var catalogEnvelope struct {
		Data struct {
			Models       []map[string]any `json:"models"`
			Capabilities map[string]any   `json:"capabilities"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &catalogEnvelope))
	assert.EqualValues(t, 50<<20, catalogEnvelope.Data.Capabilities["max_upload_bytes"])
	publicIDs, kinds := map[string]bool{}, map[string]int{}
	quantityModels, pricedModels, priceRows := 0, 0, 0
	gray := []string{}
	for _, item := range catalogEnvelope.Data.Models {
		id := item["id"].(string)
		publicIDs[id] = true
		kinds[item["kind"].(string)]++
		if quantity, exists := item["quantity"].(map[string]any); exists {
			quantityModels++
			assert.EqualValues(t, 50, quantity["maximum"], id)
		}
		pricing := item["pricing"].(map[string]any)
		rows, _ := pricing["specification_rows"].([]any)
		if len(rows) == 0 {
			gray = append(gray, id)
			continue
		}
		pricedModels++
		priceRows += len(rows)
		for _, raw := range rows {
			row := raw.(map[string]any)
			for _, key := range []string{"unit_price_cny", "total_cny"} {
				amount, e := strconv.ParseFloat(row[key].(string), 64)
				require.NoError(t, e, id+"."+key)
				assert.Greater(t, amount, float64(0), "no fake free price: %s.%s", id, key)
			}
		}
	}
	missing := []string{}
	for _, name := range names {
		if !publicIDs[name] {
			missing = append(missing, name)
		}
	}
	require.Empty(t, missing, "normal full-router catalog filtered these controlled models")
	assert.Len(t, catalogEnvelope.Data.Models, 75)
	assert.Len(t, publicIDs, 75)
	assert.Equal(t, map[string]int{"image": 31, "video": 44}, kinds)
	assert.Equal(t, 72, quantityModels)
	assert.Equal(t, 74, pricedModels)
	assert.Equal(t, 74, priceRows)
	assert.Equal(t, []string{"ycapi-grok-imagine-1-5-7tu-special"}, gray, "only the documented graylist omits price rows")
	t.Logf("new synthetic actual-Go catalog models%d image%d video%d quantity%d price%d gray%d sha256=%x", len(catalogEnvelope.Data.Models), kinds["image"], kinds["video"], quantityModels, pricedModels, len(gray), sha256.Sum256(catalog.Body.Bytes()))
	legacyCatalogRequest := httptest.NewRequest(http.MethodGet, "/v1/media-v2/models", nil)
	legacyCatalogRequest.Header.Set("Authorization", "Bearer sk-h3routermember")
	legacyCatalogRequest.Header.Set(service.MediaGenerationBatchClientVersionHeader, "1")
	legacyCatalogRequest.Header.Set("X-Yunshu-Media-Pricing-Version", "2")
	legacyCatalog := httptest.NewRecorder()
	f.engine.ServeHTTP(legacyCatalog, legacyCatalogRequest)
	require.Equal(t, 200, legacyCatalog.Code, legacyCatalog.Body.String())
	var legacyEnvelope struct {
		Data struct {
			Models []map[string]any `json:"models"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(legacyCatalog.Body.Bytes(), &legacyEnvelope))
	legacyByID := map[string]map[string]any{}
	for _, item := range legacyEnvelope.Data.Models {
		legacyByID[item["id"].(string)] = item
	}
	modeless := 0
	for _, def := range candidate.Definitions {
		declared, exists := previousByID[def.ModelName]
		require.True(t, exists)
		_, countDeclared := declared.Parameters["count"]
		_, modeDeclared := declared.Parameters["mode"]
		if countDeclared && !modeDeclared {
			modeless++
			item, exists := legacyByID[def.ModelName]
			require.True(t, exists, "legacyheader1 keeps the real modeless card: %s", def.ModelName)
			assert.NotContains(t, item, "quantity", def.ModelName)
			assert.NotContains(t, item["parameters_schema"].(map[string]any)["properties"].(map[string]any), "mode", "no invented mode: %s", def.ModelName)
		}
	}
	require.Equal(t, 3, modeless)
	originalOperation := requestHTTP(http.MethodGet, "/v1/media-v2/operations/"+operation, nil)
	require.Equal(t, 200, originalOperation.Code, originalOperation.Body.String())
	assert.Contains(t, originalOperation.Body.String(), taskID)
	assert.EqualValues(t, 1, invokes.Load())
	assert.EqualValues(t, 2, polls.Load())
	assert.EqualValues(t, 6, estimates.Load(), "only three explicit cases quote; admin/rejected cache/accepted reads do not")
	assert.EqualValues(t, 3, dryRuns.Load())
	assert.EqualValues(t, 3, balances.Load())
	var finalTaskCount int64
	require.NoError(t, f.db.Model(&model.Task{}).Where("user_id = ?", 792).Count(&finalTaskCount).Error)
	assert.EqualValues(t, 1, finalTaskCount)
	require.NoError(t, f.db.Where("user_id = ?", 792).Find(&funding).Error)
	assert.Equal(t, fundingBefore, service.MediaGenerationDigest(funding))
	walletFinal, tokenFinal = mediaGenerationMemberBalance(t, f)
	assert.Equal(t, walletAfter, walletFinal)
	assert.Equal(t, tokenAfter, tokenFinal)
	profitAfterCandidate, err := model.GetModelProfits(t.Context(), model.ModelProfitFilter{Start: time.Now().Add(-time.Minute).Unix(), End: time.Now().Add(time.Minute).Unix(), ModelName: contract.ID})
	require.NoError(t, err)
	require.NotNil(t, profitAfterCandidate.Summary.UpstreamCostCNY)
	assert.InDelta(t, 7.3, *profitAfterCandidate.Summary.UpstreamCostCNY, 0.000001, "new candidate costs cannot overwrite the original measured supplier bill")
}

func TestMediaGenerationV2UploadOwnsBodyLimitAndEncoding(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("ycapi-minimax-h3-image")
	require.True(t, ok)
	smallContract, ok := ycapi.LookupMediaContract("ycapi-seedance-2-5")
	require.True(t, ok)
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract, smallContract})
	previousBodyLimit := constant.MaxRequestBodyMB
	constant.MaxRequestBodyMB = 32
	t.Cleanup(func() { constant.MaxRequestBodyMB = previousBodyLimit })
	var supplierCalls atomic.Int64
	client, previousTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		supplierCalls.Add(1)
		return nil, fmt.Errorf("local original uploads must not contact suppliers: %s", r.URL.Path)
	})
	t.Cleanup(func() { client.Transport = previousTransport })
	picture := imageUploadPNG(t, 512, 512)
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	var firstAssetID, firstClientID string
	for _, tc := range []struct {
		name, limit, modelID string
		size                 int64
		status               int
	}{
		{"default cap exceeds generic JSON body cap", "", contract.ID, (33 << 20) + 1, http.StatusOK},
		{"exact effective transport cap", strconv.Itoa(50 << 20), contract.ID, 50 << 20, http.StatusOK},
		{"effective cap plus one is rejected", strconv.Itoa(50 << 20), contract.ID, (50 << 20) + 1, http.StatusUnprocessableEntity},
		{"configured1GiB cannot raise transport cap", strconv.Itoa(1 << 30), contract.ID, (50 << 20) + 1, http.StatusUnprocessableEntity},
		{"smaller native role limit remains enforced", strconv.Itoa(1 << 30), smallContract.ID, (5 << 20) + 1, http.StatusUnprocessableEntity},
		{"configured1GiB exact effective50MiB streams", strconv.Itoa(1 << 30), contract.ID, 50 << 20, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", tc.limit)
			if tc.limit == "" {
				require.NoError(t, os.Unsetenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES"))
			}
			catalog := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
			require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
			var projection map[string]any
			require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &projection))
			limit, e := service.MediaGenerationMaxUploadBytes()
			require.NoError(t, e)
			assert.EqualValues(t, limit, projection["data"].(map[string]any)["capabilities"].(map[string]any)["max_upload_bytes"])
			clientID := uuid.NewString()
			var form bytes.Buffer
			writer := multipart.NewWriter(&form)
			require.NoError(t, writer.WriteField("model", tc.modelID))
			require.NoError(t, writer.WriteField("client_asset_id", clientID))
			_, e = writer.CreateFormFile("file", "original.png")
			require.NoError(t, e)
			prefixSize := form.Len()
			require.NoError(t, writer.Close())
			hash := sha256.New()
			original := io.TeeReader(io.MultiReader(bytes.NewReader(picture), io.LimitReader(mediaV2UploadPaddingReader{}, tc.size-int64(len(picture)))), hash)
			body := io.MultiReader(bytes.NewReader(form.Bytes()[:prefixSize]), original, bytes.NewReader(form.Bytes()[prefixSize:]))
			r := httptest.NewRequest(http.MethodPost, "/v1/media-v2/assets", body)
			r.Header.Set("Authorization", "Bearer sk-h3routermember")
			r.Header.Set("Content-Type", writer.FormDataContentType())
			r.ContentLength = int64(form.Len()) + tc.size
			w := httptest.NewRecorder()
			f.engine.ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status != http.StatusOK {
				missing := f.request(t, http.MethodGet, "/v1/media-v2/assets/by-client-id/"+clientID+"?model="+tc.modelID, "", "h3routermember")
				assert.Equal(t, http.StatusNotFound, missing.Code, "rejected bytes cannot create an upload receipt")
				return
			}
			var response struct {
				Success bool                       `json:"success"`
				Data    model.MediaGenerationAsset `json:"data"`
			}
			require.NoError(t, common.Unmarshal(w.Body.Bytes(), &response))
			require.True(t, response.Success)
			assert.Equal(t, tc.size, response.Data.Bytes)
			assert.Equal(t, fmt.Sprintf("%x", hash.Sum(nil)), response.Data.SHA256)
			require.NotEmpty(t, response.Data.ID)
			t.Logf("original_bytes=%d sha256=%s", response.Data.Bytes, response.Data.SHA256)
			if firstAssetID == "" {
				firstAssetID, firstClientID = response.Data.ID, clientID
			}
		})
	}
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", strconv.Itoa(50<<20))
	identityBody, contentType := imageUploadMultipart(t,
		imageUploadPart{name: "model", data: []byte(contract.ID)},
		imageUploadPart{name: "client_asset_id", data: []byte(uuid.NewString())},
		imageUploadPart{name: "file", filename: "identity.png", mime: "image/png", data: picture})
	identityRequest := httptest.NewRequest(http.MethodPost, "/v1/media-v2/assets", bytes.NewReader(identityBody))
	identityRequest.Header.Set("Authorization", "Bearer sk-h3routermember")
	identityRequest.Header.Set("Content-Type", contentType)
	identityRequest.Header.Set("Content-Encoding", "identity")
	identityResponse := httptest.NewRecorder()
	f.engine.ServeHTTP(identityResponse, identityRequest)
	require.Equal(t, http.StatusOK, identityResponse.Code, identityResponse.Body.String())
	forgedID := uuid.NewString()
	forgedBody, forgedType := imageUploadMultipart(t,
		imageUploadPart{name: "model", data: []byte(contract.ID)},
		imageUploadPart{name: "client_asset_id", data: []byte(forgedID)},
		imageUploadPart{name: "file", filename: "forged.png", mime: "image/png", data: picture})
	forgedRequest := httptest.NewRequest(http.MethodPost, "/v1/media-v2/assets", bytes.NewReader(forgedBody))
	forgedRequest.Header.Set("Authorization", "Bearer sk-h3routermember")
	forgedRequest.Header.Set("Content-Type", forgedType)
	forgedRequest.ContentLength = 1
	forgedResponse := httptest.NewRecorder()
	f.engine.ServeHTTP(forgedResponse, forgedRequest)
	require.Equal(t, http.StatusUnprocessableEntity, forgedResponse.Code, forgedResponse.Body.String())
	missing := f.request(t, http.MethodGet, "/v1/media-v2/assets/by-client-id/"+forgedID+"?model="+contract.ID, "", "h3routermember")
	assert.Equal(t, http.StatusNotFound, missing.Code, "a forged smaller Content-Length cannot exceed its storage reservation")
	// Lowered limits constrain new uploads, not original accepted receipts.
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", "1024")
	original := f.request(t, http.MethodGet, "/v1/media-v2/assets/by-client-id/"+firstClientID+"?model="+contract.ID, "", "h3routermember")
	require.Equal(t, http.StatusOK, original.Code, original.Body.String())
	assert.Contains(t, original.Body.String(), firstAssetID)
	for _, tc := range []struct {
		name, token string
		encodings   []string
		status      int
	}{
		{"unauthenticated gzip is rejected before decompression", "", []string{"gzip"}, http.StatusUnauthorized},
		{"gzip", "h3routermember", []string{"gzip"}, http.StatusUnsupportedMediaType},
		{"brotli", "h3routermember", []string{"br"}, http.StatusUnsupportedMediaType},
		{"zstd", "h3routermember", []string{"zstd"}, http.StatusUnsupportedMediaType},
		{"encoding chain", "h3routermember", []string{"identity, gzip"}, http.StatusUnsupportedMediaType},
		{"duplicate encoding", "h3routermember", []string{"identity", "identity"}, http.StatusUnsupportedMediaType},
		{"hidden second encoding", "h3routermember", []string{"identity", "gzip"}, http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &imageUploadReadTracker{}
			r := httptest.NewRequest(http.MethodPost, "/v1/media-v2/assets", body)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer sk-"+tc.token)
			}
			r.Header["Content-Encoding"] = tc.encodings
			w := httptest.NewRecorder()
			f.engine.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
			assert.Zero(t, body.reads, "auth and unsupported-encoding rejection must precede body reads")
		})
	}
	t.Run("storage admission rejects before body read", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "not-a-directory")
		require.NoError(t, os.WriteFile(marker, []byte("local synthetic storage failure"), 0600))
		t.Setenv("MEDIA_ASSET_STORAGE_DIR", filepath.Join(marker, "private"))
		body := &imageUploadReadTracker{}
		r := httptest.NewRequest(http.MethodPost, "/v1/media-v2/assets", body)
		r.Header.Set("Authorization", "Bearer sk-h3routermember")
		w := httptest.NewRecorder()
		f.engine.ServeHTTP(w, r)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `"code":"upload_capacity_unavailable"`)
		assert.NotContains(t, w.Body.String(), marker)
		assert.Zero(t, body.reads)
		original := f.request(t, http.MethodGet, "/v1/media-v2/assets/by-client-id/"+firstClientID+"?model="+contract.ID, "", "h3routermember")
		assert.Equal(t, http.StatusOK, original.Code, "storage backpressure cannot erase original receipts")
		assert.Contains(t, original.Body.String(), firstAssetID)
	})
	assert.Zero(t, supplierCalls.Load())
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
	for _, table := range []any{&model.Task{}, &model.MediaGenerationQuote{}, &model.MediaGenerationUpload{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count, "upload does not quote, generate or bill")
	}
}

// New quotes bind a separate supplier credit conversion, including when
// the retail expression does not depend on credits. This is a local fixture.
func syntheticMediaCreditRate(t *testing.T, request *http.Request, reads *atomic.Int64) *http.Response {
	t.Helper()
	require.Equal(t, http.MethodGet, request.Method)
	require.Equal(t, "ycapi.token6688.com", request.URL.Host)
	require.Equal(t, "/v1/skills/balance", request.URL.Path)
	reads.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"credits":{"unit":"CREDIT","per_usd":7.2}}`)),
		Request:    request,
	}
}

func TestMediaGenerationV2MaterialConditionsProjectionAndQuoteGate(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contracts := []ycapi.MediaContract{}
	for _, name := range []string{"magi-2-special", "minimax-h3", "wan-3-0", "wan-3-0-special"} {
		// The feb5 material matrix is historical; the fresh unavailable Magi
		// declaration is independently covered by the current catalog below.
		contract := previousNativeMediaContract(t, name)
		contracts = append(contracts, contract)
	}
	publishSyntheticNativeMediaContracts(t, contracts)
	var vendorUploads, estimates, dryRuns, generationPosts atomic.Int64
	client, oldTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	var balanceReads atomic.Int64
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/skills/balance" {
			return syntheticMediaCreditRate(t, r, &balanceReads), nil
		}
		require.Equal(t, "ycapi.token6688.com", r.URL.Host, "supplier calls are local fake transport only")
		var body []byte
		status := http.StatusOK
		switch r.URL.Path {
		case "/v1/files":
			vendorUploads.Add(1)
			require.NoError(t, r.ParseMultipartForm(2<<20))
			file, header, e := r.FormFile("file")
			require.NoError(t, e)
			data, e := io.ReadAll(file)
			require.NoError(t, e)
			require.NoError(t, file.Close())
			body, err = common.Marshal(map[string]any{"id": "synthetic-material", "object": "file", "url": fmt.Sprintf("https://assets.token6688.com/sha256/%x%s", sha256.Sum256(data), filepath.Ext(header.Filename)), "content_type": header.Header.Get("Content-Type"), "bytes": len(data)})
			require.NoError(t, err)
			status = http.StatusCreated
		case "/v1/pricing-estimate", "/api/v1/model-runtime/dry-run":
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			if r.URL.Path == "/v1/pricing-estimate" {
				estimates.Add(1)
				body, err = common.Marshal(map[string]any{"effective_total_rmb": 0.02, "required_freeze_rmb": 0.02, "billing_mode": "fixed_amount", "price_basis": map[string]any{"output_duration_sec": request["params"].(map[string]any)["duration"]}, "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": request["pinned_lane_id"], "is_delivery_head": true}}})
			} else {
				dryRuns.Add(1)
				body, err = common.Marshal(map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": request["lane_id"], "modality": "video", "wire": map[string]any{"channel_id": request["lane_id"], "method": "POST", "body": request["params"]}})
			}
			require.NoError(t, err)
		default:
			generationPosts.Add(1)
			return nil, fmt.Errorf("material-condition fixture forbids generation/query %s", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { client.Transport = oldTransport })
	catalog := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
	var catalogBody map[string]any
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &catalogBody))
	payload := catalogBody["data"].(map[string]any)
	require.Equal(t, true, payload["capabilities"].(map[string]any)["material_conditions_v1"])
	projected := map[string]map[string]any{}
	for _, row := range payload["models"].([]any) {
		item := row.(map[string]any)
		projected[item["id"].(string)] = item
	}
	require.Len(t, projected, 4)
	for _, contract := range contracts {
		conditions := ycapi.MediaContractMaterialConditions(contract)
		if conditions == nil {
			assert.NotContains(t, projected[contract.ID], "conditions", "models without an audio role must not acquire regular Wan audio conditions")
		} else {
			raw, e := common.Marshal(conditions)
			require.NoError(t, e)
			var conditionMap map[string]any
			require.NoError(t, common.Unmarshal(raw, &conditionMap))
			assert.Equal(t, conditionMap, projected[contract.ID]["conditions"])
		}
		properties := projected[contract.ID]["parameters_schema"].(map[string]any)["properties"].(map[string]any)
		for name, field := range contract.Parameters {
			assert.Equal(t, field.Native, properties[name].(map[string]any)["x-ycapi-contract"], "reviewed host conditions cannot rewrite raw native metadata")
		}
	}
	var imageBytes bytes.Buffer
	require.NoError(t, png.Encode(&imageBytes, image.NewNRGBA(image.Rect(0, 0, 512, 512))))
	videoPath, audioPath := filepath.Join(t.TempDir(), "source.mp4"), filepath.Join(t.TempDir(), "source.wav")
	require.NoError(t, exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=512x512:r=24:d=2", "-c:v", "mpeg4", "-y", videoPath).Run())
	require.NoError(t, exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", "pcm_s16le", "-y", audioPath).Run())
	videoBytes, err := os.ReadFile(videoPath)
	require.NoError(t, err)
	audioBytes, err := os.ReadFile(audioPath)
	require.NoError(t, err)
	actor := service.MediaGenerationActor{UserID: 792, TokenID: 792, OwnerDigest: common.GenerateHMAC("media-generation-owner:h3routermember")}
	assets := map[string]map[string][]string{}
	assetEvidence := []map[string]any{}
	for _, contract := range contracts {
		assets[contract.ID] = map[string][]string{}
		for _, sample := range []struct {
			field string
			bytes []byte
		}{
			{"images", imageBytes.Bytes()}, {"images", imageBytes.Bytes()}, {"videos", videoBytes}, {"audios", audioBytes},
		} {
			asset, e := service.StoreMediaGenerationAsset(t.Context(), f.db, actor, contract.ID, uuid.NewString(), bytes.NewReader(sample.bytes), contract)
			if _, declared := contract.Parameters[sample.field]; !declared {
				require.Error(t, e, "a removed media role cannot create a ready upload")
				require.Nil(t, asset)
				assets[contract.ID][sample.field] = append(assets[contract.ID][sample.field], "ma2_synthetic_unuploaded_removed_"+sample.field)
				continue
			}
			require.NoError(t, e)
			assets[contract.ID][sample.field] = append(assets[contract.ID][sample.field], asset.ID)
			assetEvidence = append(assetEvidence, map[string]any{"id": asset.ID, "model": contract.ID, "field": sample.field, "sha256": fmt.Sprintf("%x", sha256.Sum256(sample.bytes)), "bytes": len(sample.bytes), "asset": asset})
		}
	}
	walletBefore, tokenBefore := f.balance(t)
	rows := []map[string]any{}
	for _, tc := range []struct {
		name, model, mode      string
		images, videos, audios int
		allow                  bool
	}{
		{"single image reference rejects", "magi-2-special", "reference", 1, 0, 0, false},
		{"single image with video still rejects", "magi-2-special", "reference", 1, 1, 0, false},
		{"two images reference allowed", "magi-2-special", "reference", 2, 0, 0, true},
		{"restored video reference allowed", "magi-2-special", "reference", 0, 1, 0, true},
		{"restored audio reference allowed", "magi-2-special", "reference", 0, 0, 1, true},
		{"first frame rejects video", "magi-2-special", "first-frame", 1, 1, 0, false},
		{"first frame rejects audio", "magi-2-special", "first-frame", 1, 0, 1, false},
		{"explicit first frame allowed", "magi-2-special", "first-frame", 1, 0, 0, true},
		{"no reference material rejects original intent", "magi-2-special", "reference", 0, 0, 0, false},
		{"H3 audio alone rejects", "minimax-h3", "reference", 0, 0, 1, false},
		{"H3 audio with image allowed", "minimax-h3", "reference", 1, 0, 1, true},
		{"H3 audio with video allowed", "minimax-h3", "reference", 0, 1, 1, true},
		{"H3 without audio allowed", "minimax-h3", "reference", 0, 1, 0, true},
		{"Wan regular audio alone rejects", "wan-3-0", "reference", 0, 0, 1, false},
		{"Wan regular audio with image allowed", "wan-3-0", "reference", 1, 0, 1, true},
		{"Wan regular audio with video allowed", "wan-3-0", "reference", 0, 1, 1, true},
		{"Wan special removed audio role rejected", "wan-3-0-special", "reference", 0, 0, 1, false},
		{"Wan special video reference allowed", "wan-3-0-special", "reference", 0, 1, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "ycapi-" + tc.model
			bindings := map[string][]string{}
			for field, count := range map[string]int{"images": tc.images, "videos": tc.videos, "audios": tc.audios} {
				if count > 0 {
					bindings[field] = assets[id][field][:count]
				}
			}
			intent := ycapi.MediaIntentReference
			if tc.mode == "first-frame" {
				intent = ycapi.MediaIntentFrames
			}
			request := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: id, ModelVersion: projected[id]["model_version"].(string), Intent: intent, Parameters: map[string]any{"prompt": "Keep the original source intent", "mode": tc.mode, "duration": "5"}, Assets: bindings}
			body, e := common.Marshal(request)
			require.NoError(t, e)
			before := []int64{vendorUploads.Load(), estimates.Load(), dryRuns.Load(), generationPosts.Load(), balanceReads.Load()}
			response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
			if tc.allow {
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				assert.Equal(t, before[1]+1, estimates.Load())
				assert.Equal(t, before[2]+1, dryRuns.Load())
				assert.Equal(t, before[4]+1, balanceReads.Load())
				var quote map[string]any
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &quote))
				assert.Equal(t, tc.mode, quote["data"].(map[string]any)["parameters"].(map[string]any)["mode"])
			} else {
				require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), `"code":"invalid_parameters"`)
				assert.Equal(t, before, []int64{vendorUploads.Load(), estimates.Load(), dryRuns.Load(), generationPosts.Load(), balanceReads.Load()}, "rejected material conditions cannot upload, quote, validate or generate with the supplier")
			}
			after, e := common.Marshal(request)
			require.NoError(t, e)
			assert.Equal(t, body, after, "original role selection and UUID stay intact")
			rows = append(rows, map[string]any{"name": tc.name, "request": request, "expected_allowed": tc.allow, "actual_http_status": response.Code, "supplier_before": before, "supplier_after": []int64{vendorUploads.Load(), estimates.Load(), dryRuns.Load(), generationPosts.Load(), balanceReads.Load()}})
		})
	}
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count)
	}
	walletAfter, tokenAfter := f.balance(t)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
	assert.Zero(t, generationPosts.Load())
	if root := os.Getenv("YC_MATERIAL_CONDITION_FIXTURE_OUTPUT"); root != "" && !t.Failed() {
		require.True(t, filepath.IsAbs(root))
		require.NoError(t, os.MkdirAll(root, 0700))
		matrix, e := common.Marshal(map[string]any{"schema": 1, "request_id": "feb5f858-21cc-48ae-bbc4-4d4ba1608916", "synthetic_only": true, "source_binding": os.Getenv("YC_MATERIAL_CONDITION_SOURCE_BINDING"), "paid_qualification": false, "cases": rows, "assets": assetEvidence, "supplier_generation_posts": generationPosts.Load(), "tasks": 0, "wallet_effects": 0})
		require.NoError(t, e)
		for name, data := range map[string][]byte{"catalog.json": catalog.Body.Bytes(), "cases.json": matrix} {
			file, e := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			require.NoError(t, e)
			_, e = file.Write(data)
			require.NoError(t, e)
			require.NoError(t, file.Close())
		}
	}
}

func TestMediaGenerationV2MJReviewedConditionsAdmissionAndReceiptFirst(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("mj_imagine")
	require.True(t, ok)
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract})
	var uploads, estimates, dryRuns, forbidden atomic.Int64
	client, previous := service.GetHttpClient(), service.GetHttpClient().Transport
	var balanceReads atomic.Int64
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/skills/balance" {
			return syntheticMediaCreditRate(t, r, &balanceReads), nil
		}
		require.Equal(t, "ycapi.token6688.com", r.URL.Host, "this fixture has no external transport")
		var request map[string]any
		require.NoError(t, common.DecodeJson(r.Body, &request))
		var payload map[string]any
		switch r.URL.Path {
		case "/v1/pricing-estimate":
			estimates.Add(1)
			payload = map[string]any{"effective_total_rmb": 0.02, "required_freeze_rmb": 0.02, "billing_mode": "fixed_amount", "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": request["pinned_lane_id"], "is_delivery_head": true}}}
		case "/api/v1/model-runtime/dry-run":
			dryRuns.Add(1)
			payload = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": request["lane_id"], "modality": "image", "wire": map[string]any{"channel_id": request["lane_id"], "method": "POST", "body": request["params"]}}
		default:
			if r.URL.Path == "/v1/files" {
				uploads.Add(1)
			}
			forbidden.Add(1)
			return nil, fmt.Errorf("MJ admission fixture forbids supplier path %s", r.URL.Path)
		}
		body, e := common.Marshal(payload)
		require.NoError(t, e)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { client.Transport = previous })
	counters := func() []int64 {
		return []int64{uploads.Load(), estimates.Load(), dryRuns.Load(), forbidden.Load(), balanceReads.Load()}
	}
	catalog := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
	var published struct {
		Data struct {
			Models       []map[string]any `json:"models"`
			Capabilities map[string]any   `json:"capabilities"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &published))
	require.Len(t, published.Data.Models, 1)
	require.Equal(t, true, published.Data.Capabilities["parameter_conditions_v1"])
	visible := published.Data.Models[0]
	conditionBytes, err := common.Marshal(ycapi.MediaContractParameterConditions(contract))
	require.NoError(t, err)
	var conditions map[string]any
	require.NoError(t, common.Unmarshal(conditionBytes, &conditions))
	assert.Equal(t, conditions, visible["parameter_conditions"])
	assert.NotContains(t, visible, "conditions", "new parameter policy does not replace material v1")
	version := visible["model_version"].(string)
	actor := service.MediaGenerationActor{UserID: 792, TokenID: 792, OwnerDigest: common.GenerateHMAC("media-generation-owner:h3routermember")}
	var pngBytes bytes.Buffer
	require.NoError(t, png.Encode(&pngBytes, image.NewNRGBA(image.Rect(0, 0, 512, 512))))
	images := []string{}
	for range 2 {
		asset, e := service.StoreMediaGenerationAsset(t.Context(), f.db, actor, contract.ID, uuid.NewString(), bytes.NewReader(pngBytes.Bytes()))
		require.NoError(t, e)
		images = append(images, asset.ID)
	}
	walletBefore, tokenBefore := f.balance(t)
	evidence := []map[string]any{}
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"niji5.1", map[string]any{"bot_type": "NIJI_JOURNEY", "version": "5.1"}},
		{"repeat-alias", map[string]any{"extra": "--r 2"}},
		{"negative-native-token", map[string]any{"negative_prompt": "文字, --video"}},
	} {
		t.Run("fresh-"+tc.name, func(t *testing.T) {
			params := map[string]any{"prompt": "An original blue bird", "mode": "multi-reference"}
			for field, value := range tc.fields {
				params[field] = value
			}
			request := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: contract.ID, ModelVersion: version, Intent: ycapi.MediaIntentReference, Parameters: params, Assets: map[string][]string{"images": images}}
			body, e := common.Marshal(request)
			require.NoError(t, e)
			before := counters()
			response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
			require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), `"code":"invalid_parameters"`)
			assert.Equal(t, before, counters(), "invalid selections cannot upload ready references, quote, dry-run or invoke")
			evidence = append(evidence, map[string]any{"phase": "fresh", "name": tc.name, "client_operation_id": request.ClientOperationID, "original_body_sha256": fmt.Sprintf("%x", sha256.Sum256(body)), "request_sha256": service.MediaGenerationRequestDigest(request), "http_status": response.Code, "supplier_before": before, "supplier_after": counters()})
		})
	}
	valid := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: contract.ID, ModelVersion: version, Intent: ycapi.MediaIntentText, Parameters: map[string]any{"prompt": "An original blue bird", "bot_type": "NIJI_JOURNEY", "version": "7", "quality": "2", "extra": " --sameseed --fast "}, Assets: map[string][]string{}}
	validBody, err := common.Marshal(valid)
	require.NoError(t, err)
	response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(validBody), "h3routermember")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.EqualValues(t, []int64{0, 1, 1, 0, 1}, counters())
	var template model.MediaGenerationQuote
	require.NoError(t, f.db.Where("client_op_id = ?", valid.ClientOperationID).Take(&template).Error)
	var frozen service.MediaGenerationFrozen
	require.NoError(t, common.UnmarshalJsonStr(string(template.UsageFactsJSON), &frozen))
	assert.Equal(t, valid.Parameters["extra"], frozen.Parameters["extra"], "accepted advanced text is never stripped by the gateway")
	// This is an explicit synthetic prior-guard layout, not an old-binary
	// execution claim. It retains a real current route/plugin binding while
	// freezing one original illegal body/native selection consistently.
	original := valid
	original.ClientOperationID = uuid.NewString()
	original.Parameters = map[string]any{"prompt": "An original blue bird", "bot_type": "NIJI_JOURNEY", "version": "5.1", "quality": "2"}
	originalBody, err := common.Marshal(original)
	require.NoError(t, err)
	frozen.Request = original
	// Resolve the version's independent native defaults without the new
	// engine/version predicate, then restore the original engine. This avoids
	// carrying Niji7-only defaults into a synthetic prior v5.1 snapshot.
	frozen.Parameters, err = ycapi.ValidateMediaContractParams(contract.ID, map[string]any{"prompt": original.Parameters["prompt"], "bot_type": "MID_JOURNEY", "version": "5.1", "quality": "2"}, nil)
	require.NoError(t, err)
	frozen.Parameters["bot_type"] = original.Parameters["bot_type"]
	// Bind the recomposed synthetic layout just as the current quote does.
	// The engine/version rule must reject it, not an unrelated stale hash.
	frozen.NativeSpecificationSHA256 = service.MediaGenerationDigest([]any{
		"native-quote-semantics-v1", service.MediaGenerationDigest(contract), template.SupplierLane,
		frozen.Parameters, frozen.Facts, frozen.CostCNY, frozen.VendorCost,
	})
	frozen.DryRunSHA256 = service.MediaGenerationDigest(map[string]any{"synthetic_prior_guard_layout": true, "params": frozen.Parameters})
	nativeBytes, err := common.Marshal(frozen.Parameters)
	require.NoError(t, err)
	frozenBytes, err := common.Marshal(frozen)
	require.NoError(t, err)
	prior := template
	prior.QuoteID, prior.OperationKey = "", ""
	prior.ClientOpID, prior.RequestSHA256 = original.ClientOperationID, service.MediaGenerationRequestDigest(original)
	prior.NativeParamsJSON, prior.UsageFactsJSON = model.LongText(nativeBytes), model.LongText(frozenBytes)
	prior.ExpiresAt = time.Now().Add(time.Hour).Unix()
	prior.TaskDBID, prior.TaskID, prior.BoundAt, prior.CreatedAt, prior.UpdatedAt = 0, "", 0, 0, 0
	store := model.MediaGenerationQuoteStore{DB: f.db}
	stored, err := store.SaveQuote(t.Context(), &prior)
	require.NoError(t, err)
	require.Equal(t, template.PluginSourceHash, stored.PluginSourceHash)
	require.Equal(t, template.ChannelConfigHash, stored.ChannelConfigHash)
	require.Equal(t, original.ClientOperationID, stored.ClientOpID)
	beforePrior := *stored
	beforeCalls := counters()
	for _, route := range []string{"cached-quote", "unaccepted-submit"} {
		body, path := originalBody, "/v1/media-v2/quotes"
		if route == "unaccepted-submit" {
			path = "/v1/media-v2/tasks"
			body, err = common.Marshal(map[string]any{"quote_id": stored.QuoteID, "client_operation_id": original.ClientOperationID, "request_sha256": stored.RequestSHA256})
			require.NoError(t, err)
		}
		rejected := f.request(t, http.MethodPost, path, string(body), "h3routermember")
		require.Equal(t, http.StatusUnprocessableEntity, rejected.Code, rejected.Body.String())
		require.Contains(t, rejected.Body.String(), `"code":"invalid_parameters"`)
		assert.Equal(t, beforeCalls, counters())
		evidence = append(evidence, map[string]any{"phase": route, "client_operation_id": original.ClientOperationID, "quote_id": stored.QuoteID, "original_body_sha256": fmt.Sprintf("%x", sha256.Sum256(originalBody)), "request_sha256": stored.RequestSHA256, "native_params_sha256": service.MediaGenerationDigest(frozen.Parameters), "http_status": rejected.Code, "supplier_before": beforeCalls, "supplier_after": counters()})
	}
	var afterRejected model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", stored.QuoteID).Take(&afterRejected).Error)
	assert.Equal(t, beforePrior, afterRejected)
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count, "rejected cached/unaccepted selections must not start ledger or task admission")
	}
	walletAfterRejection, tokenAfterRejection := f.balance(t)
	assert.Equal(t, walletBefore, walletAfterRejection)
	assert.Equal(t, tokenBefore, tokenAfterRejection)
	// Model an already accepted original operation with the normal quote-store
	// bind and synthetic wallet transaction. No provider invocation is made.
	fundingID := "synthetic-mj-accepted-" + uuid.NewString()
	require.NoError(t, model.PrepareWalletFundingRequest(actor.UserID, fundingID, "relay", contract.ID, stored.ChannelID))
	task := model.Task{TaskID: "synthetic-mj-task-" + uuid.NewString(), Platform: "ycapi", UserId: actor.UserID, Group: "default", ChannelId: stored.ChannelID, Quota: int(stored.ReserveQuota), Status: model.TaskStatusInProgress, Progress: "25%", CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix(), Properties: model.Properties{OriginModelName: contract.ID, UpstreamModelName: contract.NativeID}, PrivateData: model.TaskPrivateData{UpstreamTaskID: "synthetic-mj-already-accepted", BillingSource: "wallet", FundingRequestId: fundingID, TokenId: actor.TokenID, Execution: &model.TaskExecutionSnapshot{ModelConfigVersion: version, RequestID: fundingID, RequestPath: "/v1/media-v2/tasks"}}}
	require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
		if e := tx.Create(&task).Error; e != nil {
			return e
		}
		if e := store.BindQuoteToTaskTx(t.Context(), tx, service.MediaGenerationBinding(stored), task.ID, task.TaskID); e != nil {
			return e
		}
		_, e := model.ApplyWalletFundingTargetWithTx(tx, actor.UserID, fundingID, "relay", int(stored.ReserveQuota), true)
		return e
	}))
	var acceptedBefore model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", stored.QuoteID).Take(&acceptedBefore).Error)
	taskBefore := f.task(t, task.TaskID)
	var fundingBefore []model.WalletFundingRequest
	var eventsBefore []model.WalletFundingEvent
	require.NoError(t, f.db.Order("id").Find(&fundingBefore).Error)
	require.NoError(t, f.db.Order("id").Find(&eventsBefore).Error)
	require.Len(t, fundingBefore, 1)
	require.Len(t, eventsBefore, 1)
	acceptedWallet, acceptedToken := f.balance(t)
	submitBody, err := common.Marshal(map[string]any{"quote_id": stored.QuoteID, "client_operation_id": original.ClientOperationID, "request_sha256": stored.RequestSHA256})
	require.NoError(t, err)
	for _, read := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/media-v2/operations/" + original.ClientOperationID, ""},
		{http.MethodGet, "/v1/media-v2/tasks/" + task.TaskID, ""},
		{http.MethodPost, "/v1/media-v2/quotes", string(originalBody)},
		{http.MethodPost, "/v1/media-v2/tasks", string(submitBody)},
	} {
		recovered := f.request(t, read.method, read.path, read.body, "h3routermember")
		require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
		if read.path == "/v1/media-v2/tasks" {
			require.Contains(t, recovered.Body.String(), `"replayed":true`)
		}
		evidence = append(evidence, map[string]any{"phase": "accepted-receipt-first", "method": read.method, "path": read.path, "client_operation_id": original.ClientOperationID, "quote_id": stored.QuoteID, "task_id": task.TaskID, "request_sha256": stored.RequestSHA256, "http_status": recovered.Code, "supplier_before": beforeCalls, "supplier_after": counters()})
	}
	var acceptedAfter model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", stored.QuoteID).Take(&acceptedAfter).Error)
	assert.Equal(t, acceptedBefore, acceptedAfter)
	assert.Equal(t, taskBefore, f.task(t, task.TaskID))
	var fundingAfter []model.WalletFundingRequest
	var eventsAfter []model.WalletFundingEvent
	require.NoError(t, f.db.Order("id").Find(&fundingAfter).Error)
	require.NoError(t, f.db.Order("id").Find(&eventsAfter).Error)
	assert.Equal(t, fundingBefore, fundingAfter)
	assert.Equal(t, eventsBefore, eventsAfter)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, acceptedWallet, afterWallet)
	assert.Equal(t, acceptedToken, afterToken)
	assert.Equal(t, beforeCalls, counters())
	for _, row := range evidence {
		data, e := common.Marshal(row)
		require.NoError(t, e)
		t.Logf("MJ_HTTP_ADMISSION_FIXTURE %s", data)
	}
}

func TestMediaGenerationV2CapturedOldContractReceiptAfterRefresh(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	data, err := os.ReadFile("testdata/yc-replica-old-omni-96d99485.json")
	require.NoError(t, err)
	var capture struct {
		SourceCommit       string                         `json:"source_commit"`
		SourceFileSHA      string                         `json:"source_file_sha256"`
		ContractRaw        string                         `json:"contract_raw"`
		ContractRawSHA     string                         `json:"contract_raw_sha256"`
		Request            service.MediaGenerationRequest `json:"request"`
		RequestSHA         string                         `json:"request_sha256"`
		NativeParameters   map[string]any                 `json:"native_parameters"`
		NativeParameterSHA string                         `json:"native_parameters_sha256"`
		TaskID             string                         `json:"task_id"`
		FundingRequestID   string                         `json:"funding_request_id"`
		ReserveQuota       int                            `json:"synthetic_reserve_quota"`
	}
	require.NoError(t, common.Unmarshal(data, &capture))
	require.Equal(t, "96d99485cacde8aba3f7d55794cfe28d364d3086", capture.SourceCommit)
	require.Equal(t, "a540c38073040ed094db89da758d52808b8137f75783a445d0425c31ad65d9cf", capture.SourceFileSHA)
	require.Equal(t, capture.ContractRawSHA, fmt.Sprintf("%x", sha256.Sum256([]byte(capture.ContractRaw))))
	var oldContract ycapi.MediaContract
	require.NoError(t, common.UnmarshalJsonStr(capture.ContractRaw, &oldContract))
	currentContract, ok := ycapi.LookupMediaContract(oldContract.ID)
	require.True(t, ok)
	require.Equal(t, 3, *oldContract.Parameters["videos"].MaxItems)
	require.Equal(t, 3, *currentContract.Parameters["videos"].MaxItems, "the current upstream contract restores up to three source videos")
	require.NotEqual(t, service.MediaGenerationDigest(oldContract), service.MediaGenerationDigest(currentContract))
	require.Equal(t, capture.RequestSHA, service.MediaGenerationRequestDigest(capture.Request), "the prior request digest is fixed, not rewritten for the new schema")
	native, err := common.Marshal(capture.NativeParameters)
	require.NoError(t, err)
	require.Equal(t, capture.NativeParameterSHA, fmt.Sprintf("%x", sha256.Sum256(native)))
	releasedContract := previousNativeMediaContract(t, oldContract.ID)
	require.Equal(t, 1, *releasedContract.Parameters["videos"].MaxItems, "the previously released admission stays frozen")
	_, err = ycapi.ValidateMediaContractParamsFor(releasedContract, capture.NativeParameters, nil)
	require.ErrorContains(t, err, "too many source assets", "the old released contract does not acquire current limits")
	_, err = ycapi.ValidateMediaContractParams(currentContract.ID, capture.NativeParameters, nil)
	require.ErrorContains(t, err, "verified source asset metadata", "restored two-video support still requires trusted uploads")
	four := maps.Clone(capture.NativeParameters)
	four["videos"] = append(append([]any{}, capture.NativeParameters["videos"].([]any)...), capture.NativeParameters["videos"].([]any)...)
	_, err = ycapi.ValidateMediaContractParams(currentContract.ID, four, nil)
	require.ErrorContains(t, err, "too many source assets", "current support still rejects four inputs")
	single := maps.Clone(capture.NativeParameters)
	single["videos"] = capture.NativeParameters["videos"].([]any)[:1]
	_, err = ycapi.ValidateMediaContractParams(currentContract.ID, single, nil)
	require.ErrorContains(t, err, "verified source asset metadata", "current source support does not bypass trusted upload metadata")
	require.Error(t, ycapi.ValidateMediaRuntimeQuantity(currentContract, capture.Request.Parameters), "new video batches are not execution qualified")
	// The older96d layout is an accepted-record fixture, not a third contract
	// admitted for fresh requests by this bounded DF/current registry.
	_, registered := ycapi.ResolveMediaContract(oldContract.ID, service.MediaGenerationDigest(oldContract))
	require.False(t, registered)
	previousContract := previousNativeMediaContract(t, oldContract.ID)
	source, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	base := "https://ycapi.token6688.com"
	channel := model.Channel{Id: 981, Type: constant.ChannelTypeTaskPlugin, Key: "synthetic-replica-b016-provider", Name: "Synthetic old-layout receipt", Models: oldContract.ID, Group: "default", Status: common.ChannelStatusEnabled, BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, channel.Insert())
	model.InitChannelCache()
	snapshot, err := model.GetModelConfigurationSnapshot(oldContract.ID)
	require.NoError(t, err)
	definition := snapshot.Entries[0].Definition
	definition.Kind, definition.Enabled, definition.DisplayName = "video", true, oldContract.Name
	definition.Source, definition.Parameters = "synthetic released DF admission plus accepted96d layout; not old-binary or paid evidence", nil
	definition.Routes = []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: oldContract.ID, Enabled: true}}
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("synthetic-old-layout", 0.2 / 7.3)`}
	definition.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: previousContract.NativeID + "@fixture:only", Intents: ycapi.MediaContractIntents(previousContract), ContractSHA256: service.MediaGenerationDigest(previousContract), QualificationSHA256: service.MediaGenerationDigest("synthetic-released-DF-admission"), CheckedAt: "2026-12-17"}
	unsupportedFresh := definition
	unsupportedBinding := *definition.MediaExecution
	unsupportedBinding.ContractSHA256 = service.MediaGenerationDigest(oldContract)
	unsupportedFresh.MediaExecution = &unsupportedBinding
	require.Error(t, model.ValidateModelMediaExecutionConfiguration(unsupportedFresh), "accepted96d receipts do not authorize new96d contract drafts")
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition))
	snapshot, err = model.GetModelConfigurationSnapshot(oldContract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{oldContract.ID}, ""))
	frozen := service.MediaGenerationFrozen{Request: capture.Request, Parameters: capture.NativeParameters, Facts: map[string]any{"seconds": float64(3), "input_video_seconds": float64(6), "intent": "reference", "spec": "media-v2"}, CostCNY: "0.02", DryRunSHA256: service.MediaGenerationDigest("synthetic-old-layout-no-vendor-call")}
	frozenBytes, err := common.Marshal(frozen)
	require.NoError(t, err)
	quote := model.MediaGenerationQuote{UserID: 792, TokenID: 792, OwnerDigest: common.GenerateHMAC("media-generation-owner:h3routermember"), ClientOpID: capture.Request.ClientOperationID, RequestSHA256: capture.RequestSHA, MaterialSHA256: service.MediaGenerationDigest(capture.Request.Assets), Model: oldContract.ID, Kind: "video", ChannelID: channel.Id, UsingGroup: "default", CredentialDigest: common.GenerateHMAC("media-v2-key:" + channel.Key), ChannelConfigHash: service.MediaGenerationDigest("synthetic-old-route-b016"), ModelConfigVersion: capture.Request.ModelVersion, PricingVersion: service.MediaGenerationDigest("synthetic-old-price-b016"), PluginKey: "ycapi", PluginVersion: "1.0.4", PluginSourceHash: service.MediaGenerationDigest("synthetic-old-plugin-b016"), SupplierLane: definition.MediaExecution.LaneID, NativeParamsJSON: model.LongText(native), UsageFactsJSON: model.LongText(frozenBytes), CostCNY: "0.02", RetailCNY: "0.2000054", ReserveQuota: int64(capture.ReserveQuota), ExpiresAt: time.Now().Add(time.Hour).Unix()}
	store := model.MediaGenerationQuoteStore{DB: f.db}
	stored, err := store.SaveQuote(t.Context(), &quote)
	require.NoError(t, err)
	require.NoError(t, model.PrepareWalletFundingRequest(792, capture.FundingRequestID, "relay", oldContract.ID, channel.Id))
	task := model.Task{TaskID: capture.TaskID, Platform: "ycapi", UserId: 792, Group: "default", ChannelId: channel.Id, Quota: capture.ReserveQuota, Status: model.TaskStatusInProgress, Progress: "25%", CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix(), Properties: model.Properties{OriginModelName: oldContract.ID, UpstreamModelName: oldContract.NativeID}, PrivateData: model.TaskPrivateData{Key: channel.Key, UpstreamTaskID: "synthetic-accepted-before-contract-refresh", BillingSource: "wallet", FundingRequestId: capture.FundingRequestID, TokenId: 792, Execution: &model.TaskExecutionSnapshot{ModelConfigVersion: capture.Request.ModelVersion, RequestID: capture.FundingRequestID, RequestPath: "/v1/media-v2/tasks"}}}
	require.NoError(t, f.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		if err := store.BindQuoteToTaskTx(t.Context(), tx, service.MediaGenerationBinding(stored), task.ID, task.TaskID); err != nil {
			return err
		}
		_, err := model.ApplyWalletFundingTargetWithTx(tx, 792, capture.FundingRequestID, "relay", capture.ReserveQuota, true)
		return err
	}))
	var beforeQuote model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", stored.QuoteID).Take(&beforeQuote).Error)
	beforeTask := f.task(t, task.TaskID)
	walletBefore, tokenBefore := f.balance(t)
	var beforeFunding []model.WalletFundingRequest
	var beforeEvents []model.WalletFundingEvent
	require.NoError(t, f.db.Order("id").Find(&beforeFunding).Error)
	require.NoError(t, f.db.Order("id").Find(&beforeEvents).Error)
	require.Len(t, beforeFunding, 1)
	require.Len(t, beforeEvents, 1)
	// Publish DF->current through normal CAS while an older96d accepted receipt
	// exists. Neither publication nor the bounded registry may rewrite its
	// original request, quote, task or wallet target.
	snapshot, err = model.GetModelConfigurationSnapshot(oldContract.ID)
	require.NoError(t, err)
	definition = snapshot.Entries[0].Definition
	definition.MediaExecution.ContractSHA256 = service.MediaGenerationDigest(currentContract)
	definition.MediaExecution.Intents = ycapi.MediaContractIntents(currentContract)
	definition.MediaExecution.QualificationSHA256 = service.MediaGenerationDigest("synthetic-new-b016-contract")
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition))
	snapshot, err = model.GetModelConfigurationSnapshot(oldContract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{oldContract.ID}, ""))
	records, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	require.NotEqual(t, capture.Request.ModelVersion, model.ModelExecutionConfigurationVersion(oldContract.ID, records[oldContract.ID]))
	var outbound atomic.Int64
	client, previous := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("captured-receipt recovery forbids outbound %s", request.Method)
	})
	t.Cleanup(func() { client.Transport = previous })
	operation := f.request(t, http.MethodGet, "/v1/media-v2/operations/"+capture.Request.ClientOperationID, "", "h3routermember")
	require.Equal(t, http.StatusOK, operation.Code, operation.Body.String())
	var receipt map[string]any
	require.NoError(t, common.Unmarshal(operation.Body.Bytes(), &receipt))
	oldQuote := receipt["data"].(map[string]any)["quote"].(map[string]any)
	assert.Equal(t, capture.RequestSHA, oldQuote["request_sha256"])
	assert.Equal(t, capture.Request.ModelVersion, oldQuote["model_version"])
	assert.Len(t, oldQuote["assets"].(map[string]any)["videos"], 2)
	assert.EqualValues(t, 2, oldQuote["parameters"].(map[string]any)["count"])
	status := f.request(t, http.MethodGet, "/v1/media-v2/tasks/"+capture.TaskID, "", "h3routermember")
	require.Equal(t, http.StatusOK, status.Code, status.Body.String())
	require.Contains(t, status.Body.String(), capture.TaskID)
	requestBytes, err := common.Marshal(capture.Request)
	require.NoError(t, err)
	originalQuote := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(requestBytes), "h3routermember")
	require.Equal(t, http.StatusOK, originalQuote.Code, originalQuote.Body.String())
	require.Contains(t, originalQuote.Body.String(), stored.QuoteID)
	confirmed := httptest.NewRequest(http.MethodPost, "/v1/media-v2/quotes", bytes.NewReader(requestBytes))
	confirmed.Header.Set("Content-Type", "application/json")
	confirmed.Header.Set("Authorization", "Bearer sk-h3routermember")
	confirmed.Header.Set("X-Yunshu-Media-Requote", "1")
	confirmedReceipt := httptest.NewRecorder()
	f.engine.ServeHTTP(confirmedReceipt, confirmed)
	require.Equal(t, http.StatusOK, confirmedReceipt.Code, confirmedReceipt.Body.String())
	require.Contains(t, confirmedReceipt.Body.String(), stored.QuoteID, "explicit confirmation cannot reprice or recreate an accepted original UUID")
	submit, err := common.Marshal(map[string]any{"quote_id": stored.QuoteID, "client_operation_id": capture.Request.ClientOperationID, "request_sha256": capture.RequestSHA})
	require.NoError(t, err)
	for range 2 {
		recovery := f.request(t, http.MethodPost, "/v1/media-v2/tasks", string(submit), "h3routermember")
		require.Equal(t, http.StatusOK, recovery.Code, recovery.Body.String())
		require.Contains(t, recovery.Body.String(), `"replayed":true`)
		require.Contains(t, recovery.Body.String(), capture.TaskID)
	}
	wrongDigest, err := common.Marshal(map[string]any{"quote_id": stored.QuoteID, "client_operation_id": capture.Request.ClientOperationID, "request_sha256": strings.Repeat("0", 64)})
	require.NoError(t, err)
	rejected := f.request(t, http.MethodPost, "/v1/media-v2/tasks", string(wrongDigest), "h3routermember")
	assert.Equal(t, http.StatusConflict, rejected.Code, "receipt-first must still reject an incorrect original request digest")
	var afterQuote model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", stored.QuoteID).Take(&afterQuote).Error)
	assert.Equal(t, beforeQuote, afterQuote)
	assert.Equal(t, beforeTask, f.task(t, task.TaskID))
	var afterFunding []model.WalletFundingRequest
	var afterEvents []model.WalletFundingEvent
	require.NoError(t, f.db.Order("id").Find(&afterFunding).Error)
	require.NoError(t, f.db.Order("id").Find(&afterEvents).Error)
	assert.Equal(t, beforeFunding, afterFunding)
	assert.Equal(t, beforeEvents, afterEvents)
	walletAfter, tokenAfter := f.balance(t)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
	assert.Zero(t, outbound.Load())
	for _, table := range []any{&model.Task{}, &model.MediaGenerationQuote{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.EqualValues(t, 1, count)
	}
	t.Logf("new75 Go read synthetic96d contract/layout sha=%s request=%s native=%s; not an old-binary or paid receipt", capture.ContractRawSHA, capture.RequestSHA, capture.NativeParameterSHA)
}

func TestMediaGenerationV2AssetReceiptPersistenceBounds(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureTables(t, f)
	// These are trusted synthetic metadata records only. Real bytes, streaming
	// uploads, probing and supplier multipart forwarding are tested separately.
	original := model.MediaGenerationAsset{UserID: 792, TokenID: 792, OwnerDigest: strings.Repeat("a", 64),
		Model: "ycapi-minimax-h3-image", ClientAssetID: uuid.NewString(), State: "ready", Kind: "image", MIMEType: "image/png",
		Bytes: (50 << 20) + 1, SHA256: strings.Repeat("b", 64), ObjectKey: "synthetic-metadata-no-file-" + uuid.NewString(), Width: 2, Height: 2, Format: "png"}
	first, err := model.InsertMediaGenerationAsset(f.db, original)
	require.NoError(t, err)
	require.NotEmpty(t, first.ID)
	assert.Equal(t, original.Bytes, first.Bytes)
	replayed, err := model.InsertMediaGenerationAsset(f.db, original)
	require.NoError(t, err)
	assert.Equal(t, first.ID, replayed.ID, "original upload UUID must resolve its immutable receipt")
	changed := original
	changed.Bytes++
	_, err = model.InsertMediaGenerationAsset(f.db, changed)
	assert.ErrorIs(t, err, model.ErrMediaGenerationAssetConflict)
	maximum := original
	maximum.ClientAssetID = uuid.NewString()
	maximum.Bytes = model.MaxMediaGenerationAssetBytes
	storedMaximum, err := model.InsertMediaGenerationAsset(f.db, maximum)
	require.NoError(t, err)
	assert.EqualValues(t, 1<<30, storedMaximum.Bytes)
	tooLarge := original
	tooLarge.ClientAssetID = uuid.NewString()
	tooLarge.Bytes = (1 << 30) + 1
	_, err = model.InsertMediaGenerationAsset(f.db, tooLarge)
	assert.ErrorIs(t, err, model.ErrMediaGenerationQuoteInvalid)
	var count int64
	require.NoError(t, f.db.Model(&model.MediaGenerationAsset{}).Count(&count).Error)
	assert.EqualValues(t, 2, count, "same UUID and rejected metadata cannot multiply stored rows")
}

func TestMediaGenerationV2UnqualifiedVideoBatchBeforeSupplierEffects(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("ycapi-magi-2")
	require.True(t, ok)
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract})
	parameters := map[string]any{"mode": "text-to-video", "count": float64(2), "duration": "5", "resolution": "1080p", "prompt": "New synthetic batch boundary"}
	_, err = ycapi.ValidateMediaContractParams(contract.ID, parameters, nil)
	require.NoError(t, err, "native max50 is preserved as declaration, separately from one-output execution qualification")
	require.Error(t, ycapi.ValidateMediaRuntimeQuantity(contract, parameters))
	records, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	request := service.MediaGenerationRequest{ClientOperationID: "31694f92-7347-4614-acbc-b495c9834bc4", Model: contract.ID, ModelVersion: model.ModelExecutionConfigurationVersion(contract.ID, records[contract.ID]), Intent: ycapi.MediaIntentText, Parameters: parameters, Assets: map[string][]string{}}
	encoded, err := common.Marshal(request)
	require.NoError(t, err)
	var outbound atomic.Int64
	client, previous := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("batch boundary blocks supplier file/estimate/invoke %s", request.URL.Path)
	})
	t.Cleanup(func() { client.Transport = previous })
	walletBefore, tokenBefore := f.balance(t)
	response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(encoded), "h3routermember")
	require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":"invalid_parameters"`)
	assert.Zero(t, outbound.Load())
	for _, table := range []any{&model.Task{}, &model.MediaGenerationQuote{}, &model.MediaGenerationUpload{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count)
	}
	walletAfter, tokenAfter := f.balance(t)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
}

// The exported catalog is the normal handler's original response bytes. Its
// local lane/qualification/tariff bindings must never be mistaken for upstream
// paid qualification, production configuration or an audio-model inventory.
func TestMediaGenerationV2NativeCatalogProjectionAndMatrix(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	source, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contracts, err := ycapi.MediaContracts()
	require.NoError(t, err)
	require.Len(t, contracts, 75)
	var outbound atomic.Int64
	client, oldTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("static native catalog denies outbound %s %s", request.Method, request.URL.Host)
	})
	t.Cleanup(func() { client.Transport = oldTransport })
	walletBefore, tokenBefore := f.balance(t)
	names := publishSyntheticNativeMediaContracts(t, contracts)
	catalog, matrix := nativeMediaFixtureProjection(t, f, contracts)
	require.Len(t, names, 75)
	selectable := []string{}
	for _, contract := range contracts {
		if contract.Available && len(ycapi.MediaContractIntents(contract)) > 0 {
			selectable = append(selectable, contract.ID)
		}
	}
	require.NotEmpty(t, selectable)
	// Normal token restrictions and publication changes must affect the actual
	// handler, rather than being simulated by editing the exported JSON.
	chosen := selectable[0]
	require.NoError(t, f.db.Model(&model.Token{}).Where("id = ?", 792).Updates(map[string]any{"model_limits_enabled": true, "model_limits": chosen}).Error)
	limited := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, limited.Code, limited.Body.String())
	var tokenView struct {
		Data struct {
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(limited.Body.Bytes(), &tokenView))
	require.Len(t, tokenView.Data.Models, 1)
	assert.Equal(t, chosen, tokenView.Data.Models[0].ID)
	require.NoError(t, f.db.Model(&model.Token{}).Where("id = ?", 792).Updates(map[string]any{"model_limits_enabled": false, "model_limits": ""}).Error)
	snapshot, err := model.GetModelConfigurationSnapshot(chosen)
	require.NoError(t, err)
	original := snapshot.Entries[0].Definition
	for _, gate := range []string{"disabled", "contract_mismatch", "task_price_missing"} {
		t.Run(gate, func(t *testing.T) {
			current, err := model.GetModelConfigurationSnapshot(chosen)
			require.NoError(t, err)
			definition := current.Entries[0].Definition
			switch gate {
			case "disabled":
				definition.Enabled = false
			case "contract_mismatch":
				binding := *definition.MediaExecution
				binding.ContractSHA256 = strings.Repeat("b", 64)
				definition.MediaExecution = &binding
			case "task_price_missing":
				definition.Pricing = model.PricingValues{"ModelPrice": 0.2, "billing_setting.billing_mode": "ratio"}
			}
			if gate == "contract_mismatch" {
				require.Error(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, definition), "normal drafts cannot introduce an unknown contract")
				// Separately model an invalid pre-existing published option. The
				// normal handler must still filter it; no invalid draft is saved.
				common.OptionMapRWMutex.RLock()
				previousOption, exists := common.OptionMap[model.ModelConfigurationKey]
				common.OptionMapRWMutex.RUnlock()
				require.True(t, exists)
				var document model.ModelConfigurationDocument
				require.NoError(t, common.UnmarshalJsonStr(previousOption, &document))
				record := document.Published[chosen]
				record.Definition = definition
				document.Published[chosen] = record
				invalidOption, e := common.Marshal(document)
				require.NoError(t, e)
				common.OptionMapRWMutex.Lock()
				common.OptionMap[model.ModelConfigurationKey] = string(invalidOption)
				common.OptionMapRWMutex.Unlock()
				defer func() {
					common.OptionMapRWMutex.Lock()
					common.OptionMap[model.ModelConfigurationKey] = previousOption
					common.OptionMapRWMutex.Unlock()
				}()
			} else {
				require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, definition))
				current, err = model.GetModelConfigurationSnapshot(chosen)
				require.NoError(t, err)
				require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{chosen}, ""))
			}
			response := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var result struct {
				Data struct {
					Models []struct {
						ID string `json:"id"`
					} `json:"models"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			assert.Len(t, result.Data.Models, len(selectable)-1)
			assert.False(t, slices.ContainsFunc(result.Data.Models, func(row struct {
				ID string `json:"id"`
			}) bool {
				return row.ID == chosen
			}))
			if gate == "contract_mismatch" {
				return // The exact original option is restored by the defer above.
			}
			current, err = model.GetModelConfigurationSnapshot(chosen)
			require.NoError(t, err)
			require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, original))
			current, err = model.GetModelConfigurationSnapshot(chosen)
			require.NoError(t, err)
			require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{chosen}, ""))
		})
	}
	t.Run("retail_policy_old_dashboard_omission_and_explicit_revocation", func(t *testing.T) {
		name := "ycapi-gpt-image-2.6-flare"
		contract, ok := ycapi.LookupMediaContract(name)
		require.True(t, ok)
		normalized, err := ycapi.ValidateMediaContractParams(name, map[string]any{"mode": "text-to-image", "prompt": "Local synthetic configuration preservation"}, nil)
		require.NoError(t, err)
		specification := service.MediaGenerationRetailSpecificationSHA(contract, normalized, map[string]any{"image_count": float64(1), "spec": "media-v2", "intent": "text"}, nil)
		require.NotEmpty(t, specification)
		current, err := model.GetModelConfigurationSnapshot(name)
		require.NoError(t, err)
		definition := current.Entries[0].Definition
		binding := definition.MediaExecution
		expression, ok := definition.Pricing["billing_setting.billing_expr"].(string)
		require.True(t, ok)
		policy := &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "official_cap", ExpressionSHA256: billingexpr.ExprHashString(expression),
			LaneID: binding.LaneID, ContractSHA256: binding.ContractSHA256, QualificationSHA256: binding.QualificationSHA256,
			EvidenceSHA256: service.MediaGenerationDigest("synthetic-policy-preservation-only"), CheckedAt: "2026-11-27",
			Rules: []model.ModelMediaRetailPolicyRule{{SpecificationSHA256: specification, OfficialTotalCNY: "0.2", OfficialModel: contract.NativeID, SourceURL: "https://example.com/official-prices"}}}
		for _, action := range []string{"save", "omit_execution", "omit_nested_policy", "explicit_disabled"} {
			current, err = model.GetModelConfigurationSnapshot(name)
			require.NoError(t, err)
			definition = current.Entries[0].Definition
			expected := policy
			switch action {
			case "save":
				definition.MediaExecution.RetailPolicy = policy
			case "omit_execution":
				definition.MediaExecution = nil
			case "omit_nested_policy":
				definition.MediaExecution.RetailPolicy = nil
			case "explicit_disabled":
				expected = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "disabled"}
				definition.MediaExecution.RetailPolicy = expected
			}
			require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, definition), action)
			current, err = model.GetModelConfigurationSnapshot(name)
			require.NoError(t, err)
			require.NotNil(t, current.Entries[0].Draft)
			require.Equal(t, expected, current.Entries[0].Draft.Definition.MediaExecution.RetailPolicy, action)
			require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{name}, ""), action)
			persisted, err := model.GetModelConfigurationSnapshot(name)
			require.NoError(t, err)
			assert.Equal(t, expected, persisted.Entries[0].Definition.MediaExecution.RetailPolicy, "normal JSON draft/publish persistence: %s", action)
		}
	})
	// Bind any exported versions to the final normal-published test state, which
	// now includes the explicit policy revocation instead of its former absence.
	catalog, matrix = nativeMediaFixtureProjection(t, f, contracts)
	walletAfter, tokenAfter := f.balance(t)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
	assert.Zero(t, outbound.Load(), "catalog projection must not contact suppliers")
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count, "static catalog cannot create tasks or wallet events")
	}
	matrix["verified_catalog_gates"] = []string{"token_model_limit", "disabled", "contract_mismatch", "task_price_missing"}
	matrix["retail_policy_persistence"] = []string{"normal_draft_publish", "old_execution_omission_preserved", "old_nested_policy_omission_preserved", "explicit_disabled_revoked"}
	matrix["outbound_requests"] = outbound.Load()
	if output := os.Getenv("YC_NATIVE_MEDIA_STATIC_OUTPUT"); output != "" {
		require.False(t, t.Failed(), "failed checks cannot export a successful static fixture")
		writeNativeMediaProjection(t, output, catalog, matrix)
	}
}

func nativeMediaFixtureProjection(t *testing.T, f *h3RouterFixture, contracts []ycapi.MediaContract) ([]byte, map[string]any) {
	t.Helper()
	response := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Success bool `json:"success"`
		Data    struct {
			Models       []map[string]any `json:"models"`
			Capabilities map[string]any   `json:"capabilities"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	for _, private := range []string{"\"lane_id\"", "\"qualification_sha256\"", "\"contract_sha256\"", "synthetic-v2-provider-"} {
		assert.NotContains(t, response.Body.String(), private, "public catalog must not expose execution credentials or qualification bindings")
	}
	public := map[string]map[string]any{}
	for _, row := range payload.Data.Models {
		id, ok := row["id"].(string)
		require.True(t, ok)
		require.NotContains(t, public, id)
		public[id] = row
	}
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	plugin, ok := jsplugin.DefaultRegistry.Get("ycapi")
	require.True(t, ok)
	kinds := map[string]int{"image": 0, "video": 0, "audio": 0}
	availability := map[string]int{"available": 0, "unavailable": 0}
	rows := make([]map[string]any, 0, len(contracts))
	for _, contract := range contracts {
		kinds[contract.Kind]++
		if contract.Available {
			availability["available"]++
		} else {
			availability["unavailable"]++
		}
		record, bound := published[contract.ID]
		require.True(t, bound, contract.ID)
		schema, _ := plugin.Meta.UsageForModels(contract.ID)
		expression, _, priced := billing_setting.ResolveTaskBillingExpr("ycapi", contract.ID, contract.ID)
		require.True(t, priced, contract.ID)
		require.True(t, billing_setting.TaskExprCompatible(expression, schema), contract.ID)
		visible, present := public[contract.ID]
		unavailable := []map[string]any{}
		for name, parameter := range contract.Parameters {
			for _, option := range parameter.Options {
				if option.Available != nil && !*option.Available {
					unavailable = append(unavailable, map[string]any{"field": name, "value": option.Value})
				}
			}
		}
		row := map[string]any{"id": contract.ID, "name": contract.Name, "kind": contract.Kind,
			"source_available": contract.Available, "catalog_visible": present, "synthetic_only": true,
			"real_paid_qualification": false, "production_activated": false, "supplier_runtime_tested": false,
			"generation_tested_by_static_projection": false,
			"source_contract_sha256":                 service.MediaGenerationDigest(contract), "declared_intents": ycapi.MediaContractIntents(contract),
			"explicitly_unavailable_options": unavailable, "execution": record.Definition.MediaExecution,
			"billing": map[string]any{"expression": expression, "schema": schema, "compatible": true, "kind": "synthetic-test-tariff-not-real-price"}}
		selectableModes := []any{}
		for _, value := range contract.Parameters["mode"].Enum {
			if !slices.ContainsFunc(unavailable, func(option map[string]any) bool { return option["field"] == "mode" && option["value"] == value }) {
				selectableModes = append(selectableModes, value)
			}
		}
		row["native_modes"] = map[string]any{"declared": contract.Parameters["mode"].Enum, "selectable": selectableModes}
		if contract.Available && record.Definition.Enabled {
			require.True(t, present, contract.ID)
			assert.Equal(t, contract.Kind, visible["kind"])
			projectedSchema := visible["parameters_schema"].(map[string]any)
			properties := projectedSchema["properties"].(map[string]any)
			if contract.Kind == "video" {
				if _, declared := contract.Parameters["count"]; declared {
					countField, exists := properties["count"].(map[string]any)
					require.True(t, exists, contract.ID)
					assert.EqualValues(t, 1, countField["maximum"], "video batch metering is not qualified")
				} else {
					assert.NotContains(t, properties, "count", "a fixed single-source processor must not gain an invented batch control")
				}
				row["qualified_count_maximum"], row["video_batch_qualified"] = 1, false
			}
			unsupported := ycapi.MediaTransportUnsupportedFields(contract)
			unavailableFields, _ := projectedSchema["x-media-unavailable-fields"].(map[string]any)
			assert.Len(t, unavailableFields, len(unsupported), contract.ID)
			for name, parameter := range contract.Parameters {
				if reason, blocked := unsupported[name]; blocked {
					assert.NotContains(t, properties, name, "a non-integrated material transport cannot become an executable control")
					unavailableField, exists := unavailableFields[name].(map[string]any)
					require.True(t, exists, "%s.%s pending transport is explicit", contract.ID, name)
					assert.Equal(t, reason, unavailableField["reason"])
					native, e := common.Marshal(parameter.Native)
					require.NoError(t, e)
					projected, e := common.Marshal(unavailableField["native_contract"])
					require.NoError(t, e)
					assert.JSONEq(t, string(native), string(projected), "pending native metadata remains lossless")
					continue
				}
				field, exists := properties[name].(map[string]any)
				require.True(t, exists, "%s.%s", contract.ID, name)
				native, err := common.Marshal(parameter.Native)
				require.NoError(t, err)
				projected, err := common.Marshal(field["x-ycapi-contract"])
				require.NoError(t, err)
				assert.JSONEq(t, string(native), string(projected), "%s.%s native metadata must survive the real handler", contract.ID, name)
				for _, option := range parameter.Options {
					if option.Available != nil && !*option.Available {
						choices, _ := field["enum"].([]any)
						assert.NotContains(t, choices, option.Value, "%s.%s must not offer an unavailable choice", contract.ID, name)
					}
				}
			}
			fields, err := ycapi.AssetFields(contract)
			require.NoError(t, err)
			actualFields := visible["asset_fields"].([]any)
			require.Len(t, actualFields, len(fields), contract.ID)
			for i, field := range fields {
				actual := actualFields[i].(map[string]any)
				assert.Equal(t, field.Name, actual["name"])
				assert.Equal(t, field.MediaKind, actual["media_kind"])
				assert.Equal(t, field.Shape, actual["native_shape"])
			}
			row["projected_intents"], row["asset_fields"] = visible["intents"], visible["asset_fields"]
			if contract.NativeID == "grok-imagine-video" {
				assert.Contains(t, record.Definition.MediaExecution.Intents, "transform", "fresh public extend with a video role may have an explicit synthetic binding")
				assert.Contains(t, properties["mode"].(map[string]any)["enum"], "extend")
				assert.True(t, slices.ContainsFunc(fields, func(field ycapi.MediaAssetField) bool { return field.Name == "videos" && field.MediaKind == "video" }))
			}
		} else {
			assert.False(t, present, "an unavailable source declaration cannot be offered: %s", contract.ID)
		}
		rows = append(rows, row)
	}
	assert.Equal(t, 31, kinds["image"])
	assert.Equal(t, 44, kinds["video"])
	assert.Zero(t, kinds["audio"], "decoder forward compatibility cannot invent an audio contract")
	assert.Len(t, public, availability["available"])
	for _, name := range []string{"ycapi-magi-2", "ycapi-magi-2-special"} {
		contract, exists := ycapi.LookupMediaContract(name)
		require.True(t, exists)
		if contract.Available {
			require.Contains(t, public, name)
			assert.Equal(t, "video", public[name]["kind"], "Magi declarations are video candidates only")
		} else {
			assert.NotContains(t, public, name, "an unavailable Magi declaration is not a qualification")
		}
	}
	return bytes.Clone(response.Body.Bytes()), map[string]any{"schema": 1, "scope": "yc-replica-b016cea5",
		"status": "ACTUAL_GO_SYNTHETIC_CATALOG_NOT_PAID_QUALIFICATION", "model_count": len(contracts),
		"kinds": kinds, "source_availability": availability, "capabilities": payload.Data.Capabilities,
		"plugin_version": plugin.Meta.Version, "models": rows, "conditions_source": "Fresh native75 has no top-level conditions; per-field unknown native JSON is compared losslessly"}
}

func writeNativeMediaProjection(t *testing.T, output string, catalog []byte, matrix map[string]any) {
	t.Helper()
	require.False(t, t.Failed(), "failed checks cannot export a successful static fixture")
	require.True(t, filepath.IsAbs(output), "static fixture export requires an explicit absolute output")
	require.NoError(t, os.MkdirAll(output, 0700))
	encoded, err := common.Marshal(matrix)
	require.NoError(t, err)
	files := map[string][]byte{"catalog.json": catalog, "matrix.json": encoded}
	for name, data := range files {
		file, err := os.OpenFile(filepath.Join(output, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		require.NoError(t, err, "export is immutable; select a fresh output directory")
		_, err = file.Write(data)
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}
	ready := map[string]any{"schema": 1, "mode": "actual-go-static-native-media-projection", "catalog": filepath.Join(output, "catalog.json"), "catalog_sha256": fmt.Sprintf("%x", sha256.Sum256(catalog)), "matrix": filepath.Join(output, "matrix.json"), "matrix_sha256": fmt.Sprintf("%x", sha256.Sum256(encoded)), "models": matrix["model_count"], "kinds": matrix["kinds"], "synthetic_only": true, "paid_qualification": false, "source_binding": os.Getenv("YC_NATIVE_MEDIA_SOURCE_BINDING"), "long_lived_fixture_started": false}
	data, err := common.Marshal(ready)
	require.NoError(t, err)
	file, err := os.OpenFile(filepath.Join(output, "STATIC-FIXTURES-READY.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	require.NoError(t, err)
	_, err = file.Write(data)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func TestMediaGenerationV2ActualRouterQuoteReferenceAndReceiptRecovery(t *testing.T) {
	for _, kind := range []string{"image", "video"} {
		t.Run(kind, func(t *testing.T) { testMediaGenerationV2RouterReferenceReceipt(t, kind, "") })
	}
	t.Run("single native URL image", func(t *testing.T) { testMediaGenerationV2RouterReferenceReceipt(t, "image", "single-url") })
}

func TestMediaGenerationV2AvatarMeasuredAudioQuoteOnly(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	root := t.TempDir()
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", root)
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", strconv.Itoa(50<<20))
	previousFX := operation_setting.USDExchangeRate
	operation_setting.USDExchangeRate = 7.3
	t.Cleanup(func() { operation_setting.USDExchangeRate = previousFX })
	source, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-avatar")
	require.True(t, ok)
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract})
	snapshot, err := model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	definition := snapshot.Entries[0].Definition
	definition.MediaExecution.ParameterPolicy = "reviewed_contract"
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition))
	snapshot, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{contract.ID}, ""))

	// Trusted synthetic receipts isolate quote integration from the separately
	// tested media probe. Both owned files still undergo the normal SHA reread
	// and multipart upload; no caller-supplied measurement enters the request.
	assets, nativeURLs := map[string][]string{}, map[string][]any{}
	for _, sample := range []struct{ field, kind, mime, format string }{
		{"images", "image", "image/png", "png"}, {"audios", "audio", "audio/wav", "wav"},
	} {
		data := []byte("trusted synthetic avatar source: " + sample.kind)
		key := "asset-" + uuid.NewString()
		require.NoError(t, os.WriteFile(filepath.Join(root, key), data, 0600))
		asset := model.MediaGenerationAsset{UserID: 792, TokenID: 792, OwnerDigest: common.GenerateHMAC("media-generation-owner:h3routermember"),
			Model: contract.ID, ClientAssetID: uuid.NewString(), State: "ready", Kind: sample.kind, MIMEType: sample.mime,
			Bytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), ObjectKey: key, Format: sample.format}
		if sample.kind == "image" {
			asset.Width, asset.Height = 512, 512
		} else {
			asset.DurationSeconds = 30
		}
		stored, e := model.InsertMediaGenerationAsset(f.db, asset)
		require.NoError(t, e)
		assets[sample.field] = []string{stored.ID}
		nativeURLs[sample.field] = []any{"https://assets.token6688.com/sha256/" + asset.SHA256 + "." + sample.format}
	}
	var estimates, dryRuns, uploads, balances, forbidden atomic.Int64
	var outputSeconds atomic.Int64
	outputSeconds.Store(30)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var reply map[string]any
		switch r.URL.Path {
		case "/v1/files":
			uploads.Add(1)
			if !assert.NoError(t, r.ParseMultipartForm(1<<20)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer r.MultipartForm.RemoveAll()
			file, header, e := r.FormFile("file")
			if !assert.NoError(t, e) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer file.Close()
			data, e := io.ReadAll(file)
			assert.NoError(t, e)
			reply = map[string]any{"id": "synthetic-" + header.Filename, "object": "file", "url": fmt.Sprintf("https://assets.token6688.com/sha256/%x%s", sha256.Sum256(data), filepath.Ext(header.Filename)), "content_type": header.Header.Get("Content-Type"), "bytes": len(data)}
			w.WriteHeader(http.StatusCreated)
		case "/v1/skills/balance":
			balances.Add(1)
			assert.Equal(t, http.MethodGet, r.Method)
			reply = map[string]any{"credits": map[string]any{"unit": "CREDIT", "per_usd": 7.2}}
		case "/v1/pricing-estimate", "/api/v1/model-runtime/dry-run":
			var request map[string]any
			if !assert.NoError(t, common.DecodeJson(r.Body, &request)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			params, valid := request["params"].(map[string]any)
			if !assert.True(t, valid) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.Equal(t, nativeURLs["images"], params["images"])
			assert.Equal(t, nativeURLs["audios"], params["audios"])
			assert.Equal(t, "avatar", params["mode"])
			assert.Equal(t, "std", params["quality"])
			assert.Equal(t, float64(1), params["count"])
			assert.NotContains(t, params, "seconds")
			if r.URL.Path == "/v1/pricing-estimate" {
				estimates.Add(1)
				assert.Equal(t, float64(30), params["duration"], "only the free estimate receives the verified audio meter")
				assert.Equal(t, contract.NativeID, request["model"])
				assert.Equal(t, definition.MediaExecution.LaneID, request["pinned_lane_id"])
				reply = map[string]any{"effective_total_rmb": 0.02, "required_freeze_rmb": 0.02, "billing_mode": "fixed_amount", "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": request["pinned_lane_id"], "is_delivery_head": true}}}
				if seconds := outputSeconds.Load(); seconds != 0 {
					reply["price_basis"] = map[string]any{"output_duration_sec": seconds}
				}
			} else {
				dryRuns.Add(1)
				assert.NotContains(t, params, "duration", "the native generation body never acquires the estimate-only hint")
				reply = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": request["lane_id"], "modality": "video", "wire": map[string]any{"channel_id": request["lane_id"], "method": "POST", "body": params}}
			}
		default:
			forbidden.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, e := common.Marshal(reply)
		assert.NoError(t, e)
		_, e = w.Write(data)
		assert.NoError(t, e)
	}))
	t.Cleanup(provider.Close)
	client, previousTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "ycapi.token6688.com" {
			forbidden.Add(1)
			return nil, fmt.Errorf("avatar fixture blocked an external target")
		}
		local := r.Clone(r.Context())
		localURL := *r.URL
		localURL.Scheme, localURL.Host = "http", strings.TrimPrefix(provider.URL, "http://")
		local.URL, local.Host = &localURL, localURL.Host
		return http.DefaultTransport.RoundTrip(local)
	})
	t.Cleanup(func() { client.Transport = previousTransport })
	catalog := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
	var projected struct {
		Data struct {
			Models []struct {
				Version string `json:"model_version"`
			} `json:"models"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &projected))
	require.Len(t, projected.Data.Models, 1)
	request := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: contract.ID, ModelVersion: projected.Data.Models[0].Version,
		Intent: ycapi.MediaIntentTransform, Parameters: map[string]any{"mode": "avatar", "quality": "std", "count": float64(1)}, Assets: assets}
	body, err := common.Marshal(request)
	require.NoError(t, err)
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var quoted struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &quoted))
	assert.Equal(t, request.ClientOperationID, quoted.Data.ClientOperationID)
	assert.Equal(t, service.MediaGenerationRequestDigest(request), quoted.Data.RequestSHA256)
	assert.Equal(t, assets, quoted.Data.Assets)
	assert.NotContains(t, quoted.Data.Parameters, "duration")
	var stored model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", quoted.Data.QuoteID).Take(&stored).Error)
	var frozen service.MediaGenerationFrozen
	require.NoError(t, common.UnmarshalJsonStr(string(stored.UsageFactsJSON), &frozen))
	assert.Equal(t, request, frozen.Request)
	assert.Equal(t, "30", frozen.QuotedOutputSeconds)
	assert.Equal(t, float64(30), frozen.Facts["input_audio_seconds"])
	assert.Equal(t, float64(30), frozen.Facts["seconds"])
	require.NotNil(t, frozen.VendorCost)
	assert.Equal(t, "0.02", frozen.VendorCost.MaximumCredits, "whole-order supplier liability is not multiplied by the duration")
	assert.NotContains(t, frozen.Parameters, "duration")
	assert.Equal(t, quoted.Data.RetailCNY, stored.RetailCNY)
	price, err := strconv.ParseFloat(stored.RetailCNY, 64)
	require.NoError(t, err)
	assert.InDelta(t, 6, price, 7.3/common.QuotaPerUnit, "normal synthetic per-second pricing uses the measured30 exactly once")
	cached := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
	require.Equal(t, http.StatusOK, cached.Code, cached.Body.String())
	var cachedQuote struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(cached.Body.Bytes(), &cachedQuote))
	assert.Equal(t, quoted.Data, cachedQuote.Data, "same UUID returns the original quote, amount and ordered materials")
	assert.EqualValues(t, 1, estimates.Load())
	assert.EqualValues(t, 1, dryRuns.Load())
	assert.EqualValues(t, 1, balances.Load())
	assert.EqualValues(t, 2, uploads.Load())
	for _, seconds := range []int64{0, 5, 15} {
		t.Run(fmt.Sprintf("supplier-proof-%d", seconds), func(t *testing.T) {
			outputSeconds.Store(seconds)
			invalid := request
			invalid.ClientOperationID = uuid.NewString()
			encoded, e := common.Marshal(invalid)
			require.NoError(t, e)
			rejected := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(encoded), "h3routermember")
			require.Equal(t, http.StatusUnprocessableEntity, rejected.Code, rejected.Body.String())
			assert.EqualValues(t, 1, dryRuns.Load(), "missing/default5/15 proof rejects before native validation or funding")
			assert.EqualValues(t, 1, balances.Load())
		})
	}
	assert.EqualValues(t, 4, estimates.Load())
	assert.EqualValues(t, 2, uploads.Load(), "new rejected operations reuse the original durable upload receipts")
	assert.Zero(t, forbidden.Load(), "no invoke, task query or external vendor call is permitted")
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count, "quote-only integration cannot create a task or funding")
	}
	var quoteCount int64
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Count(&quoteCount).Error)
	assert.EqualValues(t, 1, quoteCount, "failed supplier proofs never persist an admissible quote")
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
}

func TestMediaGenerationV2SemanticQuoteDriftNeverBillsOrSends(t *testing.T) {
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	source, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	contract, ok := ycapi.LookupMediaContract("minimax-h3")
	require.True(t, ok)
	publishSyntheticNativeMediaContracts(t, []ycapi.MediaContract{contract})
	current, err := model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	definition := current.Entries[0].Definition
	definition.MediaExecution.LaneID = "minimax-h3@MTS:default"
	// This fresh synthetic case reviews the current full contract. It is not
	// authorized by a Nov28 fixed30s row whose contract hash is now historical.
	definition.MediaExecution.ParameterPolicy = "reviewed_contract"
	require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, definition))
	current, err = model.GetModelConfigurationSnapshot(contract.ID)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{contract.ID}, ""))
	var estimates, dryRuns, vendorIO atomic.Int64
	variant := "valid"
	client, previous := service.GetHttpClient(), service.GetHttpClient().Transport
	var balanceReads atomic.Int64
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/skills/balance" {
			return syntheticMediaCreditRate(t, r, &balanceReads), nil
		}
		require.Equal(t, "ycapi.token6688.com", r.URL.Host)
		var request, reply map[string]any
		require.NoError(t, common.DecodeJson(r.Body, &request))
		switch r.URL.Path {
		case "/v1/pricing-estimate":
			estimates.Add(1)
			reply = map[string]any{"effective_total_rmb": 0.02, "required_freeze_rmb": 0.02, "billing_mode": "fixed_amount", "price_basis": map[string]any{"output_duration_sec": 30}, "channels": []any{map[string]any{"lane": request["pinned_lane_id"], "is_delivery_head": true}}}
			switch variant {
			case "reported duration adjustment":
				reply["price_basis"] = map[string]any{"output_duration_sec": 15}
				reply["param_adjustments"] = []any{map[string]any{"param": "duration", "requested": 30, "applied": 15, "reason": "nearest_vendor_supported"}}
			case "silent duration drift":
				reply["price_basis"] = map[string]any{"output_duration_sec": 15}
			case "missing duration basis":
				delete(reply, "price_basis")
			case "resolution adjustment":
				reply["param_adjustments"] = []any{map[string]any{"param": "resolution", "requested": "768p", "applied": "1080p"}}
			case "mode adjustment":
				reply["param_adjustments"] = []any{map[string]any{"param": "mode", "requested": "text-to-video", "applied": "reference"}}
			case "count adjustment":
				reply["param_adjustments"] = []any{map[string]any{"param": "count", "requested": 1, "applied": 2}}
			case "new reference material":
				reply["param_adjustments"] = []any{map[string]any{"param": "images", "applied": []any{"https://synthetic.invalid/unrequested-reference"}}}
			case "malformed adjustments":
				reply["param_adjustments"] = map[string]any{"duration": 15}
			case "normalized count drift":
				reply["normalized_params"] = map[string]any{"count": 2}
			case "normalized material drift":
				reply["effective_params"] = map[string]any{"images": []any{"https://synthetic.invalid/unrequested-reference"}}
			case "unknown alias adjustment":
				reply["param_adjustments"] = []any{map[string]any{"param": "mode", "applied": "t2v"}}
			case "cosmetic declared number":
				reply["param_adjustments"] = []any{map[string]any{"param": "duration", "requested": 30, "applied": "30", "reason": "type_normalization"}, map[string]any{"param": "count", "requested": 1, "applied": "1"}}
			case "legitimate fifteen seconds":
				reply["price_basis"] = map[string]any{"output_duration_sec": 15}
			}
		case "/api/v1/model-runtime/dry-run":
			dryRuns.Add(1)
			reply = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": request["lane_id"], "modality": "video", "wire": map[string]any{"channel_id": request["lane_id"], "method": "POST", "body": request["params"]}}
		default:
			vendorIO.Add(1)
			return nil, fmt.Errorf("semantic quote regression forbids supplier generation or upload")
		}
		encoded, e := common.Marshal(reply)
		require.NoError(t, e)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(encoded)), Request: r}, nil
	})
	t.Cleanup(func() { client.Transport = previous })
	catalog := f.request(t, http.MethodGet, "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
	var envelope struct {
		Data struct {
			Models []struct {
				ID      string `json:"id"`
				Version string `json:"model_version"`
			} `json:"models"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &envelope))
	require.Len(t, envelope.Data.Models, 1)
	version := envelope.Data.Models[0].Version
	walletBefore, tokenBefore := f.balance(t)
	for _, tc := range []struct {
		name  string
		allow bool
	}{
		{"reported duration adjustment", false}, {"silent duration drift", false}, {"missing duration basis", false},
		{"resolution adjustment", false}, {"mode adjustment", false}, {"count adjustment", false},
		{"new reference material", false}, {"malformed adjustments", false}, {"normalized count drift", false},
		{"normalized material drift", false}, {"unknown alias adjustment", false}, {"cosmetic declared number", true}, {"legitimate fifteen seconds", true}, {"valid", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			variant = tc.name
			request := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: contract.ID, ModelVersion: version, Intent: ycapi.MediaIntentText, Parameters: map[string]any{"prompt": "A steady camera across a quiet valley", "mode": "text-to-video", "duration": "30", "resolution": "768p", "aspect_ratio": "16:9", "count": 1}, Assets: map[string][]string{}}
			if tc.name == "legitimate fifteen seconds" {
				request.Parameters["duration"] = "15"
			}
			body, e := common.Marshal(request)
			require.NoError(t, e)
			beforeEstimates, beforeDryRuns := estimates.Load(), dryRuns.Load()
			response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
			assert.Equal(t, beforeEstimates+1, estimates.Load())
			if tc.allow {
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				assert.Equal(t, beforeDryRuns+1, dryRuns.Load())
				assert.Equal(t, dryRuns.Load(), balanceReads.Load())
			} else {
				require.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
				assert.Equal(t, beforeDryRuns, dryRuns.Load(), "a changed quote is rejected before the native dry-run or funding")
				assert.Equal(t, beforeDryRuns, balanceReads.Load())
			}
			assert.Zero(t, vendorIO.Load())
			after, e := common.Marshal(request)
			require.NoError(t, e)
			assert.Equal(t, body, after, "original UUID, intent, parameters and materials stay unchanged")
		})
	}
	variant = "valid"
	request := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: contract.ID, ModelVersion: version, Intent: ycapi.MediaIntentText, Parameters: map[string]any{"prompt": "Preserve the original thirty seconds", "mode": "text-to-video", "duration": "30", "resolution": "768p", "aspect_ratio": "16:9", "count": 1}, Assets: map[string][]string{}}
	body, err := common.Marshal(request)
	require.NoError(t, err)
	response := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var quoted struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &quoted))
	var stored model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", quoted.Data.QuoteID).Take(&stored).Error)
	original := stored
	beforeCacheEstimates, beforeCacheDryRuns := estimates.Load(), dryRuns.Load()
	cachedValid := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
	require.Equal(t, http.StatusOK, cachedValid.Code, cachedValid.Body.String())
	assert.Equal(t, beforeCacheEstimates, estimates.Load())
	assert.Equal(t, beforeCacheDryRuns, dryRuns.Load())
	for _, kind := range []string{"cached missing semantic proof", "cached normalized duration", "cached native body", "cached lost reference"} {
		t.Run(kind, func(t *testing.T) {
			var frozen service.MediaGenerationFrozen
			require.NoError(t, common.UnmarshalJsonStr(string(original.UsageFactsJSON), &frozen))
			native := map[string]any{}
			require.NoError(t, common.UnmarshalJsonStr(string(original.NativeParamsJSON), &native))
			request := frozen.Request
			switch kind {
			case "cached missing semantic proof":
				// The legacy serialized quote has no semantic-proof member.
			case "cached normalized duration":
				frozen.Parameters["duration"], frozen.Facts["seconds"] = "15", float64(15)
				native["duration"] = "15"
			case "cached native body":
				native["duration"] = "15"
			case "cached lost reference":
				request.Intent = ycapi.MediaIntentReference
				request.Parameters["mode"] = "reference"
				request.Assets = map[string][]string{"images": {"ma2_synthetic_original_reference_not_dropped"}}
				frozen.Request = request
				frozen.Parameters["mode"], native["mode"] = "reference", "reference"
			}
			frozenBytes, e := common.Marshal(frozen)
			require.NoError(t, e)
			if kind == "cached missing semantic proof" {
				var legacy map[string]any
				require.NoError(t, common.Unmarshal(frozenBytes, &legacy))
				delete(legacy, "native_specification_sha256")
				frozenBytes, e = common.Marshal(legacy)
				require.NoError(t, e)
			}
			nativeBytes, e := common.Marshal(native)
			require.NoError(t, e)
			requestSHA := service.MediaGenerationRequestDigest(request)
			require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("quote_id = ?", original.QuoteID).Updates(map[string]any{"usage_facts_json": string(frozenBytes), "native_params_json": string(nativeBytes), "request_sha256": requestSHA}).Error)
			beforeEstimates, beforeDryRuns := estimates.Load(), dryRuns.Load()
			wanted := http.StatusConflict
			if kind == "cached native body" {
				wanted = http.StatusUnprocessableEntity
			}
			body, e := common.Marshal(request)
			require.NoError(t, e)
			cached := f.request(t, http.MethodPost, "/v1/media-v2/quotes", string(body), "h3routermember")
			require.Equal(t, wanted, cached.Code, cached.Body.String())
			submit, e := common.Marshal(map[string]any{"quote_id": original.QuoteID, "client_operation_id": original.ClientOpID, "request_sha256": requestSHA})
			require.NoError(t, e)
			rejected := f.request(t, http.MethodPost, "/v1/media-v2/tasks", string(submit), "h3routermember")
			require.Equal(t, wanted, rejected.Code, rejected.Body.String())
			assert.Equal(t, beforeEstimates, estimates.Load())
			assert.Equal(t, beforeDryRuns, dryRuns.Load())
			assert.Zero(t, vendorIO.Load(), "cached rejection must happen before any supplier request")
		})
	}
	var legacy map[string]any
	require.NoError(t, common.UnmarshalJsonStr(string(original.UsageFactsJSON), &legacy))
	delete(legacy, "native_specification_sha256")
	legacyBytes, err := common.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("quote_id = ?", original.QuoteID).Updates(map[string]any{"usage_facts_json": string(legacyBytes), "native_params_json": string(original.NativeParamsJSON), "request_sha256": original.RequestSHA256}).Error)
	beforeEstimates, beforeDryRuns := estimates.Load(), dryRuns.Load()
	confirmed := httptest.NewRequest(http.MethodPost, "/v1/media-v2/quotes", bytes.NewReader(body))
	confirmed.Header.Set("Content-Type", "application/json")
	confirmed.Header.Set("Authorization", "Bearer sk-h3routermember")
	confirmed.Header.Set("X-Yunshu-Media-Requote", "1")
	confirmedResponse := httptest.NewRecorder()
	f.engine.ServeHTTP(confirmedResponse, confirmed)
	require.Equal(t, http.StatusOK, confirmedResponse.Code, confirmedResponse.Body.String())
	var refreshed struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(confirmedResponse.Body.Bytes(), &refreshed))
	assert.Equal(t, original.ClientOpID, refreshed.Data.ClientOperationID)
	assert.Equal(t, original.RequestSHA256, refreshed.Data.RequestSHA256)
	assert.NotEqual(t, original.QuoteID, refreshed.Data.QuoteID)
	assert.Equal(t, beforeEstimates+1, estimates.Load(), "only this explicit action requests one new free estimate")
	assert.Equal(t, beforeDryRuns+1, dryRuns.Load())
	assert.Equal(t, dryRuns.Load(), balanceReads.Load())
	var refreshedQuote model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", refreshed.Data.QuoteID).Take(&refreshedQuote).Error)
	var refreshedFrozen map[string]any
	require.NoError(t, common.UnmarshalJsonStr(string(refreshedQuote.UsageFactsJSON), &refreshedFrozen))
	assert.Len(t, refreshedFrozen["native_specification_sha256"], 64)
	assert.Equal(t, original.MaterialSHA256, refreshedQuote.MaterialSHA256)
	var originalOperationCount int64
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("operation_key = ?", original.OperationKey).Count(&originalOperationCount).Error)
	assert.EqualValues(t, 1, originalOperationCount, "confirmation replaces the same unaccepted operation, never adds a second order")
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.WalletFundingEvent{}, &model.MediaGenerationUpload{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		assert.Zero(t, count, "no reservation, billing, generation or upload rows")
	}
	walletAfter, tokenAfter := f.balance(t)
	assert.Equal(t, walletBefore, walletAfter)
	assert.Equal(t, tokenBefore, tokenAfter)
}

func TestMediaGenerationV2RejectedOriginalOperationsNeverChargeOrMultiplyTasks(t *testing.T) {
	for _, condition := range []string{"capacity", "balance"} {
		t.Run(condition, func(t *testing.T) { testMediaGenerationV2RouterReferenceReceipt(t, "image", condition) })
	}
}

func TestMediaGenerationV2ConfirmedCreateRefusal(t *testing.T) {
	if os.Getenv("TEST_YCAPI_105_SOURCE") == "" {
		t.Skip("set TEST_YCAPI_105_SOURCE to the reviewed, assembled YCAPI 1.0.5 source")
	}
	for _, condition := range []string{"provider-funds", "provider-lane"} {
		t.Run(condition, func(t *testing.T) { testMediaGenerationV2RouterReferenceReceipt(t, "video", condition) })
	}
}

func TestMediaGenerationV2QualifiedNativeBatchAccountingAndCompleteness(t *testing.T) {
	for _, meter := range []string{"count", "seconds", "unmetered"} {
		t.Run(meter, func(t *testing.T) { testMediaGenerationV2RouterReferenceReceipt(t, "video", "batch-"+meter) })
	}
}

func testMediaGenerationV2RouterReferenceReceipt(t *testing.T, kind, condition string) {
	batch := strings.HasPrefix(condition, "batch-")
	providerRefusal := condition == "provider-funds" || condition == "provider-lane"
	rejected := condition == "capacity" || condition == "balance"
	var batchPoll atomic.Int64
	var batchPartial, batchUnknown, batchContradictory, batchExcess, batchMaxQuote, batchLegacySingleQuote map[string]any
	var invalidOutputReceipts []map[string]any
	outputSeconds := float64(5)
	if condition == "batch-unmetered" {
		outputSeconds = 0
	}
	f := newH3RouterFixture(t, 1)
	nativeRequest := func(t *testing.T, method, path, body, credential string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-"+credential)
		if batch {
			req.Header.Set(service.MediaGenerationBatchClientVersionHeader, "1")
		}
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, req)
		return response
	}
	isolateNativeMediaFixtureTables(t, f)
	// Publication updates capacity and billing alongside the model snapshot.
	isolateNativeMediaFixtureOptions(t)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	if providerRefusal {
		data, err := os.ReadFile(os.Getenv("TEST_YCAPI_105_SOURCE"))
		require.NoError(t, err)
		require.Equal(t, model.YCAPIRejectionSourceHash, fmt.Sprintf("%x", sha256.Sum256(data)))
		source = string(data)
		// Match main.go: original request identity is mandatory for a refund.
		f.engine = gin.New()
		f.engine.Use(middleware.RequestId())
		SetRouter(f.engine, WebAssets{})
	}
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	name := "ycapi-gpt-image-2.6-flare"
	if kind == "video" {
		name = "ycapi-seedance-2-5"
	}
	referenceField := "images"
	if condition == "single-url" {
		name, referenceField = "ycapi-aliyun-image-superres", "url"
	}
	contract, ok := ycapi.LookupMediaContract(name)
	require.True(t, ok)
	base := "https://ycapi.token6688.com"
	ch := model.Channel{Id: 981, Type: constant.ChannelTypeTaskPlugin, Key: "synthetic-v2-provider-key", Name: "V2 isolated local channel", Models: name, Group: "default", Status: common.ChannelStatusEnabled, BaseURL: &base}
	ch.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	ch.SetOtherSettings(kitdto.ChannelOtherSettings{DisableTaskPollingSleep: true})
	require.NoError(t, ch.Insert())
	model.InitChannelCache()
	snapshot, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.Len(t, snapshot.Entries, 1)
	entry := snapshot.Entries[0]
	definition := entry.Definition
	definition.Kind = kind
	definition.Enabled = true
	definition.DisplayName = "GPT Image 2.6（图生图都可）"
	definition.Source = "isolated synthetic v2 qualification only"
	definition.Parameters = nil
	definition.Routes = []model.ModelConfigurationRoute{{ChannelID: ch.Id, Group: "default", UpstreamModel: name, Enabled: true}}
	definition.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@fixture:only", Intents: ycapi.MediaContractIntents(contract), QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: service.MediaGenerationDigest(contract), CheckedAt: "2026-11-23"}
	quantity := "image_count"
	if kind == "video" {
		quantity = "seconds"
	}
	if batch {
		quantity = "output_count"
		if condition == "batch-seconds" {
			quantity = "total_output_seconds"
		}
	}
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": fmt.Sprintf(`tier("synthetic", u("%s") * (0.2 / %g))`, quantity, operation_setting.USDExchangeRate)}
	if batch {
		definition.MediaExecution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "qualified_native_batch", MaxCount: 3, Meter: quantity, Modes: []string{"first-frame"}, AdmissionUnit: "native_operation", DurationBasis: "requested_uniform", OutputContract: "ordered_unique_video_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(definition.Pricing["billing_setting.billing_expr"].(string)), LaneID: definition.MediaExecution.LaneID, ContractSHA256: definition.MediaExecution.ContractSHA256, QualificationSHA256: definition.MediaExecution.QualificationSHA256, EvidenceSHA256: strings.Repeat("b", 64), CheckedAt: "2026-11-27"}
	}
	if batch && condition == "batch-unmetered" {
		definition.MediaExecution.BatchPolicy.DurationBasis = "unmetered"
	}
	if batch && condition == "batch-count" {
		for _, tc := range []struct {
			name   string
			change func(*model.ModelMediaBatchPolicy)
		}{
			{"unreviewed capacity unit", func(p *model.ModelMediaBatchPolicy) { p.AdmissionUnit = "per_output" }},
			{"wrong lane", func(p *model.ModelMediaBatchPolicy) { p.LaneID = "another-lane" }},
			{"wrong native contract", func(p *model.ModelMediaBatchPolicy) { p.ContractSHA256 = strings.Repeat("c", 64) }},
			{"wrong price binding", func(p *model.ModelMediaBatchPolicy) { p.ExpressionSHA256 = strings.Repeat("d", 64) }},
			{"unbounded count", func(p *model.ModelMediaBatchPolicy) { p.MaxCount = 51 }},
			{"unknown duration basis", func(p *model.ModelMediaBatchPolicy) { p.DurationBasis = "source_guess" }},
			{"unreviewed mode", func(p *model.ModelMediaBatchPolicy) { p.Modes = []string{"unknown"} }},
			{"missing capacity and output evidence", func(p *model.ModelMediaBatchPolicy) { p.EvidenceSHA256 = "" }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := definition
				execution := *definition.MediaExecution
				policy := *execution.BatchPolicy
				tc.change(&policy)
				execution.BatchPolicy = &policy
				bad.MediaExecution = &execution
				require.Error(t, model.ValidateModelMediaExecutionConfiguration(bad))
			})
		}
		disabled := definition
		execution := *definition.MediaExecution
		execution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "disabled"}
		disabled.MediaExecution = &execution
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(disabled), "explicit disabled policy revokes without inheriting qualification")
	}
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, entry.BaseVersion, definition))
	snapshot, err = model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{name}, ""))
	legacySave, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	legacyDefinition := legacySave.Entries[0].Definition
	legacyDefinition.MediaExecution = nil
	require.NoError(t, model.SaveModelConfigurationDraft(legacySave.Revision, legacySave.Entries[0].BaseVersion, legacyDefinition))
	legacySave, err = model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.Equal(t, definition.MediaExecution, legacySave.Entries[0].Draft.Definition.MediaExecution, "older dashboard omission cannot delist native execution")
	if batch {
		older := legacySave.Entries[0].Draft.Definition
		execution := *older.MediaExecution
		execution.BatchPolicy = nil
		older.MediaExecution = &execution
		require.NoError(t, model.SaveModelConfigurationDraft(legacySave.Revision, legacySave.Entries[0].BaseVersion, older))
		inherited, e := model.GetModelConfigurationSnapshot(name)
		require.NoError(t, e)
		require.Equal(t, definition.MediaExecution.BatchPolicy, inherited.Entries[0].Draft.Definition.MediaExecution.BatchPolicy, "old dashboard optional-policy omission retains reviewed batch policy")
	}
	model.RefreshPricing()
	var posts, uploads, quotes atomic.Int64
	client := service.GetHttpClient()
	oldTransport := client.Transport
	t.Cleanup(func() { client.Transport = oldTransport })
	oldAddress := system_setting.TaskPublicAddress
	system_setting.TaskPublicAddress = "https://gateway.media-fixture/harness"
	t.Cleanup(func() { system_setting.TaskPublicAddress = oldAddress })
	fetch := system_setting.GetFetchSetting()
	oldProtection := fetch.EnableSSRFProtection
	fetch.EnableSSRFProtection = false
	t.Cleanup(func() { fetch.EnableSSRFProtection = oldProtection })
	var outputPNG bytes.Buffer
	require.NoError(t, png.Encode(&outputPNG, image.NewNRGBA(image.Rect(0, 0, 32, 24))))
	var outputGIF bytes.Buffer
	require.NoError(t, gif.Encode(&outputGIF, image.NewPaletted(image.Rect(0, 0, 32, 24), color.Palette{color.Black, color.White}), nil))
	mediaBytes := map[string][]byte{"/main.png": outputPNG.Bytes(), "/motion.gif": outputGIF.Bytes(), "/layer.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="32" height="24"><rect width="32" height="24" fill="blue"/></svg>`)}
	mimeTypes := map[string]string{"/main.png": "image/png", "/motion.gif": "image/gif", "/layer.svg": "image/svg+xml"}
	if kind == "video" && !providerRefusal {
		path := filepath.Join(t.TempDir(), "result.mp4")
		require.NoError(t, exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=48x32:r=24:d=0.5", "-c:v", "mpeg4", "-f", "mp4", "-y", path).Run())
		data, e := os.ReadFile(path)
		require.NoError(t, e)
		mediaBytes["/clip.mp4"] = data
		mimeTypes["/clip.mp4"] = "video/mp4"
		mediaBytes["/second.mp4"], mimeTypes["/second.mp4"] = data, "video/mp4"
		mediaBytes["/third.mp4"], mimeTypes["/third.mp4"] = data, "video/mp4"
		mediaBytes["/extra.mp4"], mimeTypes["/extra.mp4"] = data, "video/mp4"
	}
	var referenceSHA string
	var envelopes []map[string]any
	var balanceReads atomic.Int64
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/skills/balance" {
			return syntheticMediaCreditRate(t, r, &balanceReads), nil
		}
		if r.URL.Host == "cdn.media-fixture" {
			require.Empty(t, r.Header.Get("Authorization"), "provider credentials must not reach artifact storage")
			data, ok := mediaBytes[r.URL.Path]
			require.True(t, ok)
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", mimeTypes[r.URL.Path])
			http.ServeContent(rec, r, filepath.Base(r.URL.Path), time.Unix(1, 0), bytes.NewReader(data))
			return rec.Result(), nil
		}
		require.Equal(t, "ycapi.token6688.com", r.URL.Host, "all outgoing requests must be synthetic and intercepted")
		body := ""
		status := 200
		switch r.URL.Path {
		case "/v1/files":
			uploads.Add(1)
			require.NoError(t, r.ParseMultipartForm(2<<20))
			file, _, e := r.FormFile("file")
			require.NoError(t, e)
			actual, e := io.ReadAll(file)
			require.NoError(t, e)
			file.Close()
			referenceSHA = fmt.Sprintf("%x", sha256.Sum256(actual))
			body = fmt.Sprintf(`{"id":"file_fixture","object":"file","url":"https://assets.token6688.com/sha256/%s.png","content_type":"image/png","bytes":%d}`, referenceSHA, len(actual))
			status = 201
		case "/v1/pricing-estimate":
			quotes.Add(1)
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			require.Equal(t, definition.MediaExecution.LaneID, request["pinned_lane_id"])
			params := request["params"].(map[string]any)
			if condition == "single-url" {
				require.IsType(t, "", params[referenceField], "the supplier quote receives the native scalar role")
			} else {
				require.Len(t, params[referenceField], 1)
			}
			estimate := map[string]any{"effective_total_rmb": 0.02, "required_freeze_rmb": 0.02, "billing_mode": "fixed_amount", "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": definition.MediaExecution.LaneID, "is_delivery_head": true}}}
			if kind == "video" {
				estimate["price_basis"] = map[string]any{"output_duration_sec": params["duration"]}
			}
			encoded, e := common.Marshal(estimate)
			require.NoError(t, e)
			body = string(encoded)
		case "/api/v1/model-runtime/dry-run":
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			nativeParams := request["params"]
			bodyBytes, _ := common.Marshal(map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": definition.MediaExecution.LaneID, "modality": kind, "wire": map[string]any{"channel_id": definition.MediaExecution.LaneID, "method": "POST", "body": nativeParams}})
			body = string(bodyBytes)
		case "/api/v1/model-runtime/invoke":
			posts.Add(1)
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			envelopes = append(envelopes, request)
			if kind == "image" {
				require.Equal(t, "edit", request["operation"])
			} else {
				require.NotContains(t, request, "operation")
				require.Equal(t, "video", request["modality"])
			}
			require.Equal(t, definition.MediaExecution.LaneID, request["lane_id"])
			params := request["params"].(map[string]any)
			if condition == "single-url" {
				require.IsType(t, "", params[referenceField], "the supplier invoke retains the native scalar role")
			} else {
				require.Len(t, params[referenceField], 1)
			}
			require.Contains(t, fmt.Sprint(params[referenceField]), referenceSHA)
			body = fmt.Sprintf(`{"task_id":"v2_original_provider_task","status":"pending","is_final":false,"model":{"public_model":%q}}`, contract.UpstreamPublicID)
			switch condition {
			case "provider-funds":
				status = http.StatusPaymentRequired
				body = `{"error":{"code":"insufficient_funds","message":"wallet balance insufficient for video seedance-2-5 (本次需预留约 ⚡1.20)","type":"insufficient_funds","param":null}}`
			case "provider-lane":
				status = http.StatusUnprocessableEntity
				body = `{"error":{"code":"pinned_channel_unavailable","type":"pinned_channel_unavailable","reason":"graylisted","transient":true,"message":"指定渠道已下架或不适用当前模型 seedance-2-5, 本次未生成未扣费, 请重新选择渠道"}}`
			}
		case "/v1/tasks/v2_original_provider_task":
			if batch && batchPoll.Load() < 0 {
				status = http.StatusServiceUnavailable
				body = `{"error":{"code":"synthetic_temporarily_unknown"}}`
				break
			}
			outputs := []map[string]any{}
			if kind == "image" {
				for _, path := range []string{"/main.png", "/motion.gif", "/layer.svg"} {
					outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture" + path, "type": "image", "mime_type": mimeTypes[path]})
				}
			} else {
				outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture/clip.mp4", "type": "video", "mime_type": "video/mp4"})
				if batch {
					outputs[0]["output_id"], outputs[0]["output_index"] = "A", 1
					outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture/clip.mp4?signed=another", "type": "video", "mime_type": "video/mp4", "output_id": "B"}, map[string]any{"url": "https://cdn.media-fixture/second.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "B"}, map[string]any{"url": "https://cdn.media-fixture/main.png", "type": "image", "mime_type": "image/png", "role": "preview", "output_index": 1}, map[string]any{"url": "https://cdn.media-fixture/layer.svg", "type": "file", "mime_type": "image/svg+xml", "role": "layer"}, map[string]any{"url": "https://cdn.media-fixture/main.png?untyped=1"})
					if batchPoll.Load() > 1 {
						outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture/third.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "C", "output_index": 0})
					}
					if batchPoll.Load() == 3 {
						outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture/extra.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "D"})
					}
					if batchPoll.Load() == 4 {
						outputs = append(outputs, map[string]any{"url": "https://cdn.media-fixture/clip.mp4", "type": "video", "mime_type": "video/mp4", "output_id": "A", "output_index": 0})
					}
					if batchPoll.Load() == 5 {
						outputs[0]["output_index"] = 2
					}
					if batchPoll.Load() == 6 {
						outputs[3]["output_index"] = 2
					}
					if batchPoll.Load() == 7 {
						outputs[3]["parent_output_id"] = "C"
					}
					if batchPoll.Load() == 8 {
						outputs[3]["parent_output_id"] = "missing"
					}
					if batchPoll.Load() == 9 {
						outputs[3]["parent_output_id"] = 123
					}
					if batchPoll.Load() == 10 {
						outputs[0]["output_id"] = 42
					}
					if batchPoll.Load() == 11 {
						outputs[0]["output_id"] = ""
					}
					if batchPoll.Load() == 12 {
						outputs[0]["output_id"] = strings.Repeat("x", 257)
					}
					if batchPoll.Load() == 13 {
						outputs[0]["role"] = 0
					}
					if batchPoll.Load() == 14 {
						outputs[0]["role"], outputs[0]["output_role"] = "main", "preview"
					}
				}
			}
			providerStatus := "completed"
			if batch && batchPoll.Load() == 1 {
				providerStatus = "failed"
			}
			raw, _ := common.Marshal(map[string]any{"task_id": "v2_original_provider_task", "status": providerStatus, "is_final": true, "model": map[string]any{"public_model": contract.UpstreamPublicID}, "data": outputs})
			body = string(raw)
		default:
			return nil, fmt.Errorf("fixture denies unexpected outbound %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	if batch {
		unackedCatalog := f.request(t, "GET", "/v1/media-v2/models", "", "h3routermember")
		require.Equal(t, 200, unackedCatalog.Code, unackedCatalog.Body.String())
		var decoded map[string]any
		require.NoError(t, common.Unmarshal(unackedCatalog.Body.Bytes(), &decoded))
		legacy := decoded["data"].(map[string]any)["models"].([]any)[0].(map[string]any)
		require.NotContains(t, legacy, "quantity", "old client must not see an executable native batch contract")
		require.EqualValues(t, 1, legacy["parameters_schema"].(map[string]any)["properties"].(map[string]any)["count"].(map[string]any)["maximum"])
	}
	catalog := nativeRequest(t, "GET", "/v1/media-v2/models", "", "h3routermember")
	require.Equal(t, 200, catalog.Code, catalog.Body.String())
	var result map[string]any
	require.NoError(t, common.Unmarshal(catalog.Body.Bytes(), &result))
	models := result["data"].(map[string]any)["models"].([]any)
	require.Len(t, models, 1)
	if batch {
		projected := models[0].(map[string]any)
		require.EqualValues(t, 3, projected["parameters_schema"].(map[string]any)["properties"].(map[string]any)["count"].(map[string]any)["maximum"])
		require.Equal(t, "native_operation", projected["quantity"].(map[string]any)["admission_unit"])
	}
	version := models[0].(map[string]any)["model_version"]
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewNRGBA(image.Rect(0, 0, 512, 512))))
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	require.NoError(t, writer.WriteField("model", name))
	require.NoError(t, writer.WriteField("client_asset_id", "8deaa249-bc33-4fd4-bc68-42603e962d01"))
	file, err := writer.CreateFormFile("file", "reference.png")
	require.NoError(t, err)
	_, err = file.Write(picture.Bytes())
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	r := httptest.NewRequest("POST", "/v1/media-v2/assets", &upload)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.Header.Set("Authorization", "Bearer sk-h3routermember")
	w := httptest.NewRecorder()
	f.engine.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
	asset := result["data"].(map[string]any)
	require.NotContains(t, asset, "object_key")
	require.NotContains(t, asset, "owner_digest")
	require.NotContains(t, asset, "url")
	request := map[string]any{"client_operation_id": "646b0609-72ba-4682-bc61-7c02a160b14c", "model": name, "model_version": version, "intent": "reference", "parameters": map[string]any{"mode": "image-edit", "prompt": "保留参考图形状，换成蓝色背景"}, "assets": map[string]any{"images": []any{asset["asset_id"]}}}
	if condition == "single-url" {
		request["intent"], request["parameters"], request["assets"] = "transform", map[string]any{}, map[string]any{referenceField: []any{asset["asset_id"]}}
	}
	if kind == "video" {
		request["intent"] = "frames"
		request["parameters"] = map[string]any{"mode": "first-frame", "duration": "5", "prompt": "保留参考画面，镜头缓慢向前移动"}
	}
	if batch {
		request["parameters"].(map[string]any)["count"] = float64(2)
		unackedBody, e := common.Marshal(request)
		require.NoError(t, e)
		unackedQuote := f.request(t, "POST", "/v1/media-v2/quotes", string(unackedBody), "h3routermember")
		require.Equal(t, 422, unackedQuote.Code, unackedQuote.Body.String())
		require.Contains(t, unackedQuote.Body.String(), "media_batch_client_unsupported")
		require.Zero(t, uploads.Load())
		require.Zero(t, quotes.Load())
		require.Zero(t, posts.Load())
		for _, invalid := range []any{float64(0), float64(4), float64(1.5), "2", nil} {
			bad := map[string]any{}
			for key, value := range request {
				bad[key] = value
			}
			params := map[string]any{}
			for key, value := range request["parameters"].(map[string]any) {
				params[key] = value
			}
			params["count"] = invalid
			bad["parameters"], bad["client_operation_id"] = params, uuid.NewString()
			wire, e := common.Marshal(bad)
			require.NoError(t, e)
			denied := nativeRequest(t, "POST", "/v1/media-v2/quotes", string(wire), "h3routermember")
			require.Equal(t, http.StatusUnprocessableEntity, denied.Code, denied.Body.String())
		}
		require.Zero(t, quotes.Load(), "invalid batch quantity rejected before provider quote")
		require.Zero(t, uploads.Load(), "invalid batch quantity rejected before provider material upload")
		legacySingle := map[string]any{}
		for key, value := range request {
			legacySingle[key] = value
		}
		legacyParams := map[string]any{}
		for key, value := range request["parameters"].(map[string]any) {
			legacyParams[key] = value
		}
		legacyParams["count"] = float64(1)
		legacySingle["parameters"], legacySingle["client_operation_id"] = legacyParams, uuid.NewString()
		rawSingle, e := common.Marshal(legacySingle)
		require.NoError(t, e)
		legacyQuote := f.request(t, "POST", "/v1/media-v2/quotes", string(rawSingle), "h3routermember")
		require.Equal(t, 200, legacyQuote.Code, legacyQuote.Body.String())
		require.NoError(t, common.Unmarshal(legacyQuote.Body.Bytes(), &batchLegacySingleQuote))
		require.NotContains(t, batchLegacySingleQuote["data"].(map[string]any), "batch", "unacknowledged count1 keeps its legacy delivery contract")
		maxRequest := map[string]any{}
		for key, value := range request {
			maxRequest[key] = value
		}
		maxParams := map[string]any{}
		for key, value := range request["parameters"].(map[string]any) {
			maxParams[key] = value
		}
		maxParams["count"], maxRequest["client_operation_id"] = float64(3), uuid.NewString()
		maxRequest["parameters"] = maxParams
		raw, e := common.Marshal(maxRequest)
		require.NoError(t, e)
		maxQuote := nativeRequest(t, "POST", "/v1/media-v2/quotes", string(raw), "h3routermember")
		require.Equal(t, 200, maxQuote.Code, maxQuote.Body.String())
		require.NoError(t, common.Unmarshal(maxQuote.Body.Bytes(), &batchMaxQuote))
		maxBatch := batchMaxQuote["data"].(map[string]any)["batch"].(map[string]any)
		require.EqualValues(t, 3, maxBatch["requested_output_count"])
		require.EqualValues(t, outputSeconds*3, maxBatch["total_output_seconds"])
		require.Zero(t, posts.Load(), "quoting qualified max does not generate additional work")
	}
	encoded, _ := common.Marshal(request)
	quote := nativeRequest(t, "POST", "/v1/media-v2/quotes", string(encoded), "h3routermember")
	require.Equal(t, 200, quote.Code, quote.Body.String())
	require.NoError(t, common.Unmarshal(quote.Body.Bytes(), &result))
	q := result["data"].(map[string]any)
	if kind == "image" {
		require.Equal(t, "0.2000054", q["retail_cny"])
	} else if !batch {
		require.Equal(t, "0.9999978", q["retail_cny"], "the quote includes exact existing quota rounding")
	} else {
		frozen := q["batch"].(map[string]any)
		require.EqualValues(t, 2, frozen["requested_output_count"])
		require.EqualValues(t, outputSeconds*2, frozen["total_output_seconds"])
		require.Equal(t, quantity, frozen["meter"])
		var stored model.MediaGenerationQuote
		require.NoError(t, f.db.Where("quote_id = ?", q["quote_id"]).Take(&stored).Error)
		var facts service.MediaGenerationFrozen
		require.NoError(t, common.UnmarshalJsonStr(string(stored.UsageFactsJSON), &facts))
		require.EqualValues(t, 5, facts.Facts["seconds"], "legacy one-video seconds must remain immutable")
		require.EqualValues(t, 2, facts.Facts["output_count"])
		require.EqualValues(t, outputSeconds*2, facts.Facts["total_output_seconds"])
	}
	require.NotContains(t, q, "cost_cny")
	require.NotContains(t, q, "lane_id")
	require.NotContains(t, q, "credits")
	recovery := nativeRequest(t, "GET", "/v1/media-v2/operations/646b0609-72ba-4682-bc61-7c02a160b14c", "", "h3routermember")
	require.Equal(t, 200, recovery.Code, recovery.Body.String())
	require.Contains(t, recovery.Body.String(), q["quote_id"])
	require.Contains(t, recovery.Body.String(), "retail_cny")
	if condition == "" {
		// A new configuration authorizes a new free quote, not a second user
		// operation. Keep the original body/material and rotate only the version.
		oldQuoteID, oldRequestSHA := q["quote_id"], q["request_sha256"]
		latest, e := model.GetModelConfigurationSnapshot(name)
		require.NoError(t, e)
		changed := latest.Entries[0].Definition
		changed.Parameters = map[string]any{"properties": map[string]any{"count": map[string]any{"type": "integer", "maximum": float64(1)}}}
		require.NoError(t, model.SaveModelConfigurationDraft(latest.Revision, latest.Entries[0].BaseVersion, changed))
		latest, e = model.GetModelConfigurationSnapshot(name)
		require.NoError(t, e)
		require.NoError(t, model.PublishModelConfigurations(latest.Revision, []string{name}, ""))
		records, e := model.CurrentPublishedModelConfigurations()
		require.NoError(t, e)
		request["model_version"] = model.ModelExecutionConfigurationVersion(name, records[name])
		require.NotEqual(t, version, request["model_version"])
		refreshedBody, e := common.Marshal(request)
		require.NoError(t, e)
		refreshed := nativeRequest(t, "POST", "/v1/media-v2/quotes", string(refreshedBody), "h3routermember")
		require.Equal(t, 200, refreshed.Code, refreshed.Body.String())
		require.NoError(t, common.Unmarshal(refreshed.Body.Bytes(), &result))
		q = result["data"].(map[string]any)
		require.NotEqual(t, oldQuoteID, q["quote_id"])
		require.Equal(t, oldRequestSHA, q["request_sha256"])
		require.Zero(t, posts.Load(), "explicit quote refresh never generates")
	}
	submit := map[string]any{"quote_id": q["quote_id"], "client_operation_id": request["client_operation_id"], "request_sha256": q["request_sha256"]}
	wire, _ := common.Marshal(submit)
	walletBeforeSubmit, tokenBeforeSubmit := mediaGenerationMemberBalance(t, f)
	if batch {
		rejectedClient := f.request(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember")
		require.Equal(t, 422, rejectedClient.Code, rejectedClient.Body.String())
		require.Contains(t, rejectedClient.Body.String(), "media_batch_client_unsupported")
		a, b := mediaGenerationMemberBalance(t, f)
		require.Equal(t, walletBeforeSubmit, a)
		require.Equal(t, tokenBeforeSubmit, b)
		require.Zero(t, posts.Load(), "unacknowledged caller must be rejected before billing or supplier invoke")
	}
	first := nativeRequest(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember")
	require.Equal(t, 200, first.Code, first.Body.String())
	require.NoError(t, common.Unmarshal(first.Body.Bytes(), &result))
	task := result["data"].(map[string]any)["task"].(map[string]any)
	require.NotEmpty(t, task["id"])
	require.Equal(t, task["id"], envelopes[0]["client_request_id"])
	if providerRefusal {
		id := task["id"].(string)
		path := "/v1/media-v2/tasks/" + id
		for _, reply := range []*httptest.ResponseRecorder{first,
			nativeRequest(t, "GET", path, "", "h3routermember"),
			nativeRequest(t, "GET", "/v1/media-v2/operations/"+request["client_operation_id"].(string), "", "h3routermember"),
			nativeRequest(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember"),
		} {
			require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
			var envelope struct {
				Data struct {
					Task map[string]any `json:"task"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(reply.Body.Bytes(), &envelope))
			projected := envelope.Data.Task
			require.Equal(t, id, projected["id"])
			require.Equal(t, "failed", projected["status"], reply.Body.String())
			require.Equal(t, true, projected["is_final"])
			failure := projected["failure"].(map[string]any)
			assert.Equal(t, service.MediaRejectedCode, failure["code"])
			assert.Contains(t, failure["message"], "退款已确认")
			assert.NotContains(t, reply.Body.String(), "insufficient_funds")
			assert.NotContains(t, reply.Body.String(), "graylisted")
		}
		wallet, token := mediaGenerationMemberBalance(t, f)
		assert.Equal(t, walletBeforeSubmit, wallet)
		assert.Equal(t, tokenBeforeSubmit, token)
		assert.EqualValues(t, 1, posts.Load(), "same operation never invokes the supplier twice")
		// A failed, zero-quota row without its verified proof is inconclusive.
		require.NoError(t, f.db.Model(&model.MediaAdmission{}).Where("id = ?", id).Update("create_rejection", "").Error)
		uncertain := nativeRequest(t, "GET", path, "", "h3routermember")
		require.Equal(t, http.StatusOK, uncertain.Code)
		assert.NotContains(t, uncertain.Body.String(), "退款已确认")
		assert.Contains(t, uncertain.Body.String(), "generation_failed")
		return
	}
	expectedRows := int64(1)
	if rejected {
		if condition == "capacity" {
			policy, e := model.GetMediaConcurrencyPolicy(t.Context())
			require.NoError(t, e)
			defaults := policy.ProviderDefaults["ycapi"]
			defaults.Image = 1
			policy.ProviderDefaults["ycapi"] = defaults
			_, e = model.SaveMediaConcurrencyPolicy(t.Context(), policy.Revision, policy)
			require.NoError(t, e)
		} else {
			require.NoError(t, f.db.Model(&model.User{}).Where("id = ?", 792).Update("quota", 0).Error)
		}
		rejectedRequest := map[string]any{}
		for k, v := range request {
			rejectedRequest[k] = v
		}
		rejectedRequest["client_operation_id"] = "b80e9581-79df-49b7-9faa-40c3d93415f6"
		payload, _ := common.Marshal(rejectedRequest)
		quoteReply := nativeRequest(t, "POST", "/v1/media-v2/quotes", string(payload), "h3routermember")
		require.Equal(t, 200, quoteReply.Code, quoteReply.Body.String())
		var decoded map[string]any
		require.NoError(t, common.Unmarshal(quoteReply.Body.Bytes(), &decoded))
		failedQuote := decoded["data"].(map[string]any)
		submitPayload, _ := common.Marshal(map[string]any{"quote_id": failedQuote["quote_id"], "client_operation_id": rejectedRequest["client_operation_id"], "request_sha256": failedQuote["request_sha256"]})
		refused := nativeRequest(t, "POST", "/v1/media-v2/tasks", string(submitPayload), "h3routermember")
		require.Equal(t, 200, refused.Code, refused.Body.String())
		require.NoError(t, common.Unmarshal(refused.Body.Bytes(), &decoded))
		refusedTask := decoded["data"].(map[string]any)["task"].(map[string]any)
		require.Equal(t, "failed", refusedTask["status"], refused.Body.String())
		require.Equal(t, "not_submitted", refusedTask["submission_state"])
		require.Equal(t, false, refusedTask["charged"])
		expectedCode := "media_capacity_full"
		if condition == "balance" {
			expectedCode = "insufficient_quota"
		}
		require.Equal(t, expectedCode, refusedTask["failure"].(map[string]any)["code"])
		refusedAgain := nativeRequest(t, "POST", "/v1/media-v2/tasks", string(submitPayload), "h3routermember")
		require.Equal(t, 200, refusedAgain.Code, refusedAgain.Body.String())
		require.Contains(t, refusedAgain.Body.String(), refusedTask["id"])
		require.Contains(t, refusedAgain.Body.String(), `"replayed":true`)
		failedRow := f.task(t, refusedTask["id"].(string))
		require.Zero(t, failedRow.Quota)
		require.Empty(t, failedRow.PrivateData.UpstreamTaskID)
		require.EqualValues(t, 1, posts.Load(), "rejected operations must not reach provider")
		var consumeCount int64
		require.NoError(t, f.logDB.Model(&model.Log{}).Where("user_id = ? AND type = ?", 792, model.LogTypeConsume).Count(&consumeCount).Error)
		require.EqualValues(t, 1, consumeCount, "only the first successful synthetic request is charged")
		expectedRows = 2
	}
	acceptedOperation := nativeRequest(t, "GET", "/v1/media-v2/operations/646b0609-72ba-4682-bc61-7c02a160b14c", "", "h3routermember")
	require.Equal(t, 200, acceptedOperation.Code, acceptedOperation.Body.String())
	var acceptedEnvelope map[string]any
	require.NoError(t, common.Unmarshal(acceptedOperation.Body.Bytes(), &acceptedEnvelope))
	acceptedData := acceptedEnvelope["data"].(map[string]any)
	require.Equal(t, acceptedData["task"], acceptedData["quote"].(map[string]any)["task"], "accepted nested quote must carry the identical original task")
	// Receipt-first survives expired quote, disabled model/route and local files.
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("client_op_id = ?", request["client_operation_id"]).Update("expires_at", 1).Error)
	again := nativeRequest(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember")
	require.Equal(t, 200, again.Code, again.Body.String())
	require.Contains(t, again.Body.String(), `"replayed":true`)
	require.Contains(t, again.Body.String(), task["id"])
	if batch {
		original := f.request(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember")
		require.Equal(t, 200, original.Code, original.Body.String())
		require.Contains(t, original.Body.String(), `"replayed":true`)
		require.Contains(t, original.Body.String(), task["id"])
		require.EqualValues(t, 1, posts.Load(), "accepted original receipt is resolved before caller feature gate")
	}
	denied := nativeRequest(t, "GET", "/v1/media-v2/operations/646b0609-72ba-4682-bc61-7c02a160b14c", "", "h3routeradmin")
	require.Equal(t, 404, denied.Code, denied.Body.String())
	if batch {
		beforePartial := f.task(t, task["id"].(string))
		require.Positive(t, beforePartial.Quota)
		var quoted model.MediaGenerationQuote
		require.NoError(t, f.db.Where("quote_id = ?", q["quote_id"]).Take(&quoted).Error)
		require.EqualValues(t, quoted.ReserveQuota, beforePartial.Quota)
		walletReserved, tokenReserved := mediaGenerationMemberBalance(t, f)
		require.EqualValues(t, beforePartial.Quota, walletBeforeSubmit-walletReserved)
		require.EqualValues(t, beforePartial.Quota, tokenBeforeSubmit-tokenReserved)
		batchPoll.Store(-1)
		service.RunTaskPollingOnce(context.Background(), nil)
		unknown := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
		require.Equal(t, 200, unknown.Code, unknown.Body.String())
		require.Contains(t, unknown.Body.String(), `"status":"unknown"`)
		require.NoError(t, common.Unmarshal(unknown.Body.Bytes(), &batchUnknown))
		require.Equal(t, beforePartial.Quota, f.task(t, task["id"].(string)).Quota)
		batchPoll.Store(0)
		service.RunTaskPollingOnce(context.Background(), nil)
		partial := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
		require.Equal(t, 200, partial.Code, partial.Body.String())
		require.NoError(t, common.Unmarshal(partial.Body.Bytes(), &batchPartial))
		partialTask := batchPartial["data"].(map[string]any)["task"].(map[string]any)
		require.Equal(t, "unknown", partialTask["status"], partial.Body.String())
		require.Equal(t, false, partialTask["is_final"])
		require.Equal(t, "partial", partialTask["batch"].(map[string]any)["completeness"])
		require.EqualValues(t, 1, partialTask["batch"].(map[string]any)["received_main_output_count"], "duplicate alias, preview and layer cannot satisfy the missing second video")
		require.Empty(t, partialTask["artifacts"], "partial original URLs are retained but bytes are not exposed as complete")
		retained := f.task(t, task["id"].(string))
		require.Equal(t, beforePartial.Quota, retained.Quota, "incomplete output must retain reservation without fake settlement")
		require.Contains(t, string(retained.PrivateData.PluginState), "main_outputs_missing")
		a, b := mediaGenerationMemberBalance(t, f)
		require.Equal(t, walletReserved, a)
		require.Equal(t, tokenReserved, b)
		repeat := nativeRequest(t, "POST", "/v1/media-v2/tasks", string(wire), "h3routermember")
		require.Equal(t, 200, repeat.Code, repeat.Body.String())
		require.Contains(t, repeat.Body.String(), `"replayed":true`)
		require.EqualValues(t, 1, posts.Load(), "unknown original receipt never resubmits vendor work")
		batchPoll.Store(1)
		service.RunTaskPollingOnce(context.Background(), nil)
		failedWithOutput := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
		require.Equal(t, 200, failedWithOutput.Code, failedWithOutput.Body.String())
		require.Contains(t, failedWithOutput.Body.String(), `"status":"unknown"`, "provider failure plus existing main output is contradictory, not an automatic full refund")
		require.NoError(t, common.Unmarshal(failedWithOutput.Body.Bytes(), &batchContradictory))
		still := f.task(t, task["id"].(string))
		require.Equal(t, beforePartial.Quota, still.Quota)
		a, b = mediaGenerationMemberBalance(t, f)
		require.Equal(t, walletReserved, a)
		require.Equal(t, tokenReserved, b)
		batchPoll.Store(3)
		service.RunTaskPollingOnce(context.Background(), nil)
		extra := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
		require.Equal(t, 200, extra.Code, extra.Body.String())
		require.Contains(t, extra.Body.String(), `"completeness":"mismatch"`)
		require.Contains(t, extra.Body.String(), `"status":"unknown"`)
		require.NoError(t, common.Unmarshal(extra.Body.Bytes(), &batchExcess))
		require.Equal(t, beforePartial.Quota, f.task(t, task["id"].(string)).Quota)
		for _, phase := range []int64{4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14} {
			batchPoll.Store(phase)
			service.RunTaskPollingOnce(context.Background(), nil)
			receipt := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
			require.Equal(t, 200, receipt.Code, receipt.Body.String())
			require.Contains(t, receipt.Body.String(), `"status":"unknown"`, "ambiguous/out-of-range upstream output index cannot falsely complete")
			var decoded map[string]any
			require.NoError(t, common.Unmarshal(receipt.Body.Bytes(), &decoded))
			invalidOutputReceipts = append(invalidOutputReceipts, map[string]any{"phase": phase, "receipt": decoded})
			require.Equal(t, beforePartial.Quota, f.task(t, task["id"].(string)).Quota)
		}
		batchPoll.Store(2)
	}
	service.RunTaskPollingOnce(context.Background(), nil)
	statusReply := nativeRequest(t, "GET", "/v1/media-v2/tasks/"+task["id"].(string), "", "h3routermember")
	require.Equal(t, 200, statusReply.Code, statusReply.Body.String())
	require.NoError(t, common.Unmarshal(statusReply.Body.Bytes(), &result))
	completed := result["data"].(map[string]any)["task"].(map[string]any)
	require.Equal(t, "succeeded", completed["status"], statusReply.Body.String())
	artifacts := completed["artifacts"].([]any)
	expectedCount := 3
	if kind == "video" {
		expectedCount = 1
	}
	if batch {
		expectedCount = 7
		complete := completed["batch"].(map[string]any)
		require.Equal(t, "complete", complete["completeness"])
		require.EqualValues(t, 2, complete["received_main_output_count"])
		require.Equal(t, "main", artifacts[0].(map[string]any)["role"])
		require.Equal(t, "duplicate", artifacts[1].(map[string]any)["role"])
		require.Equal(t, "duplicate", artifacts[2].(map[string]any)["role"])
		require.Equal(t, "preview", artifacts[3].(map[string]any)["role"])
		require.Equal(t, "main-1", artifacts[3].(map[string]any)["output_id"], "provider index1 points to canonicalfirst main A, not encountered second main B")
		require.EqualValues(t, 0, artifacts[3].(map[string]any)["output_index"])
		require.Equal(t, "auxiliary", artifacts[4].(map[string]any)["role"])
		require.Equal(t, "auxiliary", artifacts[5].(map[string]any)["role"])
		require.Equal(t, "file", artifacts[5].(map[string]any)["type"], "untyped carrier must never be inferred as a fulfilled video output")
		require.Equal(t, "main", artifacts[6].(map[string]any)["role"])
		require.Equal(t, "main-2", artifacts[6].(map[string]any)["output_id"])
	}
	require.Len(t, artifacts, expectedCount)
	for _, raw := range artifacts {
		artifact := raw.(map[string]any)
		key := artifact["key"].(string)
		endpoint := "/v1/tasks/" + task["id"].(string) + "/artifacts/" + key + "/content"
		download := nativeRequest(t, "GET", endpoint, "", "h3routermember")
		require.Equal(t, 200, download.Code, download.Body.String())
		require.NotEmpty(t, download.Body.Bytes())
		head := nativeRequest(t, "HEAD", endpoint, "", "h3routermember")
		require.Equal(t, 200, head.Code, head.Body.String())
		require.Zero(t, head.Body.Len())
		rr := httptest.NewRequest("GET", endpoint, nil)
		rr.Header.Set("Authorization", "Bearer sk-h3routermember")
		rr.Header.Set("Range", "bytes=0-15")
		rw := httptest.NewRecorder()
		f.engine.ServeHTTP(rw, rr)
		require.Equal(t, 206, rw.Code, rw.Body.String())
		require.Len(t, rw.Body.Bytes(), 16)
		require.Equal(t, download.Body.Bytes()[:16], rw.Body.Bytes())
	}
	require.EqualValues(t, 1, posts.Load())
	require.EqualValues(t, 1, uploads.Load())
	expectedQuotes := int64(1)
	if condition == "" {
		expectedQuotes++
	}
	if rejected {
		expectedQuotes = 2
	}
	if batch {
		expectedQuotes = 3
	}
	require.EqualValues(t, expectedQuotes, quotes.Load())
	require.EqualValues(t, expectedQuotes, balanceReads.Load())
	var count int64
	require.NoError(t, f.db.Model(&model.Task{}).Where("user_id = ? AND platform = ?", 792, "ycapi").Count(&count).Error)
	require.EqualValues(t, expectedRows, count)
	var admissions int64
	require.NoError(t, f.db.Model(&model.MediaAdmission{}).Where("channel_id = ?", ch.Id).Count(&admissions).Error)
	require.EqualValues(t, expectedRows, admissions)
	if batch {
		row := f.task(t, task["id"].(string))
		walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
		require.EqualValues(t, row.Quota, walletBeforeSubmit-walletAfter)
		require.EqualValues(t, row.Quota, tokenBeforeSubmit-tokenAfter)
		var funding []model.WalletFundingRequest
		require.NoError(t, f.db.Where("user_id = ?", 792).Find(&funding).Error)
		require.Len(t, funding, 1, "one aggregate batch has one funding identity")
		require.EqualValues(t, row.Quota, funding[0].Quota)
		var logs []model.Log
		require.NoError(t, f.logDB.Where("user_id = ? AND type = ?", 792, model.LogTypeConsume).Find(&logs).Error)
		require.Len(t, logs, 1)
		require.Equal(t, row.Quota, logs[0].Quota)
		var frozen service.MediaGenerationFrozen
		var frozenQuote model.MediaGenerationQuote
		require.NoError(t, f.db.Where("quote_id = ?", q["quote_id"]).Take(&frozenQuote).Error)
		require.NoError(t, common.UnmarshalJsonStr(string(frozenQuote.UsageFactsJSON), &frozen))
		require.NotNil(t, frozen.VendorCost)
		require.Equal(t, "7.2", frozen.VendorCost.PerUSD)
		require.Equal(t, "0.02", frozen.VendorCost.MaximumCredits)
		require.NotNil(t, frozen.StrictMargin)
		require.Equal(t, 0.02, frozen.Facts["vendor_credits"])
		require.Equal(t, frozen.Facts, row.PrivateData.BillingContext.TieredSnapshot.UsageFacts,
			"unmeasured supplier usage retains the frozen bound and must never be zeroed")
		if dir := os.Getenv("YC_COMPLETION_BATCH_FIXTURE_OUTPUT"); dir != "" {
			require.NoError(t, os.MkdirAll(dir, 0700))
			proof := map[string]any{"schema_version": 1, "synthetic_only": true, "real_supplier_qualified": false, "meter": quantity, "catalog": models, "quote": q, "partial": batchPartial, "transport_unknown": batchUnknown, "contradictory_failed_with_outputs": batchContradictory, "excess_outputs": batchExcess, "maximum_quote": batchMaxQuote, "legacy_single_quote": batchLegacySingleQuote, "invalid_output_receipts": invalidOutputReceipts, "complete": result, "requested_count": 2, "invoke_posts": posts.Load(), "task_rows": count, "admissions": admissions, "funding_requests": len(funding), "consume_rows": len(logs), "quota": row.Quota, "wallet_delta": walletBeforeSubmit - walletAfter, "token_delta": tokenBeforeSubmit - tokenAfter, "facts": frozen.Facts, "all_artifacts_downloaded": true, "partial_downloads_supported": false}
			raw, e := common.Marshal(proof)
			require.NoError(t, e)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "native-batch-"+condition+".json"), raw, 0600))
		}
	}
}

func mediaGenerationMemberBalance(t *testing.T, f *h3RouterFixture) (int, int) {
	t.Helper()
	var user model.User
	var token model.Token
	require.NoError(t, f.db.First(&user, 792).Error)
	require.NoError(t, f.db.First(&token, 792).Error)
	return user.Quota, token.RemainQuota
}

// This explicitly opted-in06fc recording imports reviewed definitions unchanged
// into a new synthetic SQLite environment. Producer envelopes are never reused
// as controller responses, and no generation or task submission is made.
func TestMediaGenerationV2Current06fcReviewedCatalogController(t *testing.T) {
	input, output := os.Getenv("YC_06FC_CURRENT_CATALOG_INPUT"), os.Getenv("YC_06FC_CURRENT_CATALOG_OUTPUT")
	if input == "" && output == "" {
		t.Skip("requires explicit new06fc reviewed input and unused controller recording directory")
	}
	require.True(t, filepath.IsAbs(input) && filepath.IsAbs(output))
	require.True(t, strings.HasSuffix(filepath.Dir(output), "/yunshu-release-20261130/review-config-r01"))
	runNumber, parseErr := strconv.Atoi(strings.TrimPrefix(filepath.Base(output), "controller-r"))
	require.NoError(t, parseErr)
	require.True(t, len(filepath.Base(output)) == len("controller-r01") && runNumber >= 1 && runNumber <= 99)
	info, err := os.Stat(input)
	require.NoError(t, err)
	require.LessOrEqual(t, info.Size(), int64(8<<20))
	raw, err := os.ReadFile(input)
	require.NoError(t, err)
	const inputSHA = "6c1d471afd244bdf6cb89b00d45795d818d6169d4c3ba2e885a5038f21853bb7"
	require.Equal(t, inputSHA, fmt.Sprintf("%x", sha256.Sum256(raw)))
	var reviewed struct {
		RequestID           string                     `json:"request_id"`
		ReviewOnly          bool                       `json:"review_only"`
		CanApply            bool                       `json:"can_apply"`
		PaidSubmissions     int                        `json:"new_paid_submissions"`
		ProductionMutations int                        `json:"production_mutations"`
		Definitions         []model.ModelConfiguration `json:"definitions"`
	}
	require.NoError(t, common.Unmarshal(raw, &reviewed))
	require.Equal(t, "06fc4894-1bfa-4f99-94ad-0dcf2d11f1ee", reviewed.RequestID)
	require.True(t, reviewed.ReviewOnly)
	require.False(t, reviewed.CanApply)
	require.Zero(t, reviewed.PaidSubmissions)
	require.Zero(t, reviewed.ProductionMutations)
	require.Len(t, reviewed.Definitions, 75)
	require.Empty(t, os.Getenv("TEST_H3_SQL_DSN"), "this new catalog recording uses only its own default SQLite")
	require.Empty(t, os.Getenv("TEST_H3_LOG_SQL_DSN"))
	require.NoError(t, os.Mkdir(output, 0700), "never overwrite an earlier recording")
	writeEvidence := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(output, name)
		file, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, e)
		_, e = file.Write(data)
		require.NoError(t, e)
		require.NoError(t, file.Sync())
		require.NoError(t, file.Close())
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	f := newH3RouterFixture(t, 0)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	t.Setenv("MEDIA_ASSET_STORAGE_DIR", t.TempDir())
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", strconv.Itoa(50<<20))
	oldFX := operation_setting.USDExchangeRate
	operation_setting.USDExchangeRate = 7.3
	t.Cleanup(func() { operation_setting.USDExchangeRate = oldFX })
	f.engine = gin.New()
	f.engine.Use(middleware.RequestId())
	SetRouter(f.engine, WebAssets{})
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	require.Equal(t, "1.0.6", plugin.Meta.Version)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	var outbound atomic.Int64
	var syntheticQuoteHTTP func(*http.Request) (*http.Response, error)
	deny := imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		outbound.Add(1)
		if syntheticQuoteHTTP != nil {
			return syntheticQuoteHTTP(r)
		}
		return nil, fmt.Errorf("new06fc catalog fixture denies every supplier request")
	})
	clients := map[*http.Client]http.RoundTripper{}
	for _, client := range []*http.Client{service.GetHttpClient(), service.GetSSRFProtectedHTTPClient(), http.DefaultClient} {
		if _, exists := clients[client]; !exists {
			clients[client] = client.Transport
			client.Transport = deny
		}
	}
	oldDefaultTransport := http.DefaultTransport
	http.DefaultTransport = deny
	t.Cleanup(func() {
		for client, transport := range clients {
			client.Transport = transport
		}
		http.DefaultTransport = oldDefaultTransport
	})
	names, expected, legacy := []string{}, map[string]string{}, map[string]bool{}
	for _, def := range reviewed.Definitions {
		require.NotContains(t, expected, def.ModelName)
		require.NotNil(t, def.MediaExecution)
		require.NotNil(t, def.MediaExecution.PriceExamples)
		require.NotNil(t, def.MediaExecution.PriceExamples.CostConversion)
		require.Equal(t, "7.2", def.MediaExecution.PriceExamples.CostConversion.PerUSD)
		require.Equal(t, "7.3", def.MediaExecution.PriceExamples.CostConversion.CNYPerUSD)
		for _, route := range def.Routes {
			require.Equal(t, 46, route.ChannelID)
			require.Contains(t, []string{"default", "product"}, route.Group)
		}
		names = append(names, def.ModelName)
		expected[def.ModelName] = service.MediaGenerationDigest(def)
		if def.MediaExecution.LegacyPolicy == "preserve" {
			legacy[def.ModelName] = true
		}
	}
	require.Len(t, legacy, 16)
	base := "https://ycapi.token6688.com"
	channel := model.Channel{Id: 46, Type: constant.ChannelTypeTaskPlugin, Key: "placeholder06fc-catalog-only-no-vendor-access", Name: "New06fc synthetic controller catalog only", Models: strings.Join(names, ","), Group: "default,product", Status: common.ChannelStatusEnabled, BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, channel.Insert())
	model.InitChannelCache()
	var revision string
	for _, def := range reviewed.Definitions {
		current, e := model.GetModelConfigurationSnapshot(def.ModelName)
		require.NoError(t, e)
		require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, def), def.ModelName)
		saved, e := model.GetModelConfigurationSnapshot(def.ModelName)
		require.NoError(t, e)
		require.NotNil(t, saved.Entries[0].Draft)
		require.Equal(t, expected[def.ModelName], service.MediaGenerationDigest(saved.Entries[0].Draft.Definition), "normal draft preserves the actual reviewed definition unchanged: %s", def.ModelName)
		revision = saved.Revision
	}
	require.NoError(t, model.PublishModelConfigurations(revision, names, ""))
	records, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	require.Len(t, records, 75)
	for name, record := range records {
		require.Equal(t, expected[name], service.MediaGenerationDigest(record.Definition), name)
	}
	model.RefreshPricing()
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	recordings := []map[string]any{}
	get := func(name, path, pricingVersion, batchVersion string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer sk-h3routermember")
		req.Header.Set("X-Yunshu-Media-Pricing-Version", pricingVersion)
		req.Header.Set(service.MediaGenerationBatchClientVersionHeader, batchVersion)
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, req)
		sha := writeEvidence(name+".response.raw.json", response.Body.Bytes())
		recordings = append(recordings, map[string]any{"method": "GET", "path": path, "request_headers": map[string]string{"X-Yunshu-Media-Pricing-Version": pricingVersion, service.MediaGenerationBatchClientVersionHeader: batchVersion}, "status": response.Code, "body_file": name + ".response.raw.json", "body_sha256": sha, "body_bytes": response.Body.Len(), "response_headers": map[string]string{"Content-Type": response.Header().Get("Content-Type"), "Cache-Control": response.Header().Get("Cache-Control"), common.RequestIdKey: response.Header().Get(common.RequestIdKey)}})
		require.Equal(t, 200, response.Code, response.Body.String())
		var body map[string]any
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
		require.Equal(t, true, body["success"])
		return body
	}
	pricing := get("API-PRICING", "/api/pricing", "2", "2")
	v1 := get("MEDIA-V2-MODELS-P1-B1", "/v1/media-v2/models", "1", "1")
	v2 := get("MEDIA-V2-MODELS-P2-B2", "/v1/media-v2/models", "2", "2")
	require.Zero(t, outbound.Load(), "all three controller catalog reads must be pure; no supplier IO")
	versions := map[string]string{}
	kinds, priceCount := map[string]int{}, 0
	for _, item := range v2["data"].(map[string]any)["models"].([]any) {
		m := item.(map[string]any)
		id := m["id"].(string)
		require.Contains(t, expected, id)
		require.NotContains(t, versions, id)
		versions[id] = m["model_version"].(string)
		require.NotEmpty(t, versions[id])
		kinds[m["kind"].(string)]++
		rows := m["pricing"].(map[string]any)["specification_rows"].([]any)
		require.NotEmpty(t, rows, id)
		priceCount++
		for _, value := range rows {
			row := value.(map[string]any)
			for _, key := range []string{"unit_price_cny", "total_cny"} {
				amount, e := strconv.ParseFloat(row[key].(string), 64)
				require.NoError(t, e, id+"."+key)
				require.Greater(t, amount, float64(0), id+"."+key)
			}
		}
	}
	require.Len(t, versions, 75)
	require.Equal(t, map[string]int{"image": 31, "video": 44}, kinds)
	require.Equal(t, 75, priceCount)
	oldModels := v1["data"].(map[string]any)["models"].([]any)
	require.Len(t, oldModels, 75)
	for _, item := range oldModels {
		m := item.(map[string]any)
		id := m["id"].(string)
		require.Equal(t, versions[id], m["model_version"], id)
		rows, _ := m["pricing"].(map[string]any)["specification_rows"].([]any)
		for _, value := range rows {
			row := value.(map[string]any)
			require.Contains(t, []string{"per_video", "per_second"}, row["billing_unit"])
			require.NotContains(t, row, "material_quantities")
		}
	}
	pricingRows := pricing["data"].([]any)
	require.Len(t, pricingRows, len(legacy), "normal pricing retains only the16 preserved legacy cards in this75-only synthetic DB")
	for _, value := range pricingRows {
		row := value.(map[string]any)
		name := row["model_name"].(string)
		require.True(t, legacy[name], name)
		require.Equal(t, versions[name], row["model_config_version"], "same DB native/legacy catalogs share the actual execution version: %s", name)
	}
	privateFields := map[string]bool{"cost_conversion": true, "per_usd": true, "cny_per_usd": true, "native_cost_cny_per_usd": true, "balance_evidence_sha256": true, "vendor_cost": true, "vendorCost": true, "maximum_credits": true, "required_freeze_rmb": true, "strict_margin": true, "cost_cny": true}
	var checkPrivate func(any)
	checkPrivate = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				require.False(t, privateFields[key], "private supplier cost field leaked: %s", key)
				checkPrivate(child)
			}
		case []any:
			for _, child := range value {
				checkPrivate(child)
			}
		}
	}
	for _, body := range []map[string]any{pricing, v1, v2} {
		checkPrivate(body)
	}
	// This negative probe is explicitly synthetic. Only its pinned estimate is
	// reused from the current free evidence. The dry-run shape and missing rate
	// are local injections, never claims of a real supplier dry-run response.
	catalogOutbound := outbound.Load()
	estimatePath := filepath.Join(filepath.Dir(input), "DERIVED-ESTIMATES-75.json")
	estimateRaw, err := os.ReadFile(estimatePath)
	require.NoError(t, err)
	const estimateSHA = "6dc0a581166b1905ad7b1b5c254558b765377551e6c7ac2b216f37abe6f8ac35"
	require.Equal(t, estimateSHA, fmt.Sprintf("%x", sha256.Sum256(estimateRaw)))
	var estimates struct {
		Results []struct {
			Model    string         `json:"model"`
			Estimate map[string]any `json:"estimate"`
		} `json:"results"`
	}
	require.NoError(t, common.Unmarshal(estimateRaw, &estimates))
	var wanEstimate map[string]any
	for _, row := range estimates.Results {
		if row.Model == "wan-3-0" {
			wanEstimate = row.Estimate
		}
	}
	require.NotNil(t, wanEstimate)
	var wanDefinition model.ModelConfiguration
	for _, def := range reviewed.Definitions {
		if def.ModelName == "ycapi-wan-3-0" {
			wanDefinition = def
		}
	}
	require.NotNil(t, wanDefinition.MediaExecution)
	lane := wanDefinition.MediaExecution.PriceExamples.LaneID
	quoteParameters := maps.Clone(wanDefinition.MediaExecution.PriceExamples.Rows[0].Parameters)
	quoteParameters["prompt"] = "New06fc synthetic free-quote refusal only; a quiet mountain landscape."
	var estimateCalls, dryRunCalls, balanceCalls, unexpectedCalls int
	syntheticQuoteHTTP = func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "ycapi.token6688.com" {
			unexpectedCalls++
			return nil, fmt.Errorf("synthetic quote blocks every unreviewed host")
		}
		var body map[string]any
		switch r.URL.Path {
		case "/v1/pricing-estimate":
			estimateCalls++
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			require.Equal(t, "wan-3-0", request["model"])
			if pinned, exists := request["pinned_lane_id"]; exists {
				require.Equal(t, lane, pinned)
			}
			for key, selected := range wanDefinition.MediaExecution.PriceExamples.Rows[0].Parameters {
				require.Equal(t, selected, request["params"].(map[string]any)[key], key)
			}
			body = wanEstimate // Pinned evidence is a synthetic scheduler-head input too.
		case "/api/v1/model-runtime/dry-run":
			dryRunCalls++
			var request map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &request))
			require.Equal(t, lane, request["lane_id"])
			body = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": lane, "modality": "video", "wire": map[string]any{"channel_id": lane, "method": "POST", "body": request["params"]}}
		case "/v1/skills/balance":
			balanceCalls++
			body = map[string]any{"credits": map[string]any{"unit": "CREDIT"}}
		default:
			unexpectedCalls++
			return nil, fmt.Errorf("synthetic quote forbids submit and every other endpoint")
		}
		encoded, e := common.Marshal(body)
		require.NoError(t, e)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(encoded)), Request: r}, nil
	}
	quoteRequest := service.MediaGenerationRequest{ClientOperationID: uuid.NewString(), Model: "ycapi-wan-3-0", ModelVersion: versions["ycapi-wan-3-0"], Intent: ycapi.MediaIntentText, Parameters: quoteParameters, Assets: map[string][]string{}}
	quoteRaw, err := common.Marshal(quoteRequest)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/v1/media-v2/quotes", bytes.NewReader(quoteRaw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-h3routermember")
	req.Header.Set("X-Yunshu-Media-Pricing-Version", "2")
	req.Header.Set(service.MediaGenerationBatchClientVersionHeader, "2")
	quoteResponse := httptest.NewRecorder()
	f.engine.ServeHTTP(quoteResponse, req)
	quoteResponseSHA := writeEvidence("PRICE-ERROR-R02.response.raw.json", quoteResponse.Body.Bytes())
	require.Equal(t, 422, quoteResponse.Code, quoteResponse.Body.String())
	var quoteError map[string]any
	require.NoError(t, common.Unmarshal(quoteResponse.Body.Bytes(), &quoteError))
	require.Equal(t, false, quoteError["success"])
	require.Equal(t, "price_policy_unavailable", quoteError["error"].(map[string]any)["code"])
	require.Equal(t, "当前模型价格暂不可用，请联系管理员。", quoteError["error"].(map[string]any)["message"])
	require.NotEmpty(t, quoteError["request_id"])
	for _, field := range []string{"retryable", "task_accepted", "upstream_called", "rejected_before_billing"} {
		require.NotContains(t, quoteError, field)
	}
	require.Equal(t, 2, estimateCalls)
	require.Equal(t, 1, dryRunCalls)
	require.Equal(t, 1, balanceCalls)
	require.Zero(t, unexpectedCalls)
	require.EqualValues(t, 4, outbound.Load()-catalogOutbound)
	checkPrivate(quoteError)
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}, &model.MediaGenerationQuote{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		require.Zero(t, count)
	}
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	require.Equal(t, walletBefore, walletAfter)
	require.Equal(t, tokenBefore, tokenAfter)
	quoteProof := map[string]any{"schema_version": 1, "scope_id": reviewed.RequestID, "classification": "ACTUAL_GO_CONTROLLER_422_FROM_EXPLICIT_SYNTHETIC_FREE_SUPPLIER_RESPONSES_NOT_REAL_DRY_RUN", "method": "POST", "path": "/v1/media-v2/quotes", "request_body": quoteRequest, "request_body_sha256": fmt.Sprintf("%x", sha256.Sum256(quoteRaw)), "status": quoteResponse.Code, "response_body_file": "PRICE-ERROR-R02.response.raw.json", "response_body_sha256": quoteResponseSHA, "response_body": quoteResponse.Body.String(), "pinned_estimate_evidence_file_sha256": estimateSHA, "dry_run": "synthetic exact local shape; not a real supplier response", "balance": "synthetic CREDIT with per_usd deliberately absent", "estimates": estimateCalls, "dry_runs": dryRunCalls, "balance_reads": balanceCalls, "unexpected_http": unexpectedCalls, "actual_supplier_network_requests": 0, "invoke_posts": 0, "new_tasks": 0, "new_funding_requests": 0}
	quoteProofRaw, err := common.Marshal(quoteProof)
	require.NoError(t, err)
	writeEvidence("PRICE-ERROR-R02.json", append(quoteProofRaw, '\n'))
	manifest := map[string]any{"schema_version": 1, "scope_id": reviewed.RequestID, "classification": "ACTUAL_GO_CONTROLLER_RESPONSES_IN_NEW_SYNTHETIC_SQLITE_NOT_LIVE_NOT_GENERATION", "input_file_sha256": inputSHA, "definitions_imported_unchanged": 75, "plugin_version": plugin.Meta.Version, "assembled_plugin_source_sha256": plugin.SourceHash, "recordings": recordings, "native_models": len(versions), "native_kinds": kinds, "native_v2_priced": priceCount, "legacy_pricing_rows": len(pricingRows), "same_DB_model_versions_match": true, "catalog_supplier_outbound_attempts": catalogOutbound, "synthetic_free_http_interceptions": outbound.Load() - catalogOutbound, "actual_supplier_network_requests": 0, "new_tasks": 0, "new_funding_requests": 0, "new_quotes": 0, "wallet_token_unchanged": true, "free_quote_422_probe": "PRICE-ERROR-R02.json: actual controller result from explicit synthetic dry-run/missing-balance responses; never a real supplier dry-run claim", "producer_embedded_envelopes_not_used_as_controller_bodies": true}
	encoded, err := common.Marshal(manifest)
	require.NoError(t, err)
	writeEvidence("CONTROLLER-RECORDINGS-R01.json", append(encoded, '\n'))
	t.Logf("new06fc actual controller catalog75 image31/video44 priced75 legacy%d outbound%d", len(pricingRows), catalogOutbound)
}

// A new parameter-rollout fixture imports only reviewed model definitions, never
// customer data or credentials. All writes use normal root-session draft CAS.
func TestMediaGenerationV2ParameterRolloutActualController(t *testing.T) {
	input, output := os.Getenv("TEST_PARAMETER_ROLLOUT_INPUT"), os.Getenv("TEST_PARAMETER_ROLLOUT_OUTPUT")
	runParameterRolloutActualController(t, input, output, "26f9984e020b06270122ebee6d430b125c2d25c501638c95d499dc06496327bc", 74)
}

func TestMediaGenerationV2ThreeParameterRolloutActualController(t *testing.T) {
	input, output := os.Getenv("TEST_THREE_PARAMETER_ROLLOUT_INPUT"), os.Getenv("TEST_THREE_PARAMETER_ROLLOUT_OUTPUT")
	runParameterRolloutActualController(t, input, output, "6742c76a5d148636557ddba905fdf3efff5540f1fbfb17d1aaf9105bac61d436", 3)
}

func runParameterRolloutActualController(t *testing.T, input, output, inputSHA string, expectedChanges int) {
	if input == "" && output == "" {
		t.Skip("requires the explicitly bound parameter-rollout input and a new output directory")
	}
	require.True(t, filepath.IsAbs(input) && filepath.IsAbs(output))
	raw, err := os.ReadFile(input)
	require.NoError(t, err)
	require.Equal(t, inputSHA, fmt.Sprintf("%x", sha256.Sum256(raw)))
	var original struct {
		Published map[string]model.PublishedModelConfiguration `json:"published"`
	}
	require.NoError(t, common.Unmarshal(raw, &original))
	require.Len(t, original.Published, 75)
	require.NoError(t, os.Mkdir(output, 0700), "never overwrite a prior controller recording")
	write := func(name string, raw []byte) {
		t.Helper()
		f, e := os.OpenFile(filepath.Join(output, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		require.NoError(t, e)
		_, e = f.Write(raw)
		require.NoError(t, e)
		require.NoError(t, f.Close())
	}
	f := unifiedConfigurationFixture(t)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	require.NoError(t, f.db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))
	oldFX := operation_setting.USDExchangeRate
	operation_setting.USDExchangeRate = 7.3
	t.Cleanup(func() { operation_setting.USDExchangeRate = oldFX })
	var outbound atomic.Int64
	deny := imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		outbound.Add(1)
		return nil, fmt.Errorf("parameter fixture denies all supplier IO")
	})
	clients := map[*http.Client]http.RoundTripper{}
	for _, c := range []*http.Client{service.GetHttpClient(), service.GetSSRFProtectedHTTPClient(), http.DefaultClient} {
		if _, ok := clients[c]; !ok {
			clients[c] = c.Transport
			c.Transport = deny
		}
	}
	oldTransport := http.DefaultTransport
	http.DefaultTransport = deny
	t.Cleanup(func() {
		for c, tr := range clients {
			c.Transport = tr
		}
		http.DefaultTransport = oldTransport
	})
	source, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	producer, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	require.Equal(t, "1.0.8", producer.Meta.Version)
	require.Equal(t, model.YCAPIThreeParameterRejectionSourceHash, producer.SourceHash)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	names := make([]string, 0, 75)
	for name := range original.Published {
		names = append(names, name)
	}
	slices.Sort(names)
	base := "https://ycapi.token6688.com"
	channel := model.Channel{Id: 46, Type: constant.ChannelTypeTaskPlugin, Key: "synthetic-parameter-only-no-supplier-key", Name: "Parameter rollout synthetic", Models: strings.Join(names, ","), Group: "default,product", Status: common.ChannelStatusEnabled, BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, channel.Insert())
	model.InitChannelCache()
	for _, name := range names {
		snapshot, e := model.GetModelConfigurationSnapshot(name)
		require.NoError(t, e)
		require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, original.Published[name].Definition), name)
	}
	snapshot, err := model.GetModelConfigurationSnapshot("")
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, names, ""))
	require.NoError(t, f.db.Model(&model.User{}).Where("id = ?", 791).Update("role", common.RoleRootUser).Error)
	login, err := service.CreateLoginSession(791, "password", "127.0.0.1", "parameter-rollout-synthetic")
	require.NoError(t, err)
	admin := func(method, path string, body any) []byte {
		t.Helper()
		raw, e := common.Marshal(body)
		require.NoError(t, e)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+login.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		f.engine.ServeHTTP(rr, req)
		require.Equal(t, 200, rr.Code, rr.Body.String())
		var envelope struct {
			Success bool `json:"success"`
		}
		require.NoError(t, common.Unmarshal(rr.Body.Bytes(), &envelope))
		require.True(t, envelope.Success, rr.Body.String())
		return bytes.Clone(rr.Body.Bytes())
	}
	planRaw := admin("GET", "/api/option/model_catalog/parameter_review", nil)
	var envelope struct {
		Data service.ModelParameterRolloutPlan `json:"data"`
	}
	require.NoError(t, common.Unmarshal(planRaw, &envelope))
	plan := envelope.Data
	require.True(t, plan.Ready, string(planRaw))
	require.Empty(t, plan.Blocked)
	require.Len(t, plan.Entries, expectedChanges)

	if expectedChanges == 3 {
		var actual []string
		for _, entry := range plan.Entries {
			actual = append(actual, entry.ModelName)
		}
		require.Equal(t, []string{"ycapi-grok-imagine-video", "ycapi-seedance-2-0-ecom-special", "ycapi-veo-4-omni"}, actual)
		require.Len(t, plan.Unchanged, 72)
	}
	write("PARAMETER-REVIEW.response.raw.json", planRaw)
	walletBefore, tokenBefore := mediaGenerationMemberBalance(t, f)
	var sessionsBefore int64
	require.NoError(t, f.db.Model(&model.UserSession{}).Count(&sessionsBefore).Error)
	revision := plan.Revision
	for _, entry := range plan.Entries {
		saved := admin("PUT", "/api/option/model_catalog/draft", map[string]any{"revision": revision, "base_version": entry.BaseVersion, "definition": entry.Definition})
		var next struct {
			Data model.ModelConfigurationSnapshot `json:"data"`
		}
		require.NoError(t, common.Unmarshal(saved, &next))
		revision = next.Data.Revision
	}
	readyRaw := admin("GET", "/api/option/model_catalog/parameter_review", nil)
	var ready struct {
		Data service.ModelParameterRolloutPlan `json:"data"`
	}
	require.NoError(t, common.Unmarshal(readyRaw, &ready))
	require.True(t, ready.Data.Ready)
	for _, entry := range ready.Data.Entries {
		require.Equal(t, "reusable", entry.DraftState)
	}
	selected := make([]string, 0, expectedChanges)
	for _, entry := range plan.Entries {
		selected = append(selected, entry.ModelName)
	}
	_ = admin("POST", "/api/option/model_catalog/publish", map[string]any{"revision": revision, "models": selected})
	afterRaw := admin("GET", "/api/option/model_catalog/parameter_review", nil)
	var after struct {
		Data service.ModelParameterRolloutPlan `json:"data"`
	}
	require.NoError(t, common.Unmarshal(afterRaw, &after))
	require.True(t, after.Data.Ready)
	require.Empty(t, after.Data.Entries, "GET after a lost publish response cannot propose another write")
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	require.Len(t, published, 75)
	for _, entry := range plan.Entries {
		require.Equal(t, entry.CandidateSHA256, service.MediaGenerationDigest(published[entry.ModelName].Definition), entry.ModelName)
	}

	if expectedChanges == 3 {
		changed := map[string]bool{}
		for _, entry := range plan.Entries {
			changed[entry.ModelName] = true
		}
		for id, old := range original.Published {
			next := published[id].Definition
			if !changed[id] {
				require.Equal(t, old.Definition, next, "untouched contract/config %s", id)
				continue
			}
			require.Equal(t, old.Definition.Pricing, next.Pricing, id)
			require.Equal(t, old.Definition.Routes, next.Routes, id)
			require.Equal(t, old.Definition.Parameters, next.Parameters, id)
		}
	}
	require.False(t, published["ycapi-magi-2-special"].Definition.Enabled)
	for _, header := range []string{"1", "2"} {
		req := httptest.NewRequest("GET", "/v1/media-v2/models", nil)
		req.Header.Set("Authorization", "Bearer sk-h3routermember")
		req.Header.Set("X-Yunshu-Media-Pricing-Version", header)
		req.Header.Set(service.MediaGenerationBatchClientVersionHeader, header)
		rr := httptest.NewRecorder()
		f.engine.ServeHTTP(rr, req)
		require.Equal(t, 200, rr.Code, rr.Body.String())
		var catalog struct {
			Success bool `json:"success"`
			Data    struct {
				Models []map[string]any `json:"models"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(rr.Body.Bytes(), &catalog))
		require.True(t, catalog.Success)
		require.Len(t, catalog.Data.Models, 74)
		for _, row := range catalog.Data.Models {
			require.NotEqual(t, "ycapi-magi-2-special", row["id"])
		}
		write("MEDIA-V2-MODELS-P"+header+"-B"+header+".response.raw.json", rr.Body.Bytes())
	}
	walletAfter, tokenAfter := mediaGenerationMemberBalance(t, f)
	require.Equal(t, walletBefore, walletAfter)
	require.Equal(t, tokenBefore, tokenAfter)
	var sessionsAfter, tasks, quotes int64
	require.NoError(t, f.db.Model(&model.UserSession{}).Count(&sessionsAfter).Error)
	require.Equal(t, sessionsBefore, sessionsAfter)
	require.NoError(t, f.db.Model(&model.Task{}).Count(&tasks).Error)
	require.Zero(t, tasks)
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Count(&quotes).Error)
	require.Zero(t, quotes)
	require.Zero(t, outbound.Load())
	report, e := common.Marshal(map[string]any{"classification": "ACTUAL_GO_ROUTER_SYNTHETIC_ONLY", "input_sha256": fmt.Sprintf("%x", sha256.Sum256(raw)), "saved_drafts": expectedChanges, "published_once": true, "published_identities": 75, "visible_native": 74, "producer_source_sha256": producer.SourceHash, "supplier_requests": outbound.Load(), "new_quotes": quotes, "new_tasks": tasks, "wallet_token_unchanged": true, "session_count_unchanged_after_fixture_login": true})
	require.NoError(t, e)
	write("RESULT.json", report)
}
