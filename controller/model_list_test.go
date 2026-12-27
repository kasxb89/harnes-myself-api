package controller

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCatalogHTTPRevalidation(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	withSelfUseModeDisabled(t)
	const name = "synthetic-catalog-573aad38"
	withModelListFixtureTariffs(t, name)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.Option{}))
	previousMemory := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = previousMemory })
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = maps.Clone(common.OptionMap)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	delete(common.OptionMap, model.ModelConfigurationKey)
	delete(common.OptionMap, "HeaderNavModules")
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	previousGroups, previousRatios := setting.UserUsableGroups2JSONString(), ratio_setting.GroupRatio2JSONString()
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousRatios))
	})
	users := []model.User{
		{Id: 57301, Username: "synthetic-catalog-a", AffCode: "catalog573a", Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1},
		{Id: 57302, Username: "synthetic-catalog-b", AffCode: "catalog573b", Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1},
	}
	require.NoError(t, db.Create(&users).Error)
	tokens := []model.Token{
		{UserId: users[0].Id, Key: "synthetic573a", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true},
		{UserId: users[1].Id, Key: "synthetic573b", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true},
	}
	require.NoError(t, db.Create(&tokens).Error)
	require.NoError(t, db.Create(&model.Ability{Model: name, Group: "default", ChannelId: 1, Enabled: true}).Error)
	model.InvalidatePricingCache()
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", "16777216")
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Header("Vary", "Origin"); c.Next() })
	engine.GET("/api/status", GetStatus)
	engine.GET("/api/pricing", middleware.HeaderNavModuleAuth("pricing"), GetPricing)
	engine.GET("/v1/models", middleware.TokenAuth(), func(c *gin.Context) { ListModels(c, constant.ChannelTypeOpenAI) })
	engine.GET("/v1/media-v2/models", middleware.TokenAuth(), MediaGenerationModels)
	type observation struct {
		Case         string   `json:"case"`
		Path         string   `json:"path"`
		Status       int      `json:"status"`
		ETag         string   `json:"etag"`
		CacheControl string   `json:"cache_control"`
		Vary         []string `json:"vary"`
		Body         string   `json:"body"`
		BodySHA256   string   `json:"body_sha256"`
	}
	var observed []observation
	read := func(label, path, key, etag string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		observed = append(observed, observation{label, path, w.Code, w.Header().Get("ETag"),
			w.Header().Get("Cache-Control"), w.Header().Values("Vary"), w.Body.String(), fmt.Sprintf("%x", sha256.Sum256(w.Body.Bytes()))})
		return w
	}
	initial := map[string]*httptest.ResponseRecorder{}
	for _, path := range []string{"/api/status", "/api/pricing", "/v1/models", "/v1/media-v2/models"} {
		key := ""
		if strings.HasPrefix(path, "/v1/") {
			key = tokens[0].Key
		}
		first := read("initial "+path, path, key, "", nil)
		require.Equal(t, http.StatusOK, first.Code, first.Body.String())
		require.Regexp(t, `^W/"[a-f0-9]{64}"$`, first.Header().Get("ETag"))
		assert.Equal(t, "private, no-cache", first.Header().Get("Cache-Control"))
		vary := strings.ToLower(strings.Join(first.Header().Values("Vary"), ","))
		for _, header := range []string{"Origin", "Authorization", "Cookie", "Accept-Encoding", "X-Api-Key", "Anthropic-Version", "X-Goog-Api-Key", "X-Yunshu-Model-Limits-Version", "X-Yunshu-Media-Batch-Version", "X-Yunshu-Media-Pricing-Version"} {
			assert.Contains(t, vary, strings.ToLower(header))
		}
		initial[path] = first
		for _, match := range []string{first.Header().Get("ETag"), `"not-matching", ` + strings.TrimPrefix(first.Header().Get("ETag"), "W/")} {
			unchanged := read("unchanged "+path, path, key, match, nil)
			assert.Equal(t, http.StatusNotModified, unchanged.Code, unchanged.Body.String())
			assert.Empty(t, unchanged.Body.Bytes())
			assert.Equal(t, first.Header().Get("ETag"), unchanged.Header().Get("ETag"))
			assert.Equal(t, first.Header().Values("Vary"), unchanged.Header().Values("Vary"))
		}
	}
	for _, path := range []string{"/v1/models", "/v1/media-v2/models"} {
		changedOwner := read("different authenticated owner "+path, path, tokens[1].Key, initial[path].Header().Get("ETag"), nil)
		assert.Equal(t, http.StatusOK, changedOwner.Code)
		assert.JSONEq(t, initial[path].Body.String(), changedOwner.Body.String())
		assert.NotEqual(t, initial[path].Header().Get("ETag"), changedOwner.Header().Get("ETag"))
		unauthorized := read("missing auth "+path, path, "", initial[path].Header().Get("ETag"), nil)
		assert.Equal(t, http.StatusUnauthorized, unauthorized.Code)
		assert.Empty(t, unauthorized.Header().Get("ETag"))
		assert.NotEmpty(t, unauthorized.Body.Bytes())
	}
	for _, test := range []struct{ path, header string }{
		{"/v1/models", service.ModelLimitsVersionHeader},
		{"/v1/media-v2/models", service.MediaGenerationBatchClientVersionHeader},
		{"/v1/media-v2/models", "X-Yunshu-Media-Pricing-Version"},
	} {
		fresh := read("negotiation "+test.header, test.path, tokens[0].Key, initial[test.path].Header().Get("ETag"), map[string]string{test.header: "2"})
		assert.Equal(t, http.StatusOK, fresh.Code)
		assert.NotEqual(t, initial[test.path].Header().Get("ETag"), fresh.Header().Get("ETag"))
		same := read("same negotiation "+test.header, test.path, tokens[0].Key, fresh.Header().Get("ETag"), map[string]string{test.header: "2"})
		assert.Equal(t, http.StatusNotModified, same.Code)
		assert.Empty(t, same.Body.Bytes())
	}
	previousSystemName := common.SystemName
	common.SystemName = "Synthetic current configuration 573aad38"
	t.Cleanup(func() { common.SystemName = previousSystemName })
	status := read("status configuration changed", "/api/status", "", initial["/api/status"].Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusOK, status.Code)
	assert.NotEqual(t, initial["/api/status"].Header().Get("ETag"), status.Header().Get("ETag"))
	assert.Contains(t, status.Body.String(), common.SystemName)
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", "33554432")
	native := read("native upload capacity changed", "/v1/media-v2/models", tokens[0].Key, initial["/v1/media-v2/models"].Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusOK, native.Code)
	assert.NotEqual(t, initial["/v1/media-v2/models"].Header().Get("ETag"), native.Header().Get("ETag"))
	assert.Contains(t, native.Body.String(), `"max_upload_bytes":33554432`)
	t.Setenv("MEDIA_GENERATION_MAX_UPLOAD_BYTES", "invalid")
	failed := read("native configuration error", "/v1/media-v2/models", tokens[0].Key, native.Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusServiceUnavailable, failed.Code)
	assert.Empty(t, failed.Header().Get("ETag"))
	assert.Equal(t, "private, no-store", failed.Header().Get("Cache-Control"))
	prices := ratio_setting.GetModelPriceCopy()
	prices[name] = 0.02
	priceJSON, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(priceJSON)))
	model.InvalidatePricingCache()
	priced := read("retail pricing changed", "/api/pricing", "", initial["/api/pricing"].Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusOK, priced.Code)
	assert.NotEqual(t, initial["/api/pricing"].Header().Get("ETag"), priced.Header().Get("ETag"))
	assert.NotEqual(t, initial["/api/pricing"].Body.String(), priced.Body.String())
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusManuallyDisabled).Error)
	for _, path := range []string{"/api/pricing", "/v1/models"} {
		key := ""
		if path == "/v1/models" {
			key = tokens[0].Key
		}
		changed := read("route disabled "+path, path, key, initial[path].Header().Get("ETag"), nil)
		assert.Equal(t, http.StatusOK, changed.Code)
		assert.NotEqual(t, initial[path].Header().Get("ETag"), changed.Header().Get("ETag"))
		assert.NotContains(t, changed.Body.String(), name)
	}
	require.NoError(t, db.Model(&model.Token{}).Where("id = ?", tokens[0].Id).Update("status", common.TokenStatusDisabled).Error)
	denied := read("token revoked", "/v1/models", tokens[0].Key, initial["/v1/models"].Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusUnauthorized, denied.Code)
	assert.Empty(t, denied.Header().Get("ETag"))
	common.OptionMapRWMutex.Lock()
	common.OptionMap["HeaderNavModules"] = `{"pricing":{"enabled":true,"requireAuth":true}}`
	common.OptionMapRWMutex.Unlock()
	denied = read("anonymous pricing now requires auth", "/api/pricing", "", initial["/api/pricing"].Header().Get("ETag"), nil)
	assert.Equal(t, http.StatusUnauthorized, denied.Code)
	assert.Empty(t, denied.Header().Get("ETag"))
	if directory := os.Getenv("TEST_CATALOG_REVALIDATION_OUTPUT_DIR"); directory != "" {
		body, err := common.Marshal(map[string]any{"synthetic": true, "layer": "actual controllers with normal TokenAuth/Nav middleware and in-memory synthetic DB; not production, provider or full native metadata qualification", "cases": observed, "native_model_count": 0, "generation_posts": 0, "provider_requests": 0})
		require.NoError(t, err)
		file, err := os.OpenFile(filepath.Join(directory, "ACTUAL-CONTROLLER-REVALIDATION-R01.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		require.NoError(t, err)
		_, err = file.Write(body)
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}
}

// This exporter uses a new synthetic database, normal draft validation and
// publication, then the actual controller. It never reads a runtime credential
// or makes a provider request; caller-supplied output paths are immutable.
func TestMediaGenerationSixParameterAudioControllerExport(t *testing.T) {
	input, expectedSHA, output := os.Getenv("TEST_YC_SIX_PARAMETER_INVENTORY"), os.Getenv("TEST_YC_SIX_PARAMETER_INVENTORY_SHA256"), os.Getenv("TEST_YC_SIX_PARAMETER_OUTPUT_DIR")
	if input == "" && expectedSHA == "" && output == "" {
		t.Skip("explicit new-scope inventory and output directory are required")
	}
	require.NotEmpty(t, input)
	require.Regexp(t, `^[a-f0-9]{64}$`, expectedSHA)
	info, err := os.Lstat(output)
	require.NoError(t, err)
	require.True(t, info.IsDir())
	require.Zero(t, info.Mode()&os.ModeSymlink)
	raw, err := os.ReadFile(input)
	require.NoError(t, err)
	require.Equal(t, expectedSHA, fmt.Sprintf("%x", sha256.Sum256(raw)))
	var inventory struct {
		RequestID string `json:"request_id"`
		Data      struct {
			Sequence  int64                                        `json:"sequence"`
			Published map[string]model.PublishedModelConfiguration `json:"published"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(raw, &inventory))
	require.Equal(t, "91181573-d922-4413-bf98-ff915cdd0e8f", inventory.RequestID)
	ids := []string{"ycapi-gpt-image-2.6-sunburst", "ycapi-gpt-image-2.6-flare", "ycapi-seedance-2-0-special", "ycapi-muse-video", "ycapi-grok-imagine-video", "ycapi-omni-flash-1-2", "ycapi-seedance-2-5", "ycapi-kling-avatar", "ycapi-kling-lip-sync"}
	require.Len(t, inventory.Data.Published, len(ids))
	db := setupModelListControllerTestDB(t)
	withSelfUseModeDisabled(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	priorMemoryCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() { common.MemoryCacheEnabled = priorMemoryCache })
	common.OptionMapRWMutex.Lock()
	priorOptions := maps.Clone(common.OptionMap)
	common.OptionMap = maps.Clone(common.OptionMap)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = priorOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	producer, err := plugins.CurrentMediaSource()
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.Register(producer, jsplugin.Options{})
	require.NoError(t, err)
	require.Equal(t, "1.0.10", plugin.Meta.Version)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	channel := model.Channel{Id: 46, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Synthetic six-parameter controller only", Key: "synthetic-no-provider-credential", BaseURL: common.GetPointer("http://127.0.0.1:1"), Models: strings.Join(ids, ","), Group: "default,product"}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, db.Create(&channel).Error)
	modes, expressions := map[string]string{}, map[string]string{}
	for _, id := range ids {
		record, found := inventory.Data.Published[id]
		require.True(t, found, id)
		require.Equal(t, id, record.Definition.ModelName)
		modes[id], _ = record.Definition.Pricing["billing_setting.billing_mode"].(string)
		expressions[id], _ = record.Definition.Pricing["billing_setting.billing_expr"].(string)
		require.NotEmpty(t, modes[id])
		require.NotEmpty(t, expressions[id])
		for _, route := range record.Definition.Routes {
			require.Equal(t, channel.Id, route.ChannelID)
			require.NoError(t, db.Create(&model.Ability{Group: route.Group, Model: id, ChannelId: route.ChannelID, Enabled: route.Enabled}).Error)
		}
	}
	withTieredBillingConfig(t, modes, expressions)
	for key, value := range map[string]map[string]string{"billing_setting.billing_mode": modes, "billing_setting.billing_expr": expressions} {
		encoded, err := common.Marshal(value)
		require.NoError(t, err)
		require.NoError(t, db.Create(&model.Option{Key: key, Value: string(encoded)}).Error)
	}
	document := model.ModelConfigurationDocument{SchemaVersion: 1, Sequence: inventory.Data.Sequence, Published: inventory.Data.Published, Drafts: map[string]model.ModelConfigurationDraft{}, History: []model.ModelConfigurationHistory{}}
	encoded, err := common.Marshal(document)
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.Option{Key: model.ModelConfigurationKey, Value: string(encoded)}).Error)
	common.OptionMapRWMutex.Lock()
	common.OptionMap[model.ModelConfigurationKey] = string(encoded)
	common.OptionMapRWMutex.Unlock()
	snapshot, err := model.GetModelConfigurationSnapshot("")
	require.NoError(t, err)
	plan, err := service.CurrentModelParameterRolloutPlan(snapshot)
	require.NoError(t, err)
	require.True(t, plan.Ready, "normal dashboard review must be ready: %+v", plan.Blocked)
	require.Empty(t, plan.Blocked)
	require.Len(t, plan.Entries, 6)
	require.Equal(t, plugin.SourceHash, plan.Producer.CurrentSHA256)
	require.Equal(t, plugin.SourceHash, plan.Producer.RequiredSHA256)
	planRaw, err := common.Marshal(plan)
	require.NoError(t, err)
	candidates := map[string]model.ModelConfiguration{}
	selected := []string{}
	for _, entry := range plan.Entries {
		id, candidate := entry.ModelName, entry.Definition
		before := inventory.Data.Published[id].Definition
		contract, found := ycapi.LookupMediaContract(id)
		require.True(t, found)
		execution := candidate.MediaExecution
		require.NotNil(t, execution)
		require.Equal(t, "reviewed_contract", execution.ParameterPolicy)
		require.Equal(t, ycapi.MediaContractSHA256(contract), execution.ContractSHA256)
		require.Equal(t, service.MediaGenerationDigest(entry.Review), execution.QualificationSHA256, "qualification is the actual normal reviewer evidence, not a test override")
		if id == "ycapi-grok-imagine-video" {
			require.Contains(t, execution.Intents, "transform", "normal UI review must expose the declared restoration")
			require.NotNil(t, execution.BatchPolicy)
			require.Contains(t, execution.BatchPolicy.Modes, "extend")
		}
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(candidate), id)
		assert.Equal(t, before.Pricing, candidate.Pricing, "tariffs remain exact")
		assert.Equal(t, before.Parameters, candidate.Parameters, "legacy controls remain exact")
		assert.Equal(t, before.Routes, candidate.Routes, "route identities remain exact")
		unchanged := candidate
		unchanged.MediaExecution = before.MediaExecution
		assert.Equal(t, before, unchanged, "all non-media definition fields remain exact")
		snapshot, err := model.GetModelConfigurationSnapshot(id)
		require.NoError(t, err)
		require.Len(t, snapshot.Entries, 1)
		require.Equal(t, entry.BaseVersion, snapshot.Entries[0].BaseVersion)
		require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, entry.BaseVersion, candidate), "normal complete draft validation: %s", id)
		saved, err := model.GetModelConfigurationSnapshot(id)
		require.NoError(t, err)
		require.Len(t, saved.Entries, 1)
		require.NotNil(t, saved.Entries[0].Draft)
		require.Equal(t, candidate, saved.Entries[0].Draft.Definition)
		candidates[id] = candidate
		selected = append(selected, id)
	}
	require.ElementsMatch(t, ids[:6], selected)
	snapshot, err = model.GetModelConfigurationSnapshot("")
	require.NoError(t, err)
	savedPlan, err := service.CurrentModelParameterRolloutPlan(snapshot)
	require.NoError(t, err)
	require.True(t, savedPlan.Ready)
	require.Equal(t, plan.ReviewSHA256, savedPlan.ReviewSHA256)
	for _, entry := range savedPlan.Entries {
		require.Equal(t, "reusable", entry.DraftState)
	}
	require.NoError(t, model.PublishModelConfigurations(savedPlan.Revision, selected, ""), "normal synthetic publication must pass without relaxed validation")
	actual, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	for id, candidate := range candidates {
		assert.Equal(t, candidate, actual[id].Definition)
	}
	for _, id := range ids[6:] {
		assert.Equal(t, inventory.Data.Published[id], actual[id], "three audio definitions and existing versions remain unchanged")
	}
	snapshot, err = model.GetModelConfigurationSnapshot("")
	require.NoError(t, err)
	completed, err := service.CurrentModelParameterRolloutPlan(snapshot)
	require.NoError(t, err)
	require.Empty(t, completed.Entries, "an unconfirmed publication is resolved by read-only review, never a second publish")
	require.Empty(t, completed.Blocked)
	model.InitChannelCache()
	model.InvalidatePricingCache()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/models", nil)
	ctx.Request.Header.Set(service.MediaGenerationBatchClientVersionHeader, "2")
	ctx.Request.Header.Set("X-Yunshu-Media-Pricing-Version", "2")
	common.SetContextKey(ctx, constant.ContextKeyUsingGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	MediaGenerationModels(ctx)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var envelope struct {
		Success bool `json:"success"`
		Data    struct {
			Models []map[string]any `json:"models"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &envelope))
	require.True(t, envelope.Success)
	require.Len(t, envelope.Data.Models, len(ids), "any filtered candidate is a failed export, not permission to invent its DTO")
	review, err := common.Marshal(map[string]any{"request_id": inventory.RequestID, "synthetic": true, "inventory_sha256": expectedSHA,
		"layer": "normal draft validation/publication in new synthetic DB and actual controller; not production or supplier execution", "models": candidates,
		"plugin_version": plugin.Meta.Version, "plugin_source_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(producer))),
		"grok_extension": "transform intent and extend batch mode restored; no paid qualification claim", "muse_extension": "raw enum retained; undeclared video source mode blocked by generic conditions",
		"network_calls": 0, "generation_posts": 0, "wallet_writes": 0})
	require.NoError(t, err)
	for name, bytes := range map[string][]byte{"ACTUAL-CONTROLLER-NINE-V2-R01.json": recorder.Body.Bytes(), "SIX-PARAMETER-CANDIDATE-REVIEW-R01.json": review, "NORMAL-PARAMETER-REVIEW-R01.json": planRaw, "YCAPI-1.0.10-REVIEW-R01.js": []byte(producer)} {
		file, err := os.OpenFile(filepath.Join(output, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		require.NoError(t, err)
		_, err = file.Write(bytes)
		require.NoError(t, err)
		require.NoError(t, file.Close())
		t.Logf("YC_SIX_AUDIO_CONTROLLER_EXPORT %s %x %d", name, sha256.Sum256(bytes), len(bytes))
	}
}

type listModelsResponse struct {
	Success bool               `json:"success"`
	Data    []dto.OpenAIModels `json:"data"`
	Object  string             `json:"object"`
}

type userModelsResponse struct {
	Success bool     `json:"success"`
	Data    []string `json:"data"`
}

func setupModelListControllerTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	initModelListColumnNames(t)

	gin.SetMode(gin.TestMode)
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled = false

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	model.DB = db
	model.LOG_DB = db

	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Channel{}, &model.Ability{}, &model.Model{}, &model.Vendor{}, &model.QuotaData{}))
	// Directory fixtures declare real enabled channels, rather than relying on
	// orphaned abilities being kept by the previous permissive display filter.
	for _, id := range []int{1, 2} {
		require.NoError(t, db.Create(&model.Channel{Id: id, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Model list fixture", Key: "synthetic-list-key", Group: "default,vip,unavailable"}).Error)
	}

	t.Cleanup(func() {
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})

	return db
}

func initModelListColumnNames(t *testing.T) {
	t.Helper()

	originalIsMasterNode := common.IsMasterNode
	originalSQLitePath := common.SQLitePath
	originalMainDatabaseType := common.MainDatabaseType()
	originalLogDatabaseType := common.LogDatabaseType()
	originalSQLDSN, hadSQLDSN := os.LookupEnv("SQL_DSN")
	defer func() {
		common.IsMasterNode = originalIsMasterNode
		common.SQLitePath = originalSQLitePath
		common.SetDatabaseTypes(originalMainDatabaseType, originalLogDatabaseType)
		if hadSQLDSN {
			require.NoError(t, os.Setenv("SQL_DSN", originalSQLDSN))
		} else {
			require.NoError(t, os.Unsetenv("SQL_DSN"))
		}
	}()

	common.IsMasterNode = false
	common.SQLitePath = fmt.Sprintf("file:%s_init?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, os.Setenv("SQL_DSN", "local"))

	require.NoError(t, model.InitDB())
	if model.DB != nil {
		sqlDB, err := model.DB.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	}
}

func withTieredBillingConfig(t *testing.T, modes map[string]string, exprs map[string]string) {
	t.Helper()

	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		if strings.HasPrefix(key, "billing_setting.") {
			saved[key] = value
		}
		return nil
	}))
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
		model.InvalidatePricingCache()
	})

	modeBytes, err := common.Marshal(modes)
	require.NoError(t, err)
	exprBytes, err := common.Marshal(exprs)
	require.NoError(t, err)

	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": string(modeBytes),
		"billing_setting.billing_expr": string(exprBytes),
	}))
	model.InvalidatePricingCache()
}

func withSelfUseModeDisabled(t *testing.T) {
	t.Helper()

	original := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = false
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = original
	})
}

func withSelfUseModeEnabled(t *testing.T) {
	t.Helper()

	original := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = true
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = original
	})
}

func withModelListFixtureTariffs(t *testing.T, names ...string) {
	t.Helper()
	previous := ratio_setting.ModelPrice2JSONString()
	prices := ratio_setting.GetModelPriceCopy()
	for _, name := range names {
		prices[name] = 0.01
	}
	encoded, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(encoded)))
	t.Cleanup(func() {
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previous))
		model.InvalidatePricingCache()
	})
}

func decodeListModelsPayload(t *testing.T, recorder *httptest.ResponseRecorder) listModelsResponse {
	t.Helper()

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload listModelsResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	require.Equal(t, "list", payload.Object)
	return payload
}

func decodeListModelsResponse(t *testing.T, recorder *httptest.ResponseRecorder) map[string]struct{} {
	t.Helper()

	payload := decodeListModelsPayload(t, recorder)
	ids := make(map[string]struct{}, len(payload.Data))
	for _, item := range payload.Data {
		ids[item.Id] = struct{}{}
	}
	return ids
}

func pricingByModelName(pricings []model.Pricing) map[string]model.Pricing {
	byName := make(map[string]model.Pricing, len(pricings))
	for _, pricing := range pricings {
		byName[pricing.ModelName] = pricing
	}
	return byName
}

func modelSquareData[T any](t *testing.T, handler gin.HandlerFunc, path, userGroup string) T {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, path, nil)
	if userGroup != "" {
		common.SetContextKey(ctx, constant.ContextKeyUserGroup, userGroup)
	}
	handler(ctx)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool `json:"success"`
		Data    T    `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	return response.Data
}

func TestModelSquareGroupVisibility(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})

	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			withModelListFixtureTariffs(t, "shared", "private-only", "wildcard")
			require.NoError(t, db.AutoMigrate(&model.QuotaData{}))
			require.NoError(t, db.Create(&model.Channel{Id: 1, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Square fixture", Key: "synthetic-square"}).Error)
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"internal":2}`))
			require.NoError(t, db.Create(&[]model.Ability{
				{Model: "shared", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "shared", Group: "internal", ChannelId: 1, Enabled: true},
				{Model: "private-only", Group: "internal", ChannelId: 1, Enabled: true},
				{Model: "wildcard", Group: "all", ChannelId: 1, Enabled: true},
				{Model: "wildcard", Group: "internal", ChannelId: 1, Enabled: true},
			}).Error)
			model.InvalidatePricingCache()
			t.Cleanup(model.InvalidatePricingCache)

			guest := pricingByModelName(modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", ""))
			assert.Equal(t, []string{"default"}, guest["shared"].EnableGroup)
			assert.Equal(t, []string{"all"}, guest["wildcard"].EnableGroup)
			assert.NotContains(t, guest, "private-only")
			member := pricingByModelName(modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", "internal"))
			assert.ElementsMatch(t, []string{"default", "internal"}, member["shared"].EnableGroup)
			assert.Equal(t, []string{"internal"}, member["private-only"].EnableGroup)

			require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
			ts := time.Now().Add(-time.Hour).Unix()
			require.NoError(t, db.Create(&[]model.PerfMetric{
				{ModelName: "shared", Group: "default", BucketTs: ts, RequestCount: 1, SuccessCount: 1},
				{ModelName: "shared", Group: "internal", BucketTs: ts, RequestCount: 1},
				{ModelName: "private-only", Group: "internal", BucketTs: ts, RequestCount: 1},
			}).Error)
			const detailPath = "/api/perf-metrics?model=shared"
			const summaryPath = "/api/perf-metrics/summary?recent_model=private-only"
			detail := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath, "")
			require.Len(t, detail.Groups, 1)
			assert.Equal(t, "default", detail.Groups[0].Group)
			denied := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath+"&group=internal", "")
			assert.Empty(t, denied.Groups)
			summary := modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "")
			require.Len(t, summary.Models, 1)
			assert.Equal(t, "shared", summary.Models[0].ModelName)
			assert.Equal(t, 100.0, summary.Models[0].SuccessRate)
			assert.NotContains(t, summary.RecentSuccessSeries, "private-only")
			allowed := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath+"&group=internal", "internal")
			require.Len(t, allowed.Groups, 1)
			assert.Equal(t, "internal", allowed.Groups[0].Group)

			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{}`))
			assert.Empty(t, modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", ""))
			assert.Empty(t, modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath, "").Groups)
			assert.Empty(t, modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "").Models)
			dashboard := modelSquareData[perfmetrics.SummaryAllResult](t, GetDashboardPerfMetricsSummary, "/api/data/perf-metrics/summary", "")
			assert.Len(t, dashboard.Models, 2)
			require.NotNil(t, dashboard.Summary)
			assert.Equal(t, 33.33, dashboard.Summary.SuccessRate)
		})
	}
}

func TestModelSquareOrderFollowsSavedSetting(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalOrder := *operation_setting.GetModelSquareSetting()
	originalDataExport := common.DataExportEnabled
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		*operation_setting.GetModelSquareSetting() = originalOrder
		common.DataExportEnabled = originalDataExport
	})

	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			withModelListFixtureTariffs(t, "alpha", "gamma", "vip-only")
			require.NoError(t, db.Create(&model.Channel{Id: 1, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Square fixture", Key: "synthetic-square"}).Error)
			// The service caches usage across databases, so usage ordering is
			// covered in the service tests and the query is checked directly below.
			common.DataExportEnabled = false
			*operation_setting.GetModelSquareSetting() = operation_setting.ModelSquareSetting{SortMode: "manual", SortMetric: "tokens", SortDays: 7, SortModels: []string{}}
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
			vendor := model.Vendor{Name: "Acme", Icon: "Acme.Color"}
			require.NoError(t, db.Create(&vendor).Error)
			require.NoError(t, db.Create(&model.Model{ModelName: "vip-only", Icon: "Vip.Color", VendorID: vendor.Id, Status: 1}).Error)
			require.NoError(t, db.Create(&[]model.Ability{
				{Model: "alpha", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "gamma", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "vip-only", Group: "vip", ChannelId: 1, Enabled: true},
			}).Error)
			model.InvalidatePricingCache()
			t.Cleanup(model.InvalidatePricingCache)

			manual := []string{"gamma", "alpha"}
			for _, step := range []struct {
				key, value string
				rejected   bool
				want       []string
			}{
				{want: []string{}},
				{key: "model_square_setting.sort_models", value: `["gamma","vip-only","alpha","gamma"]`, want: manual},
				{key: "model_square_setting.sort_mode", value: "random", rejected: true, want: manual},
				{key: "model_square_setting.sort_metric", value: "cost", rejected: true, want: manual},
				{key: "model_square_setting.sort_days", value: "3", rejected: true, want: manual},
				{key: "model_square_setting.sort_models", value: `"gamma"`, rejected: true, want: manual},
			} {
				if step.key != "" {
					err := model.UpdateOption(step.key, step.value)
					if step.rejected {
						require.Error(t, err, step.key)
					} else {
						require.NoError(t, err, step.key)
					}
				}
				recorder := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(recorder)
				ctx.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)
				GetPricing(ctx)
				require.Equal(t, http.StatusOK, recorder.Code)
				var response struct {
					ModelOrder map[string][]string `json:"model_order"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, map[string][]string{"recommended": step.want, "requests": {}, "tokens": {}}, response.ModelOrder, step.key)
			}

			// The admin preview offers the models of every group.
			assert.ElementsMatch(t, []modelSquareUsage{
				{ModelName: "alpha"},
				{ModelName: "gamma"},
				{ModelName: "vip-only", Icon: "Vip.Color", VendorName: "Acme", VendorIcon: "Acme.Color"},
			}, modelSquareData[[]modelSquareUsage](t, GetModelSquareUsage, "/api/models/square_usage?days=7", ""))

			require.NoError(t, db.AutoMigrate(&model.QuotaData{}))
			now := time.Now().Unix()
			require.NoError(t, db.Create(&[]model.QuotaData{
				{UserID: 1, Username: "a", ModelName: "alpha", CreatedAt: now - 3600, Count: 3, TokenUsed: 100},
				{UserID: 2, Username: "b", ModelName: "alpha", CreatedAt: now - 7200, Count: 2},
				{UserID: 1, Username: "a", ModelName: "vip-only", CreatedAt: now - 3600, Count: 1},
				{UserID: 1, Username: "a", ModelName: "gamma", CreatedAt: now - 8*24*3600, Count: 9, TokenUsed: 900},
				{UserID: 1, Username: "a", ModelName: "", CreatedAt: now - 3600, Count: 4, TokenUsed: 40},
			}).Error)
			totals, err := model.GetModelUsageTotals(now-7*24*3600, now)
			require.NoError(t, err)
			assert.ElementsMatch(t, []model.ModelUsageTotal{
				{ModelName: "alpha", Requests: 5, Tokens: 100},
				{ModelName: "vip-only", Requests: 1},
			}, totals)
		})
	}
}

func decodeUserModelsResponse(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload userModelsResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	return payload.Data
}

func TestGetUserModelsFiltersByRequestedGroup(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1002,
		Username: "playground-model-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-default-only-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-disabled-model", ChannelId: 1, Enabled: false},
	}).Error)

	defaultRecorder := httptest.NewRecorder()
	defaultContext, _ := gin.CreateTestContext(defaultRecorder)
	defaultContext.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=default", nil)
	defaultContext.Set("id", 1002)

	GetUserModels(defaultContext)

	defaultModels := decodeUserModelsResponse(t, defaultRecorder)
	require.ElementsMatch(t, []string{"zz-default-only-model"}, defaultModels)

	vipRecorder := httptest.NewRecorder()
	vipContext, _ := gin.CreateTestContext(vipRecorder)
	vipContext.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=vip", nil)
	vipContext.Set("id", 1002)

	GetUserModels(vipContext)

	require.Empty(t, decodeUserModelsResponse(t, vipRecorder))
}

func TestGetUserModelsExpandsAutoGroupsInConfiguredOrder(t *testing.T) {
	originalAutoGroups := setting.AutoGroups2JsonString()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalSpecialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup.ReadAll()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(originalAutoGroups))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		specialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
		specialGroups.Clear()
		specialGroups.AddAll(originalSpecialGroups)
	})

	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default","unavailable"]`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"auto":"自动分组","default":"默认分组","unavailable":"不可用分组"}`))
	specialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
	specialGroups.Clear()
	specialGroups.Set("default", map[string]string{
		"+:vip":         "VIP 分组",
		"-:unavailable": "",
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1003,
		Username: "playground-auto-model-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "vip", Model: "zz-vip-model", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "zz-shared-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-default-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-shared-model", ChannelId: 2, Enabled: true},
		{Group: "unavailable", Model: "zz-unavailable-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=auto", nil)
	context.Set("id", 1003)

	GetUserModels(context)

	models := decodeUserModelsResponse(t, recorder)
	require.Len(t, models, 3)
	assert.ElementsMatch(t, []string{"zz-vip-model", "zz-shared-model"}, models[:2])
	assert.Equal(t, "zz-default-model", models[2])
}

func TestListModelsIncludesTieredBillingModel(t *testing.T) {
	withSelfUseModeDisabled(t)
	withTieredBillingConfig(t, map[string]string{
		"zz-tiered-visible-model":      "tiered_expr",
		"zz-tiered-empty-expr-model":   "tiered_expr",
		"zz-tiered-missing-expr-model": "tiered_expr",
	}, map[string]string{
		"zz-tiered-visible-model":    `tier("base", p * 1 + c * 2)`,
		"zz-tiered-empty-expr-model": "   ",
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1001,
		Username: "model-list-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-tiered-visible-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-tiered-empty-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-tiered-missing-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-unpriced-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	ctx.Set("id", 1001)

	ListModels(ctx, constant.ChannelTypeOpenAI)

	ids := decodeListModelsResponse(t, recorder)
	require.Contains(t, ids, "zz-tiered-visible-model")
	require.NotContains(t, ids, "zz-tiered-empty-expr-model")
	require.NotContains(t, ids, "zz-tiered-missing-expr-model")
	require.NotContains(t, ids, "zz-unpriced-model")

	pricingByName := pricingByModelName(model.GetPricing())
	visiblePricing, ok := pricingByName["zz-tiered-visible-model"]
	require.True(t, ok)
	require.Equal(t, "tiered_expr", visiblePricing.BillingMode)
	require.NotEmpty(t, visiblePricing.BillingExpr)

	emptyExprPricing, ok := pricingByName["zz-tiered-empty-expr-model"]
	require.True(t, ok)
	require.Empty(t, emptyExprPricing.BillingMode)
	require.Empty(t, emptyExprPricing.BillingExpr)

	missingExprPricing, ok := pricingByName["zz-tiered-missing-expr-model"]
	require.True(t, ok)
	require.Empty(t, missingExprPricing.BillingMode)
	require.Empty(t, missingExprPricing.BillingExpr)
}

func TestMediaV2OnlyCatalogClassificationPreservesLegacyModels(t *testing.T) {
	record := model.PublishedModelConfiguration{Definition: model.ModelConfiguration{
		MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1},
	}}
	contracts, err := ycapi.MediaContracts()
	require.NoError(t, err)
	strictNew := 0
	for _, contract := range contracts {
		_, legacy := ycapi.Lookup(contract.ID)
		assert.Equal(t, !legacy, mediaV2OnlyCatalogModel(contract.ID, record), contract.ID)
		assert.False(t, mediaV2OnlyCatalogModel(contract.ID, model.PublishedModelConfiguration{}), "no published execution declaration: %s", contract.ID)
		if !legacy {
			strictNew++
		}
	}
	assert.Positive(t, strictNew)
	legacyModels, err := ycapi.Models()
	require.NoError(t, err)
	for _, legacy := range legacyModels {
		assert.False(t, mediaV2OnlyCatalogModel(legacy.ID, record), legacy.ID)
	}
	for _, name := range []string{"ys-gpt-image-2", "qq-gpt-image-2", "gpt-image-2", "MiniMax-H3", "ycapi-not-a-declared-model", "ycapi-deepseek-flash"} {
		assert.False(t, mediaV2OnlyCatalogModel(name, record), name)
	}
	record.Definition.MediaExecution.LegacyPolicy = "native_only"
	require.True(t, mediaV2OnlyCatalogModel("ycapi-seedance-2-0-promo", record), "a static legacy adapter is not proof that the old public model was enabled")
	record.Definition.MediaExecution.LegacyPolicy = "preserve"
	assert.False(t, mediaV2OnlyCatalogModel("ycapi-seedance-2-0-promo", record), "explicit preservation retains an available legacy adapter")
}

func TestPricingNativePreferenceIsAdditiveToLegacyVideoContract(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	withSelfUseModeDisabled(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}))
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })

	// Select a genuinely shared legacy/native video contract with the original
	// five- and ten-second choices, rather than special-casing an upstream ID.
	legacyModels, err := ycapi.Models()
	require.NoError(t, err)
	var legacy ycapi.Model
	var contract ycapi.MediaContract
	for _, candidate := range legacyModels {
		if candidate.Kind != "video" {
			continue
		}
		durations := map[any]bool{}
		for _, offer := range candidate.Offers {
			durations[offer.Params["duration"]] = true
		}
		current, known := ycapi.LookupMediaContract(candidate.ID)
		if known && current.Available && durations["5"] && durations["10"] {
			legacy, contract = candidate, current
			break
		}
	}
	require.NotEmpty(t, legacy.ID)
	withTieredBillingConfig(t, map[string]string{legacy.ID: "tiered_expr"}, map[string]string{legacy.ID: `tier("synthetic", u("seconds") * 0.1)`})
	withModelListFixtureTariffs(t, legacy.ID, "zz-preserved-legacy")
	channel := model.Channel{Id: 3, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Synthetic native preference", Key: "synthetic-only-no-network", Models: legacy.ID, Group: "default"}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: legacy.ID, ChannelId: 3, Enabled: true},
		{Group: "default", Model: "zz-preserved-legacy", ChannelId: 1, Enabled: true},
	}).Error)
	model.InitChannelCache()
	model.InvalidatePricingCache()

	common.OptionMapRWMutex.Lock()
	previousOptions := maps.Clone(common.OptionMap)
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	definition := model.ModelConfiguration{ModelName: legacy.ID, Kind: "video", DisplayName: legacy.Name, Enabled: true,
		Routes:  []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: legacy.ID, Enabled: true}},
		Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("synthetic", u("seconds") * 0.1)`}}
	var baseline map[string]any
	outputs := map[string]any{}
	for _, stage := range []string{"legacy", "qualified", "unqualified"} {
		if stage == "qualified" {
			definition.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: "synthetic-local-only", Intents: []string{"text"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: service.MediaGenerationDigest(contract), CheckedAt: "2026-11-28"}
		} else if stage == "unqualified" {
			definition.MediaExecution.QualificationSHA256 = ""
		}
		document := model.ModelConfigurationDocument{SchemaVersion: 1, Published: map[string]model.PublishedModelConfiguration{legacy.ID: {Version: "synthetic-only", Definition: definition}}, Drafts: map[string]model.ModelConfigurationDraft{}, History: []model.ModelConfigurationHistory{}}
		encoded, e := common.Marshal(document)
		require.NoError(t, e)
		common.OptionMapRWMutex.Lock()
		common.OptionMap[model.ModelConfigurationKey] = string(encoded)
		common.OptionMapRWMutex.Unlock()
		cachedBefore, e := common.Marshal(model.GetPricing())
		require.NoError(t, e)
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)
		GetPricing(ctx)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var envelope struct {
			Success bool             `json:"success"`
			Data    []map[string]any `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &envelope))
		require.True(t, envelope.Success)
		byName := map[string]map[string]any{}
		for _, row := range envelope.Data {
			byName[row["model_name"].(string)] = row
		}
		require.Contains(t, byName, legacy.ID, stage)
		require.Contains(t, byName, "zz-preserved-legacy", stage)
		assert.NotContains(t, byName["zz-preserved-legacy"], "media_runtime")
		row := byName[legacy.ID]
		if stage == "qualified" {
			assert.Equal(t, map[string]any{"schema_version": float64(1), "preferred": "media-v2"}, row["media_runtime"])
		} else {
			assert.NotContains(t, row, "media_runtime", stage)
		}
		outputs[stage] = envelope
		if stage == "qualified" {
			nativeRecorder := httptest.NewRecorder()
			nativeContext, _ := gin.CreateTestContext(nativeRecorder)
			nativeContext.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/models", nil)
			common.SetContextKey(nativeContext, constant.ContextKeyUsingGroup, "default")
			common.SetContextKey(nativeContext, constant.ContextKeyUserGroup, "default")
			MediaGenerationModels(nativeContext)
			require.Equal(t, http.StatusOK, nativeRecorder.Code, nativeRecorder.Body.String())
			var nativeEnvelope map[string]any
			require.NoError(t, common.Unmarshal(nativeRecorder.Body.Bytes(), &nativeEnvelope))
			outputs["native_qualified"] = nativeEnvelope
			nativeModels := nativeEnvelope["data"].(map[string]any)["models"].([]any)
			require.Len(t, nativeModels, 1)
			assert.Equal(t, legacy.ID, nativeModels[0].(map[string]any)["id"])
			records, e := model.CurrentPublishedModelConfigurations()
			require.NoError(t, e)
			versions := model.ModelExecutionConfigurationVersions(records)
			for _, boundary := range []string{"disabled", "unqualified", "unpriced", "group_disabled"} {
				t.Run(boundary, func(t *testing.T) {
					changed := maps.Clone(records)
					current := changed[legacy.ID]
					groups := []string{"default"}
					switch boundary {
					case "disabled":
						current.Definition.Enabled = false
					case "unqualified":
						binding := *current.Definition.MediaExecution
						binding.QualificationSHA256 = ""
						current.Definition.MediaExecution = &binding
					case "unpriced":
						withTieredBillingConfig(t, map[string]string{legacy.ID: "tiered_expr"}, map[string]string{})
					case "group_disabled":
						groups = []string{"unavailable"}
					}
					changed[legacy.ID] = current
					eligible, e := service.MediaGenerationPreferredLegacyModels(nativeContext, changed, groups, versions)
					require.NoError(t, e)
					assert.False(t, eligible[legacy.ID], "an advisory marker cannot turn an unavailable native route into a new-work choice")
				})
			}
		}
		comparison := maps.Clone(row)
		delete(comparison, "model_config_version")
		delete(comparison, "media_runtime")
		if stage == "legacy" {
			baseline = comparison
			seconds := map[float64]bool{}
			for _, raw := range comparison["retail_price_rows"].([]any) {
				seconds[raw.(map[string]any)["params"].(map[string]any)["seconds"].(float64)] = true
			}
			assert.Equal(t, map[float64]bool{5: true, 10: true}, seconds, "the original five- and ten-second legacy offers remain available")
		} else {
			assert.Equal(t, baseline, comparison, "marker cannot change legacy parameters, prices, units or routing fields")
		}
		cachedAfter, e := common.Marshal(model.GetPricing())
		require.NoError(t, e)
		assert.JSONEq(t, string(cachedBefore), string(cachedAfter), "projection cannot mutate cached legacy pricing")
	}
	if output := os.Getenv("TEST_NATIVE_PREFERENCE_PRICING_OUTPUT"); output != "" {
		encoded, e := common.Marshal(map[string]any{"synthetic": true, "model": legacy.ID, "responses": outputs})
		require.NoError(t, e)
		file, e := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		require.NoError(t, e)
		_, e = file.Write(encoded)
		require.NoError(t, e)
		require.NoError(t, file.Close())
	}
}

func TestLegacySelectableCatalogsHideOnlyPublishedMediaV2Contracts(t *testing.T) {
	withSelfUseModeEnabled(t)
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}))
	const newID = "ycapi-gpt-image-2.6-flare"
	const draftID = "ycapi-gpt-image-2.5-flare"
	_, legacy := ycapi.Lookup(newID)
	require.False(t, legacy)
	_, declared := ycapi.LookupMediaContract(newID)
	require.True(t, declared)
	names := []string{newID, draftID, "ycapi-flux-kontext", "ys-gpt-image-2", "gpt-image-2", "MiniMax-H3", "zz-ordinary-text"}
	withModelListFixtureTariffs(t, names...)
	require.NoError(t, db.Create(&model.User{Id: 1001, Username: "legacy-media-list-user", Password: "password", Group: "default", Status: common.UserStatusEnabled}).Error)
	for _, name := range names {
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: name, ChannelId: 1, Enabled: true}).Error)
	}
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("models", strings.Join(names, ",")).Error)
	definition := model.ModelConfiguration{ModelName: newID, Kind: "image", DisplayName: "New V2 image", Enabled: true, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1}}
	document := model.ModelConfigurationDocument{
		SchemaVersion: 1,
		Published:     map[string]model.PublishedModelConfiguration{newID: {Version: "synthetic-published", Definition: definition}},
		Drafts:        map[string]model.ModelConfigurationDraft{draftID: {Definition: model.ModelConfiguration{ModelName: draftID, MediaExecution: definition.MediaExecution}}},
		History:       []model.ModelConfigurationHistory{},
	}
	encoded, err := common.Marshal(document)
	require.NoError(t, err)
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = map[string]string{model.ModelConfigurationKey: string(encoded)}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	model.InvalidatePricingCache()
	beforePricing := model.GetPricing()
	require.Contains(t, pricingByModelName(beforePricing), newID, "the unfiltered cache remains available to V2/admin projections")
	filtered, err := legacySelectableModelNames(names)
	require.NoError(t, err)
	assert.NotContains(t, filtered, newID)
	assert.ElementsMatch(t, names[1:], filtered, "draft-only and all original identities remain")
	assert.Equal(t, newID, names[0], "filtering must not mutate its input")

	for _, format := range []int{constant.ChannelTypeOpenAI, constant.ChannelTypeAnthropic, constant.ChannelTypeGemini} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		ctx.Request.Header.Set(service.ModelLimitsVersionHeader, "2")
		ctx.Set("id", 1001)
		ListModels(ctx, format)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.NotContains(t, recorder.Body.String(), newID)
		for _, name := range names[1:] {
			assert.Contains(t, recorder.Body.String(), name)
		}
	}

	pricingRecorder := httptest.NewRecorder()
	pricingContext, _ := gin.CreateTestContext(pricingRecorder)
	pricingContext.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)
	pricingContext.Request.Header.Set(service.ModelLimitsVersionHeader, "2")
	pricingContext.Set("id", 1001)
	GetPricing(pricingContext)
	require.Equal(t, http.StatusOK, pricingRecorder.Code, pricingRecorder.Body.String())
	var pricingPayload struct {
		Success bool            `json:"success"`
		Data    []model.Pricing `json:"data"`
	}
	require.NoError(t, common.Unmarshal(pricingRecorder.Body.Bytes(), &pricingPayload))
	require.True(t, pricingPayload.Success)
	assert.NotContains(t, pricingByModelName(pricingPayload.Data), newID)
	for _, name := range names[1:] {
		assert.Contains(t, pricingByModelName(pricingPayload.Data), name)
	}
	assert.Equal(t, beforePricing, model.GetPricing(), "public projections must not change cached prices")

	pricebookRecorder := httptest.NewRecorder()
	pricebookContext, _ := gin.CreateTestContext(pricebookRecorder)
	pricebookContext.Request = httptest.NewRequest(http.MethodGet, "/api/model-pricebook", nil)
	GetConfiguredModelPricebook(pricebookContext)
	require.Equal(t, http.StatusOK, pricebookRecorder.Code, pricebookRecorder.Body.String())
	var pricebookPayload struct {
		Success bool `json:"success"`
		Data    struct {
			Rows []configuredPricebookRow `json:"rows"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(pricebookRecorder.Body.Bytes(), &pricebookPayload))
	require.True(t, pricebookPayload.Success)
	assert.Contains(t, pricebookRecorder.Body.String(), newID, "backend inventory still shows the configured V2-only model")
	rows := make(map[string]configuredPricebookRow, len(pricebookPayload.Data.Rows))
	for _, row := range pricebookPayload.Data.Rows {
		rows[row.ModelName] = row
	}
	require.Contains(t, rows, newID)
	assert.Nil(t, rows[newID].Pricing, "a native-only model cannot inherit legacy fallback pricing")
	assert.Nil(t, rows[newID].ApprovedQuote, "no native price evidence was supplied")
	assert.Nil(t, rows[newID].CostRule)
}

func TestListModelsAppliesSavedDisplayNameWithoutChangingIdentity(t *testing.T) {
	withSelfUseModeEnabled(t)
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}))
	const id = "zz-editable-label"
	withModelListFixtureTariffs(t, id)
	require.NoError(t, db.Create(&model.User{Id: 1001, Username: "label-user", Password: "password", Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&model.Ability{Group: "default", Model: id, ChannelId: 1, Enabled: true}).Error)
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = make(map[string]string)
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		model.InvalidatePricingCache()
	})
	model.InvalidatePricingCache()
	baseline := pricingByModelName(model.GetPricing())[id]
	require.Equal(t, id, baseline.DisplayName)
	for _, label := range []string{"First label", "Second label"} {
		badge := "Retained badge"
		require.NoError(t, model.SaveClientModelPresentation(model.ClientModelPresentation{SchemaVersion: 1, Models: map[string]model.ClientModelPresentationEntry{
			id: {DisplayName: &label, Badge: &badge}, "unavailable-id": {DisplayName: &label},
		}}))
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		ctx.Set("id", 1001)
		ListModels(ctx, constant.ChannelTypeOpenAI)
		assert.Equal(t, map[string]struct{}{id: {}}, decodeListModelsResponse(t, recorder))
		assert.Contains(t, recorder.Body.String(), `"display_name":"`+label+`"`)
		expected := baseline
		expected.DisplayName = label
		assert.Equal(t, expected, pricingByModelName(model.GetPricing())[id])
		public := model.PublicClientModelPresentation()
		assert.Equal(t, map[string]model.ClientModelPresentationEntry{id: {Badge: &badge}}, public.Models)
	}
	require.NoError(t, model.SaveClientModelPresentation(model.ClientModelPresentation{
		SchemaVersion: 1, Models: map[string]model.ClientModelPresentationEntry{},
	}))
	assert.Equal(t, baseline, pricingByModelName(model.GetPricing())[id])
}

func TestListModelsUsesAdvancedCustomEndpointTypesFromPricingCache(t *testing.T) {
	withSelfUseModeEnabled(t)
	withModelListFixtureTariffs(t, "gemini-3.5-flash")
	db := setupModelListControllerTestDB(t)

	originalMemoryCacheEnabled := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() {
		common.MemoryCacheEnabled = originalMemoryCacheEnabled
		model.InvalidatePricingCache()
	})

	require.NoError(t, db.Create(&model.User{
		Id:       1003,
		Username: "advanced-custom-model-list-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)

	channel := &model.Channel{
		Id:     701,
		Type:   constant.ChannelTypeAdvancedCustom,
		Key:    "advanced-custom-key",
		Status: common.ChannelStatusEnabled,
		Name:   "advanced-custom-channel",
		Group:  "default",
		Models: "gemini-3.5-flash",
	}
	channel.SetOtherSettings(dto.ChannelOtherSettings{
		AdvancedCustom: &dto.AdvancedCustomConfig{
			Routes: []dto.AdvancedCustomRoute{
				{
					IncomingPath: "/v1/chat/completions",
					UpstreamPath: "/v1/chat/completions",
				},
				{
					IncomingPath: "/v1/responses",
					UpstreamPath: "/v1beta/models/{model}:generateContent",
					Converter:    "openai_responses_to_gemini_generate_content",
					Models:       []string{"re:^gemini-"},
				},
			},
		},
	})
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(&model.Ability{
		Group:     "default",
		Model:     "gemini-3.5-flash",
		ChannelId: 701,
		Enabled:   true,
	}).Error)

	model.InitChannelCache()
	model.GetPricing()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	ctx.Set("id", 1003)

	ListModels(ctx, constant.ChannelTypeOpenAI)

	payload := decodeListModelsPayload(t, recorder)
	require.Len(t, payload.Data, 1)
	require.Equal(t, "gemini-3.5-flash", payload.Data[0].Id)
	require.Equal(t, []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
	}, payload.Data[0].SupportedEndpointTypes)
}

func TestListModelsTokenLimitIncludesTieredBillingModel(t *testing.T) {
	withSelfUseModeDisabled(t)
	withTieredBillingConfig(t, map[string]string{
		"zz-token-tiered-visible-model":      "tiered_expr",
		"zz-token-tiered-empty-expr-model":   "tiered_expr",
		"zz-token-tiered-missing-expr-model": "tiered_expr",
	}, map[string]string{
		"zz-token-tiered-visible-model":    `tier("base", p * 1 + c * 2)`,
		"zz-token-tiered-empty-expr-model": "",
	})
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-token-tiered-visible-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-tiered-empty-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-tiered-missing-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-unpriced-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimit, map[string]bool{
		"zz-token-tiered-visible-model":      true,
		"zz-token-tiered-empty-expr-model":   true,
		"zz-token-tiered-missing-expr-model": true,
		"zz-token-unpriced-model":            true,
	})

	ListModels(ctx, constant.ChannelTypeOpenAI)

	ids := decodeListModelsResponse(t, recorder)
	require.Contains(t, ids, "zz-token-tiered-visible-model")
	require.NotContains(t, ids, "zz-token-tiered-empty-expr-model")
	require.NotContains(t, ids, "zz-token-tiered-missing-expr-model")
	require.NotContains(t, ids, "zz-token-unpriced-model")
}

func TestListModelsTokenLimitUsesResolvedCustomAutoGroups(t *testing.T) {
	withModelListFixtureTariffs(t, "zz-vip-allowed", "zz-vip-denied", "zz-default-outside-snapshot")
	withSelfUseModeEnabled(t)
	originalMax := setting.GetMaxTokenAutoGroups()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	require.NoError(t, setting.UpdateMaxTokenAutoGroups("5"))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1}`))
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateMaxTokenAutoGroups(fmt.Sprintf("%d", originalMax)))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "vip", Model: "zz-vip-allowed", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "zz-vip-denied", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-default-outside-snapshot", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyTokenGroup, "auto")
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimit, map[string]bool{
		"zz-vip-allowed":              true,
		"zz-default-outside-snapshot": true,
		"zz-not-enabled":              true,
	})

	ListModels(ctx, constant.ChannelTypeOpenAI)
	ids := decodeListModelsResponse(t, recorder)
	require.Equal(t, map[string]struct{}{"zz-vip-allowed": {}}, ids)

	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default"}`))
	emptyRecorder := httptest.NewRecorder()
	emptyCtx, _ := gin.CreateTestContext(emptyRecorder)
	emptyCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(emptyCtx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenGroup, "auto")
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenModelLimit, map[string]bool{"zz-vip-allowed": true})

	require.NotPanics(t, func() {
		ListModels(emptyCtx, constant.ChannelTypeAnthropic)
	})
	var anthropicResponse struct {
		Data    []dto.AnthropicModel `json:"data"`
		FirstID string               `json:"first_id"`
		LastID  string               `json:"last_id"`
	}
	require.NoError(t, common.Unmarshal(emptyRecorder.Body.Bytes(), &anthropicResponse))
	require.Empty(t, anthropicResponse.Data)
	require.Empty(t, anthropicResponse.FirstID)
	require.Empty(t, anthropicResponse.LastID)
}

func TestSetupLoginDoesNotTouchPasswordWhenPasswordFieldOmitted(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}, &model.UserSession{}, &model.TwoFA{}, &model.PasskeyCredential{}))

	hashedPassword, err := common.Password2Hash("CurrentPassword123")
	require.NoError(t, err)
	user := &model.User{
		Username: "twofa-user",
		Password: hashedPassword,
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
		Group:    "default",
	}
	require.NoError(t, db.Create(user).Error)

	router := gin.New()
	router.GET("/", func(c *gin.Context) {
		setupLogin(&model.User{
			Id:          user.Id,
			AuthVersion: user.AuthVersion,
			Username:    user.Username,
			Role:        user.Role,
			Status:      user.Status,
			Group:       user.Group,
		}, nil, c)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var stored model.User
	require.NoError(t, db.First(&stored, user.Id).Error)
	assert.Equal(t, hashedPassword, stored.Password)
}

func TestNativeImageBatchWirePreservesOldClientDelivery(t *testing.T) {
	batch := &service.MediaGenerationBatch{SchemaVersion: 1, RequestedOutputCount: 1, ExpectedMainOutputCount: 1, Meter: "output_count", AdmissionUnit: "native_operation", AdmissionWeight: 1, PartialPolicy: "retain_reservation_until_complete", PolicyRevision: strings.Repeat("a", 64)}
	frozen := service.MediaGenerationFrozen{Request: service.MediaGenerationRequest{Model: "ycapi-muse-image"}, Batch: batch}
	raw, err := common.Marshal(frozen)
	require.NoError(t, err)
	quote := &model.MediaGenerationQuote{Model: "ycapi-muse-image", Kind: "image", UsageFactsJSON: model.LongText(raw)}
	task := &model.Task{TaskID: "synthetic-original-image", Status: model.TaskStatusInProgress}
	original := string(quote.UsageFactsJSON)
	for _, version := range []string{"", "1", "2"} {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/operations/original", nil)
		ctx.Request.Header.Set(service.MediaGenerationBatchClientVersionHeader, version)
		reply, e := mediaV2QuoteForClient(ctx, quote)
		require.NoError(t, e)
		projected, e := projectMediaV2TaskForClient(ctx, task, quote)
		require.NoError(t, e)
		if version == "2" {
			require.NotNil(t, reply.Batch)
			require.Contains(t, projected, "batch")
		} else {
			require.Nil(t, reply.Batch)
			require.NotContains(t, projected, "batch")
		}
		assert.Equal(t, "running", projected["status"])
		assert.Equal(t, false, projected["is_final"])
		assert.Equal(t, original, string(quote.UsageFactsJSON), "wire compatibility must not rewrite original frozen receipt")
	}
	quote.Kind = "video"
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/tasks/original", nil)
	ctx.Request.Header.Set(service.MediaGenerationBatchClientVersionHeader, "1")
	reply, err := mediaV2QuoteForClient(ctx, quote)
	require.NoError(t, err)
	require.NotNil(t, reply.Batch, "old video batch receipt remains intact")
}
