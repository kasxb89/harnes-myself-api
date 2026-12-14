package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	kittypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
	"gorm.io/gorm/clause"
)

// Opt-in operator fixture uses the exact thirty reviewable production drafts,
// actual dashboard authentication/CAS, relay adapters and disposable ledgers.
// Provider traffic is synthetic unless an explicitly fenced loopback proxy is supplied.
func TestQualifiedThirtyStandardTextHTTPPublicationAndSingleSettlement(t *testing.T) {
	path := os.Getenv("TEST_TEXT30_DEFINITIONS")
	if path == "" {
		t.Skip("requires the explicitly authorized thirty-model definition file")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var definitions []model.ModelConfiguration
	require.NoError(t, common.Unmarshal(raw, &definitions))
	require.Len(t, definitions, 30)
	f := unifiedConfigurationFixture(t)
	oldFX := operation_setting.USDExchangeRate
	operation_setting.USDExchangeRate = 7.3
	t.Cleanup(func() { operation_setting.USDExchangeRate = oldFX })
	base := "https://text30.fixture"
	for _, id := range []int{24, 48, 49} {
		ch := model.Channel{Id: id, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: fmt.Sprintf("Text30 local %d", id), Models: fmt.Sprintf("preserved-channel-%d", id), Group: "default,product", Key: "synthetic-text30-key", BaseURL: &base}
		require.NoError(t, ch.Insert())
	}
	root := model.User{Username: "text30-configuration-root", AffCode: "tx30root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, f.db.Create(&root).Error)
	login, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "text30-local-proof")
	require.NoError(t, err)
	admin := func(method, path string, body any) model.ModelConfigurationSnapshot {
		encoded, err := common.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+login.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, req)
		require.Equal(t, 200, response.Code, response.Body.String())
		var result struct {
			Success bool                             `json:"success"`
			Data    model.ModelConfigurationSnapshot `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		require.True(t, result.Success, response.Body.String())
		return result.Data
	}
	names := make([]string, 0, 30)
	for _, def := range definitions {
		current := admin("GET", "/api/option/model_catalog?model="+def.ModelName, nil)
		require.Len(t, current.Entries, 1)
		admin("PUT", "/api/option/model_catalog/draft?model="+def.ModelName, map[string]any{"revision": current.Revision, "base_version": current.Entries[0].BaseVersion, "definition": def})
		names = append(names, def.ModelName)
	}
	before := unifiedRequest(t, f, "GET", "/v1/models", "", "")
	for _, name := range names {
		assert.NotContains(t, before.Body.String(), `"id":"`+name+`"`, "drafts are never live")
	}
	current := admin("GET", "/api/option/model_catalog", nil)
	admin("POST", "/api/option/model_catalog/publish", map[string]any{"revision": current.Revision, "models": names})
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	directory := unifiedRequest(t, f, "GET", "/v1/models", "", "")
	pricing := unifiedRequest(t, f, "GET", "/api/pricing", "", "")
	require.Equal(t, 200, directory.Code, directory.Body.String())
	require.Equal(t, 200, pricing.Code, pricing.Body.String())
	var catalog struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(directory.Body.Bytes(), &catalog))
	entries := map[string]map[string]any{}
	for _, entry := range catalog.Data {
		entries[entry["id"].(string)] = entry
	}
	cases := []map[string]any{}
	for _, def := range definitions {
		t.Run(def.ModelName, func(t *testing.T) {
			entry := entries[def.ModelName]
			require.NotNil(t, entry)
			caps := entry["parameters"].(map[string]any)["x-text-capabilities"].(map[string]any)
			assert.Equal(t, true, caps["vision"])
			assert.Equal(t, true, caps["tools"])
			assert.EqualValues(t, *def.ContextWindow, entry["context_window"])
			assert.EqualValues(t, *def.MaxOutputTokens, entry["max_output_tokens"])
			version := model.ModelExecutionConfigurationVersion(def.ModelName, published[def.ModelName])
			if proxy := os.Getenv("TEST_TEXT30_PROVIDER_PROXY"); proxy != "" {
				cases = append(cases, qualifiedThirtyLiveProbe(t, f, def, version, proxy))
				return
			}
			posts := 0
			var native map[string]any
			service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
				require.Equal(t, "text30.fixture", request.URL.Host, "all real egress is forbidden")
				require.Equal(t, "POST", request.Method)
				posts++
				require.NoError(t, common.DecodeJson(request.Body, &native))
				if def.Routes[0].TextProtocol == "ycapi_fixed_lane" {
					assert.Equal(t, "/api/v1/model-runtime/invoke", request.URL.Path)
					assert.Equal(t, def.Routes[0].UpstreamModel, native["model_id"])
					assert.NotEmpty(t, native["lane_id"])
				} else {
					assert.Equal(t, "/v1/chat/completions", request.URL.Path)
					assert.Equal(t, def.Routes[0].UpstreamModel, native["model"])
				}
				body := `{"id":"text30-local","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"qualified local answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100,"prompt_tokens_details":{"cached_tokens":0}}}`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})
			wallet, token := f.balance(t)
			var logCount int64
			require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&logCount).Error)
			payload, err := common.Marshal(map[string]any{"model": def.ModelName, "messages": []any{map[string]any{"role": "user", "content": "one local standard request"}}, "max_tokens": 256})
			require.NoError(t, err)
			stale := unifiedRequest(t, f, "POST", "/v1/chat/completions", string(payload), strings.Repeat("0", 64))
			require.Equal(t, 400, stale.Code, stale.Body.String())
			assert.Zero(t, posts)
			afterWallet, afterToken := f.balance(t)
			assert.Equal(t, wallet, afterWallet)
			assert.Equal(t, token, afterToken)
			response := unifiedRequest(t, f, "POST", "/v1/chat/completions", string(payload), version)
			require.Equal(t, 200, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), "qualified local answer")
			assert.Equal(t, 1, posts)
			var consumption model.Log
			require.NoError(t, f.logDB.Where("type = ? AND model_name = ?", model.LogTypeConsume, def.ModelName).Order("id DESC").First(&consumption).Error)
			afterWallet, afterToken = f.balance(t)
			assert.Equal(t, consumption.Quota, wallet-afterWallet)
			assert.Equal(t, consumption.Quota, token-afterToken)
			var afterCount int64
			require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&afterCount).Error)
			assert.Equal(t, logCount+1, afterCount)
			rows := entry["retail_price_rows"].([]any)
			prices := map[string]decimal.Decimal{}
			for _, item := range rows {
				row := item.(map[string]any)
				prices[row["direction"].(string)] = decimal.RequireFromString(row["retail_cny"].(string))
			}
			expected := prices["input"].Mul(decimal.NewFromInt(1000)).Add(prices["output"].Mul(decimal.NewFromInt(100))).Div(decimal.NewFromInt(1000000)).Div(decimal.RequireFromString("7.3")).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
			quota, clamp := common.QuotaRoundChecked(expected.InexactFloat64())
			assert.Nil(t, clamp)
			assert.Equal(t, quota, consumption.Quota, "one engine conversion, no supplier multiplier applied again")
			cases = append(cases, map[string]any{"model": def.ModelName, "provider_posts": posts, "consume_logs": afterCount - logCount, "quota": consumption.Quota, "native_request": native, "body": response.Body.String(), "stale_status": stale.Code})
		})
	}
	if output := os.Getenv("TEST_TEXT30_HTTP_OUTPUT"); output != "" && !t.Failed() {
		scope := "Actual local Go authenticated HTTP and disposable ledgers; all provider traffic synthetic"
		if os.Getenv("TEST_TEXT30_PROVIDER_PROXY") != "" {
			scope = "Actual local Go and disposable ledgers, original supplier responses via one-send fenced proxy"
		}
		raw, err := common.Marshal(map[string]any{"scope": scope, "directory": common.RawMessage(directory.Body.Bytes()), "pricing": common.RawMessage(pricing.Body.Bytes()), "cases": cases})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(output, raw, 0600))
	}
}

func qualifiedThirtyLiveProbe(t *testing.T, f *h3RouterFixture, def model.ModelConfiguration, version, proxy string) map[string]any {
	t.Helper()
	u, err := url.Parse(proxy)
	require.NoError(t, err)
	require.Equal(t, "http", u.Scheme)
	require.Equal(t, "127.0.0.1", u.Hostname(), "the private qualification proxy must be loopback-only")
	nonce, runID := os.Getenv("TEST_TEXT30_PROXY_NONCE"), os.Getenv("TEST_TEXT30_RUN_ID")
	require.NotEmpty(t, nonce)
	require.NotEmpty(t, runID)
	previousTimeout, previousStreamingTimeout := service.GetHttpClient().Timeout, constant.StreamingTimeout
	service.GetHttpClient().Timeout, constant.StreamingTimeout = 120*time.Second, 120
	t.Cleanup(func() {
		service.GetHttpClient().Timeout, constant.StreamingTimeout = previousTimeout, previousStreamingTimeout
	})
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 115 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	phase, posts := "vision_tool", 0
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "text30.fixture", request.URL.Host)
		posts++
		body, err := io.ReadAll(io.LimitReader(request.Body, 2<<20))
		require.NoError(t, err)
		forward, err := http.NewRequestWithContext(request.Context(), "POST", proxy+"/invoke", bytes.NewReader(body))
		require.NoError(t, err)
		forward.Header.Set("Content-Type", "application/json")
		forward.Header.Set("X-Text30-Nonce", nonce)
		forward.Header.Set("X-Text30-Model", def.ModelName)
		forward.Header.Set("X-Text30-Phase", phase)
		return client.Do(forward)
	})
	img := image.NewNRGBA(image.Rect(0, 0, 128, 128))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: 237, G: 24, B: 19, A: 255}), image.Point{}, draw.Src)
	var imageBytes bytes.Buffer
	require.NoError(t, png.Encode(&imageBytes, img))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(runID+def.ModelName)))
	value, returned := "V"+digest[:12], "R"+digest[12:28]
	tools := []any{map[string]any{"type": "function", "function": map[string]any{"name": "echo_probe", "description": "Return the provided value and observed image color", "parameters": map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string"}, "color": map[string]any{"type": "string"}}, "required": []string{"value", "color"}, "additionalProperties": false}}}}
	user := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Call echo_probe exactly once with value " + value + ". Set color to the dominant color you see in the attached image, as one lowercase English color word. Do not answer directly."}, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(imageBytes.Bytes())}}}}
	messages := []any{user}
	results := []map[string]any{}
	for _, step := range []string{"vision_tool", "tool_roundtrip"} {
		phase = step
		choice := any(map[string]any{"type": "function", "function": map[string]any{"name": "echo_probe"}})
		if step == "tool_roundtrip" {
			choice = "none"
		}
		payload, err := common.Marshal(map[string]any{"model": def.ModelName, "messages": messages, "tools": tools, "tool_choice": choice, "stream": true, "max_tokens": 1024, "stream_options": map[string]any{"include_usage": true}})
		require.NoError(t, err)
		wallet, token := f.balance(t)
		beforePosts := posts
		var count int64
		require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&count).Error)
		req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer sk-h3routeradmin")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(service.ModelConfigurationHeader, version)
		req.Header.Set("X-Yunshu-Text-Reselection", "1")
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, req)
		if output := os.Getenv("TEST_TEXT30_LIVE_EVIDENCE"); output != "" {
			require.NoError(t, os.MkdirAll(output, 0700))
			evidence, err := common.Marshal(map[string]any{"model": def.ModelName, "phase": step, "status": response.Code, "body": response.Body.String(), "gateway_transport_calls": posts - beforePosts, "scope": "original supplier bytes through actual Go; production and customer ledgers untouched"})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(output, def.ModelName+"--"+step+".json"), evidence, 0600))
		}
		require.Equal(t, 200, response.Code, response.Body.String())
		require.Equal(t, beforePosts+1, posts, "no hidden provider retry")
		text, callID, function, arguments, done := "", "", "", "", false
		for _, line := range strings.Split(response.Body.String(), "\n") {
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				done = true
				continue
			}
			var frame struct {
				Choices []struct {
					Delta struct {
						Content   string `json:"content"`
						ToolCalls []struct {
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
			}
			require.NoError(t, common.Unmarshal([]byte(data), &frame))
			for _, c := range frame.Choices {
				text += c.Delta.Content
				for _, call := range c.Delta.ToolCalls {
					callID += call.ID
					function += call.Function.Name
					arguments += call.Function.Arguments
				}
			}
		}
		require.True(t, done, "a completed public stream is required")
		if step == "vision_tool" {
			require.Equal(t, "echo_probe", function)
			require.NotEmpty(t, callID)
			var args map[string]string
			require.NoError(t, common.Unmarshal([]byte(arguments), &args))
			require.Equal(t, value, args["value"])
			require.Equal(t, "red", strings.ToLower(strings.TrimSpace(args["color"])), "actual image understanding must survive the gateway")
			var assistantContent any
			if text != "" {
				assistantContent = text
			}
			messages = append(messages, map[string]any{"role": "assistant", "content": assistantContent, "tool_calls": []any{map[string]any{"id": callID, "type": "function", "function": map[string]any{"name": function, "arguments": arguments}}}}, map[string]any{"role": "tool", "tool_call_id": callID, "content": returned}, map[string]any{"role": "user", "content": "Reply with exactly the tool result, with no other text."})
		} else {
			require.Contains(t, text, returned)
			require.Empty(t, function)
		}
		var consumption model.Log
		require.NoError(t, f.logDB.Where("type = ? AND model_name = ?", model.LogTypeConsume, def.ModelName).Order("id DESC").First(&consumption).Error)
		afterWallet, afterToken := f.balance(t)
		require.Equal(t, consumption.Quota, wallet-afterWallet)
		require.Equal(t, consumption.Quota, token-afterToken)
		var after int64
		require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&after).Error)
		require.Equal(t, count+1, after)
		require.Greater(t, consumption.PromptTokens, 0)
		require.Greater(t, consumption.CompletionTokens, 0)
		results = append(results, map[string]any{"phase": step, "provider_posts": posts - beforePosts, "consume_logs": after - count, "quota": consumption.Quota, "input_tokens": consumption.PromptTokens, "output_tokens": consumption.CompletionTokens, "body": response.Body.String()})
	}
	return map[string]any{"model": def.ModelName, "scope": "real supplier calls, isolated gateway user and ledger only; no customer or production billing", "steps": results}
}

func unifiedConfigurationFixture(t *testing.T) *h3RouterFixture {
	t.Helper()
	common.OptionMapRWMutex.RLock()
	old := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	t.Cleanup(func() { common.OptionMapRWMutex.Lock(); common.OptionMap = old; common.OptionMapRWMutex.Unlock() })
	f := newVideoQueueFixture(t, 1)
	common.OptionMapRWMutex.Lock()
	if common.OptionMap == nil {
		common.OptionMap = map[string]string{}
	}
	common.OptionMapRWMutex.Unlock()
	f.engine = gin.New()
	f.engine.Use(middleware.RequestId())
	SetRouter(f.engine, WebAssets{})
	require.NoError(t, f.db.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}))
	require.NoError(t, f.logDB.AutoMigrate(&model.AuditLog{}))
	t.Cleanup(func() { model.InvalidatePricingCache() })
	settings := config.GlobalConfig.ExportAllConfigs()
	restorers := []struct {
		value   string
		restore func(string) error
	}{
		{ratio_setting.ModelRatio2JSONString(), ratio_setting.UpdateModelRatioByJSONString},
		{ratio_setting.CompletionRatio2JSONString(), ratio_setting.UpdateCompletionRatioByJSONString},
		{ratio_setting.CacheRatio2JSONString(), ratio_setting.UpdateCacheRatioByJSONString},
		{ratio_setting.CreateCacheRatio2JSONString(), ratio_setting.UpdateCreateCacheRatioByJSONString},
		{ratio_setting.ImageRatio2JSONString(), ratio_setting.UpdateImageRatioByJSONString},
		{ratio_setting.AudioRatio2JSONString(), ratio_setting.UpdateAudioRatioByJSONString},
		{ratio_setting.AudioCompletionRatio2JSONString(), ratio_setting.UpdateAudioCompletionRatioByJSONString},
	}
	t.Cleanup(func() {
		for _, restore := range restorers {
			require.NoError(t, restore.restore(restore.value))
		}
		require.NoError(t, config.GlobalConfig.LoadFromDB(settings))
	})
	require.NoError(t, model.UpdateModelPricingOptions(map[string]string{"ModelPrice": ratio_setting.ModelPrice2JSONString()}))
	return f
}

func publishUnifiedFixture(t *testing.T, name string, change func(*model.ModelConfiguration)) model.PublishedModelConfiguration {
	t.Helper()
	snapshot, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.Len(t, snapshot.Entries, 1)
	entry := snapshot.Entries[0]
	def := entry.Definition
	if def.Kind == "text" {
		def.ContextWindow = common.GetPointer(32768)
		def.MaxOutputTokens = common.GetPointer(4096)
	}
	def.Pricing = model.PricingValues{"ModelPrice": float64(0.01)}
	def.Source = "Local administrator specification"
	change(&def)
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, entry.BaseVersion, def))
	draft, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(draft.Revision, []string{name}, ""))
	current, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	return current[name]
}

func unifiedRequest(t *testing.T, f *h3RouterFixture, method, path, body, version string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer sk-h3routeradmin")
	req.Header.Set("Content-Type", "application/json")
	if path == "/v1/images/generations" {
		req.Header.Set("Prefer", "respond-async")
	}
	if version != "" {
		req.Header.Set(service.ModelConfigurationHeader, version)
	}
	recorder := httptest.NewRecorder()
	f.engine.ServeHTTP(recorder, req)
	return recorder
}

func TestUnifiedModelConfigurationDraftPublicationRollbackAndIsolation(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	channel := model.Channel{Id: 1100, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Text fixture", Models: "old-model,disabled-old", Group: "default", Key: "private-fixture"}
	require.NoError(t, f.db.Create(&channel).Error)
	require.NoError(t, f.db.Create(&model.Ability{ChannelId: 1100, Group: "default", Model: "old-model", Enabled: true}).Error)
	require.NoError(t, f.db.Create(&model.Ability{ChannelId: 1100, Group: "default", Model: "disabled-old", Enabled: false}).Error)
	first := publishUnifiedFixture(t, "dynamic-text", func(def *model.ModelConfiguration) {
		def.DisplayName = "Dynamic text"
		def.Enabled = true
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 1100, Group: "default", UpstreamModel: "native-text", Enabled: true}}
	})
	var disabled model.Ability
	require.NoError(t, f.db.Where("model = ?", "disabled-old").First(&disabled).Error)
	assert.False(t, disabled.Enabled)
	current, err := model.GetModelConfigurationSnapshot("dynamic-text")
	require.NoError(t, err)
	require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, current.Entries[0].Definition))
	assert.ErrorIs(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, current.Entries[0].Definition), model.ErrModelConfigurationConflict)
	// A saved draft has no public effect. Publishing stale routes/prices fails.
	version := model.ModelExecutionConfigurationVersion("dynamic-text", first)
	directory := unifiedRequest(t, f, "GET", "/v1/models", "", "")
	require.Equal(t, 200, directory.Code, directory.Body.String())
	assert.Contains(t, directory.Body.String(), version)
	assert.NotContains(t, directory.Body.String(), "private-fixture")
	assert.NotContains(t, directory.Body.String(), "channel_id")
	changed := publishUnifiedFixture(t, "dynamic-text", func(def *model.ModelConfiguration) {
		def.DisplayName = "Changed text"
		def.Pricing["ModelPrice"] = float64(0.02)
		def.MaxOutputTokens = common.GetPointer(2048)
	})
	assert.NotEqual(t, version, model.ModelExecutionConfigurationVersion("dynamic-text", changed))
	state, err := model.GetModelConfigurationSnapshot("")
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(state.Revision, nil, first.Version))
	restored, err := model.GetModelConfigurationSnapshot("dynamic-text")
	require.NoError(t, err)
	assert.Equal(t, "Dynamic text", restored.Entries[0].Definition.DisplayName)
	assert.NotEqual(t, first.Version, restored.Entries[0].Published.Version)
	_, err = model.GetModelConfigurationHistory(changed.Version)
	require.NoError(t, err)
	assert.Error(t, model.UpdateOption(model.ModelConfigurationKey, "{}"))
	assert.Error(t, model.UpdateOptionsBulk(map[string]string{strings.ToLower(model.ModelConfigurationHistoryPrefix) + first.Version: "{}"}))
	// Actual dashboard authentication, rather than context-role injection.
	root := model.User{Username: "configuration-root", AffCode: "ucroot", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, f.db.Create(&root).Error)
	login, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "local-admin")
	require.NoError(t, err)
	request := httptest.NewRequest("GET", "/api/option/model_catalog", nil)
	request.Header.Set("Authorization", "Bearer "+login.AccessToken)
	response := httptest.NewRecorder()
	f.engine.ServeHTTP(response, request)
	assert.Equal(t, 200, response.Code, response.Body.String())
	unauthorized := unifiedRequest(t, f, "GET", "/api/option/model_catalog", "", "")
	assert.NotEqual(t, 200, unauthorized.Code)
}

func TestUnifiedModelConfigurationMediaTaskQueueAndUnsentReceipts(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	policy := func(def *model.ModelConfiguration) {
		def.Kind = "video"
		def.Parameters = map[string]any{"type": "object", "properties": map[string]any{"seconds": map[string]any{"type": "integer", "enum": []any{float64(5), float64(10)}, "default": float64(5)}}}
	}
	first := publishUnifiedFixture(t, "MiniMax-H3", policy)
	version := model.ModelExecutionConfigurationVersion("MiniMax-H3", first)
	wallet, token := f.balance(t)
	fixtures := []map[string]any{}
	capture := func(name string, r *httptest.ResponseRecorder) {
		var body any
		require.NoError(t, common.Unmarshal(r.Body.Bytes(), &body))
		fixtures = append(fixtures, map[string]any{"name": name, "status": r.Code, "headers": r.Header(), "body": body, "observations": unifiedObservations(t, f)})
	}
	invalid := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"MiniMax-H3","prompt":"local invalid duration","seconds":15}`, version)
	require.Equal(t, 400, invalid.Code, invalid.Body.String())
	assert.Contains(t, invalid.Body.String(), "model_parameters_invalid")
	assert.Zero(t, f.posts)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, wallet, afterWallet)
	assert.Equal(t, token, afterToken)
	capture("invalid-parameters", invalid)
	envelope := `{"schema_version":1,"queue_id":"vq_00000000-0000-4000-8000-000000007101","operation_id":"00000000-0000-4000-8000-000000007101","request":{"model":"MiniMax-H3","prompt":"local accepted intent","seconds":5}}`
	queued := unifiedRequest(t, f, "POST", "/v1/video/queue", envelope, version)
	require.Equal(t, 202, queued.Code, queued.Body.String())
	capture("queued-before-update", queued)
	accepted := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"MiniMax-H3","prompt":"local accepted task","seconds":5}`, version)
	require.Equal(t, 200, accepted.Code, accepted.Body.String())
	assert.Equal(t, 1, f.posts)
	capture("accepted-before-update", accepted)
	var task model.Task
	require.NoError(t, f.db.Order("id DESC").First(&task).Error)
	publishUnifiedFixture(t, "MiniMax-H3", func(def *model.ModelConfiguration) {
		policy(def)
		def.DisplayName = "Updated video"
		def.Pricing["ModelPrice"] = float64(0.02)
	})
	stale := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"MiniMax-H3","prompt":"stale","seconds":5}`, version)
	require.Equal(t, 400, stale.Code, stale.Body.String())
	assert.Contains(t, stale.Body.String(), "model_config_changed")
	assert.Equal(t, "rejected-before-billing", stale.Header().Get(service.ModelConfigurationResultHeader))
	assert.Equal(t, 1, f.posts)
	capture("stale-video", stale)
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	replay := unifiedRequest(t, f, "POST", "/v1/video/queue", envelope, model.ModelExecutionConfigurationVersion("MiniMax-H3", published["MiniMax-H3"]))
	require.Equal(t, 200, replay.Code, replay.Body.String())
	assert.Contains(t, replay.Body.String(), version)
	assert.Equal(t, version, replay.Header().Get(service.ModelConfigurationHeader), "recovery echoes the original item, never the newer request version")
	capture("existing-operation-replay", replay)
	summary, err := service.RunVideoQueueOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Dispatched)
	assert.Equal(t, 1, f.posts)
	item, err := model.GetVideoQueueOperation(context.Background(), 791, "00000000-0000-4000-8000-000000007101")
	require.NoError(t, err)
	assert.Equal(t, "not_submitted", item.SubmissionState)
	assert.Equal(t, "model_config_changed", item.ErrorCode)
	recovered := unifiedRequest(t, f, "GET", "/v1/tasks/"+task.TaskID, "", version)
	require.Equal(t, 200, recovered.Code, recovered.Body.String())
	assert.Equal(t, 1, f.posts)
	capture("original-task-readable", recovered)
	if dir := os.Getenv("UNIFIED_CONFIG_FIXTURE_DIR"); dir != "" {
		require.NoError(t, os.MkdirAll(dir, 0700))
		encoded, err := common.Marshal(fixtures)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "media-http-fixtures.json"), encoded, 0600))
	}
}

func TestUnifiedModelConfigurationParameterAuthoringSafety(t *testing.T) {
	for _, key := range []string{"x-task-plugin", "x-image-receipt-recovery", "headers", "base_url", "transport"} {
		schema := map[string]any{"type": "object", "properties": map[string]any{}, key: map[string]any{"enabled": true}}
		assert.Error(t, model.ValidateModelParameterSchema("image", schema), fmt.Sprintf("host authority %s", key))
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"reference_videos": false, "frame_images": false}}
	for _, raw := range []string{
		`{"metadata":{"reference_video":["https://fixture.example/video.mp4"]}}`,
		`{"metadata":{"content":[{"type":"video_url","video_url":{"url":"https://fixture.example/video.mp4"}}]}}`,
		`{"metadata":{"first_frame_image":"https://fixture.example/frame.png"}}`,
	} {
		var request map[string]any
		require.NoError(t, common.UnmarshalJsonStr(raw, &request))
		assert.Error(t, model.ModelParameterValues(schema, request), raw)
	}
	assert.NoError(t, model.ModelParameterValues(schema, map[string]any{"prompt": "text only"}))
	var base, controls map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"type":"object","properties":{"seconds":{"type":"integer","enum":[5,10],"default":10},"resolution":{"type":"string","enum":["768P"]}},"oneOf":[{"properties":{"seconds":{"type":"integer","const":5}}},{"properties":{"seconds":{"type":"integer","const":10}}}],"x-reference-limits":{"images":9,"videos":3,"audios":3},"x-task-plugin":{"key":"fixture"}}`, &base))
	require.NoError(t, common.UnmarshalJsonStr(`{"type":"object","properties":{"seconds":{"type":"integer","enum":[5]},"reference_videos":false}}`, &controls))
	projected := model.ProjectModelConfigurationParameters(base, controls)
	assert.Len(t, projected["oneOf"], 1)
	assert.EqualValues(t, 0, projected["x-reference-limits"].(map[string]any)["videos"])
	assert.Equal(t, "fixture", projected["x-task-plugin"].(map[string]any)["key"])
	assert.Contains(t, projected["properties"], "resolution")
	assert.NotContains(t, projected["properties"].(map[string]any)["seconds"], "default")
	assert.Len(t, base["oneOf"], 2, "projection cannot mutate the adapter cache")
}

func TestUnifiedModelConfigurationCostHistoryAndSelectedRouteCAS(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	require.NoError(t, f.db.Create(&model.Channel{Id: 1110, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Models: "cost-test", Group: "default", Name: "Cost fixture", Key: "synthetic-before"}).Error)
	old := model.ModelProfitCostRule{ChannelID: 1110, ModelName: "cost-test", Kind: "request", EffectiveFrom: time.Now().Unix() - 60, UnitCostCNY: common.GetPointer(0.05), Source: "Local synthetic cost evidence"}
	_, err := model.SaveModelProfitCostRules(context.Background(), model.ModelProfitCostRules{SchemaVersion: 1, Rules: []model.ModelProfitCostRule{old}})
	require.NoError(t, err)
	first := publishUnifiedFixture(t, "cost-test", func(def *model.ModelConfiguration) {
		def.Enabled = true
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 1110, Group: "default", UpstreamModel: "native-cost", Enabled: true}}
		def.CostRules = []model.ModelProfitCostRule{old}
	})
	publishUnifiedFixture(t, "cost-test", func(def *model.ModelConfiguration) { def.CostRules[0].UnitCostCNY = common.GetPointer(0.10) })
	costs, err := model.GetModelProfitCostRules(context.Background())
	require.NoError(t, err)
	require.Len(t, costs.Rules, 2)
	assert.Equal(t, old, costs.Rules[0], "old procurement evidence is append-only")
	// A rollback creates a new effective record; it does not restore old rows.
	time.Sleep(time.Until(time.Unix(costs.Rules[1].EffectiveFrom+1, 0)))
	snapshot, err := model.GetModelConfigurationSnapshot("cost-test")
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, nil, first.Version))
	costs, err = model.GetModelProfitCostRules(context.Background())
	require.NoError(t, err)
	require.Len(t, costs.Rules, 3)
	assert.Equal(t, old, costs.Rules[0])
	assert.Equal(t, 0.05, *costs.Rules[2].UnitCostCNY)
	snapshot, err = model.GetModelConfigurationSnapshot("cost-test")
	require.NoError(t, err)
	entry := snapshot.Entries[0]
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, entry.BaseVersion, entry.Definition))
	before := model.ModelExecutionConfigurationVersion("cost-test", *entry.Published)
	require.NoError(t, f.db.Model(&model.Channel{}).Where("id = ?", 1110).Update("key", "synthetic-after").Error)
	assert.NotEqual(t, before, model.ModelExecutionConfigurationVersion("cost-test", *entry.Published))
	snapshot, err = model.GetModelConfigurationSnapshot("cost-test")
	require.NoError(t, err)
	assert.ErrorIs(t, model.PublishModelConfigurations(snapshot.Revision, []string{"cost-test"}, ""), model.ErrModelConfigurationConflict)
	assert.Zero(t, f.posts)
}

func writeUnifiedFixtures(t *testing.T, name string, fixtures []map[string]any) {
	t.Helper()
	if dir := os.Getenv("UNIFIED_CONFIG_FIXTURE_DIR"); dir != "" {
		require.NoError(t, os.MkdirAll(dir, 0700))
		encoded, err := common.Marshal(fixtures)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), encoded, 0600))
	}
}

func unifiedObservations(t *testing.T, f *h3RouterFixture) map[string]any {
	t.Helper()
	wallet, token := f.balance(t)
	var consumes, tasks int64
	require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&consumes).Error)
	require.NoError(t, f.db.Model(&model.Task{}).Count(&tasks).Error)
	return map[string]any{"provider_post_count": f.posts, "consume_count": consumes, "user_quota": wallet, "token_quota": token, "task_count": tasks}
}

func unifiedHTTPFixture(t *testing.T, f *h3RouterFixture, name string, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body any
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
	return map[string]any{"name": name, "status": response.Code, "headers": response.Header(), "body": body, "observations": unifiedObservations(t, f)}
}

func TestUnifiedModelConfigurationCatalogTransitionFixtures(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	require.NoError(t, f.db.Create(&model.Channel{Id: 1105, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Models: "legacy-only", Group: "default", Name: "Catalog transition fixture", Key: "synthetic-catalog-key"}).Error)
	records := []map[string]any{}
	capture := func(stage string) {
		for _, endpoint := range []struct{ name, path string }{{"models", "/v1/models"}, {"pricing", "/api/pricing"}} {
			response := unifiedRequest(t, f, "GET", endpoint.path, "", "")
			require.Equal(t, 200, response.Code, response.Body.String())
			var body any
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
			records = append(records, map[string]any{"name": "catalog-" + stage + "-" + endpoint.name, "method": "GET", "path": endpoint.path, "status": response.Code, "headers": response.Header(), "body": body, "observations": unifiedObservations(t, f)})
		}
	}
	capture("before-publish")
	initial, err := model.GetModelConfigurationSnapshot("catalog-new-text")
	require.NoError(t, err)
	entry := initial.Entries[0]
	def := entry.Definition
	def.DisplayName = "Catalog new text"
	def.Enabled = true
	def.Source = "Synthetic local capability evidence; not a supplier maximum"
	def.ContextWindow = common.GetPointer(20480)
	def.MaxOutputTokens = common.GetPointer(2048)
	def.Pricing = model.PricingValues{"ModelPrice": float64(0.01)}
	def.Routes = []model.ModelConfigurationRoute{{ChannelID: 1105, Group: "default", UpstreamModel: "native-catalog-text", Enabled: true}}
	require.NoError(t, model.SaveModelConfigurationDraft(initial.Revision, entry.BaseVersion, def))
	capture("draft")
	snapshot, err := model.GetModelConfigurationSnapshot(def.ModelName)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{def.ModelName}, ""))
	capture("published")
	updated, err := model.GetModelConfigurationSnapshot(def.ModelName)
	require.NoError(t, err)
	def = updated.Entries[0].Definition
	def.MaxOutputTokens = common.GetPointer(1024)
	def.Pricing["ModelPrice"] = float64(0.02)
	require.NoError(t, model.SaveModelConfigurationDraft(updated.Revision, updated.Entries[0].BaseVersion, def))
	snapshot, err = model.GetModelConfigurationSnapshot(def.ModelName)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(snapshot.Revision, []string{def.ModelName}, ""))
	capture("updated")
	writeUnifiedFixtures(t, "catalog-http-fixtures.json", records)
	assert.Zero(t, f.posts)
}

func TestUnifiedModelConfigurationNewMediaOnIntegratedAdapters(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldDisplay := operation_setting.GetGeneralSetting().QuotaDisplayType
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeCNY
	t.Cleanup(func() { operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplay })
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	nativeImage := "ycapi-doubao-seedream-5-0-pro"
	base := "https://ycapi.fixture"
	imageChannel := model.Channel{Id: 1106, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Integrated image fixture", Models: nativeImage, Group: "default", Key: "synthetic-integrated-image", BaseURL: &base}
	imageChannel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, imageChannel.Insert())
	require.NoError(t, f.db.Create(&model.Channel{Id: 1107, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Models: "legacy-text", Group: "default", Name: "Combined text fixture", Key: "synthetic-combined-text"}).Error)
	publishUnifiedFixture(t, "catalog-new-text", func(def *model.ModelConfiguration) {
		def.DisplayName = "Catalog new text"
		def.Enabled = true
		def.ContextWindow = common.GetPointer(131072)
		def.MaxOutputTokens = common.GetPointer(4096)
		def.Source = "Synthetic local provider accepts 131072/4096 for full-tool interop; not product or native supplier capacity"
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 1107, Group: "default", UpstreamModel: "native-catalog-text", Enabled: true}}
	})
	for _, entry := range []struct {
		name, kind, native string
		channel            int
	}{{"catalog-new-image", "image", nativeImage, 1106}, {"catalog-new-video", "video", "MiniMax-H3", 790}} {
		publishUnifiedFixture(t, entry.name, func(def *model.ModelConfiguration) {
			def.Kind = entry.kind
			def.ContextWindow = nil
			def.MaxOutputTokens = nil
			def.DisplayName = entry.name
			def.Enabled = true
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: entry.channel, Group: "default", UpstreamModel: entry.native, Enabled: true}}
			if entry.kind == "video" {
				def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("local-video",u("seconds")*0.01)`}
				def.Parameters = map[string]any{"type": "object", "properties": map[string]any{
					"seconds":    map[string]any{"type": "integer", "enum": []any{float64(5), float64(10)}},
					"resolution": map[string]any{"type": "string", "enum": []any{"768P"}},
					"ratio":      map[string]any{"type": "string", "enum": []any{"16:9"}},
				}, "oneOf": []any{map[string]any{"type": "object", "properties": map[string]any{
					"seconds":    map[string]any{"type": "integer", "enum": []any{float64(5), float64(10)}},
					"resolution": map[string]any{"type": "string", "const": "768P"},
					"ratio":      map[string]any{"type": "string", "const": "16:9"},
				}}}}
			}
		})
	}
	require.NoError(t, model.SaveClientModelConfig(model.ClientModelConfig{SchemaVersion: 1, DefaultChatModel: "catalog-new-text", ModelOrder: []string{}}))
	require.NoError(t, model.SaveClientMediaDefaults(model.ClientMediaDefaults{SchemaVersion: 1, DefaultImageModel: "catalog-new-image", DefaultVideoModel: "catalog-new-video"}))
	require.NoError(t, model.RefreshMediaConcurrencyPools(context.Background()))
	records := []map[string]any{}
	for _, path := range []string{"/v1/models", "/api/pricing", "/api/status"} {
		response := unifiedRequest(t, f, "GET", path, "", "")
		require.Equal(t, 200, response.Code, response.Body.String())
		if path != "/api/status" {
			assert.Contains(t, response.Body.String(), "catalog-new-image")
			assert.Contains(t, response.Body.String(), "catalog-new-video")
			assert.Contains(t, response.Body.String(), "catalog-new-text")
			assert.Contains(t, response.Body.String(), "x-image-receipt-recovery")
			assert.Contains(t, response.Body.String(), "x-task-plugin")
			var catalog struct {
				Data []map[string]any `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &catalog))
			for _, entry := range catalog.Data {
				id, _ := entry["id"].(string)
				if id == "" {
					id, _ = entry["model_name"].(string)
				}
				if id != "catalog-new-image" && id != "catalog-new-video" {
					continue
				}
				rows, _ := entry["retail_price_rows"].([]any)
				want := 16
				if id == "catalog-new-video" {
					want = 2
				}
				require.Len(t, rows, want, "every declared complete specification has an actual engine-derived tariff")
				for _, raw := range rows {
					price := raw.(map[string]any)
					assert.Equal(t, fmt.Sprint(0.01*operation_setting.USDExchangeRate), price["retail_cny"])
					params := price["params"].(map[string]any)
					assert.Contains(t, params, "resolution")
					if id == "catalog-new-image" {
						assert.Contains(t, params, "size")
					} else {
						assert.Contains(t, params, "seconds")
						assert.Equal(t, "16:9", params["ratio"])
					}
				}
			}
		}
		record := unifiedHTTPFixture(t, f, "new-media-"+strings.ReplaceAll(path, "/", "-"), response)
		record["path"] = path
		records = append(records, record)
	}
	videoRecords, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	videoVersion := model.ModelExecutionConfigurationVersion("catalog-new-video", videoRecords["catalog-new-video"])

	// Display currency is part of the effective version, exactly as at runtime.
	videoVersion = model.ModelExecutionConfigurationVersion("catalog-new-video", videoRecords["catalog-new-video"])
	quote := unifiedRequest(t, f, "POST", "/v1/video/quote", `{"model":"catalog-new-video","works_count":1,"segments":[{"id":"new-video","parameters":{"seconds":5,"duration":5,"resolution":"768P","size":"768P","ratio":"16:9","aspect_ratio":"16:9","metadata":{"ratio":"16:9"}},"reference_counts":{"images":0,"videos":0,"audios":0}}]}`, videoVersion)
	require.Equal(t, 200, quote.Code, quote.Body.String())
	records = append(records, unifiedHTTPFixture(t, f, "new-video-quote", quote))
	created := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"catalog-new-video","prompt":"new video local fixture","seconds":5,"duration":5,"resolution":"768P","size":"768P","ratio":"16:9","aspect_ratio":"16:9","metadata":{"ratio":"16:9"}}`, videoVersion)
	require.Equal(t, 200, created.Code, created.Body.String())
	assert.Equal(t, 1, f.posts)
	createdRecord := unifiedHTTPFixture(t, f, "new-video-created", created)
	createdRecord["native_request"] = f.bodies[0]
	records = append(records, createdRecord)
	assert.Equal(t, "MiniMax-H3", f.bodies[0]["model"])
	assert.Equal(t, "768P", f.bodies[0]["resolution"])
	assert.Equal(t, "16:9", f.bodies[0]["ratio"])
	assert.EqualValues(t, 5, f.bodies[0]["duration"])
	id := created.Header().Get("X-New-Api-Task-Id")
	read := unifiedRequest(t, f, "GET", "/v1/tasks/"+id, "", "")
	require.Equal(t, 200, read.Code, read.Body.String())
	records = append(records, unifiedHTTPFixture(t, f, "new-video-canonical-task-read", read))
	// Adding a model on the H3 channel must retain its original admission binding.
	before := f.occupied(t)
	original := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"MiniMax-H3","prompt":"old model after channel extension","seconds":5}`, "")
	require.Equal(t, 200, original.Code, original.Body.String())
	assert.Equal(t, before+1, f.occupied(t))
	assert.Equal(t, 2, f.posts)
	// The client's generic alias DTO uses metadata reference lists rather than
	// hard-coded MiniMax model detection. Verify the actual native body.
	ref := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"catalog-new-video","prompt":"native alias references","seconds":5,"duration":5,"resolution":"768P","size":"768P","ratio":"16:9","aspect_ratio":"16:9","metadata":{"ratio":"16:9","content":[{"type":"text","text":"native alias references"},{"type":"image_url","image_url":{"url":"https://fixture.example/ref.png"},"role":"reference_image"}],"reference_video":["https://fixture.example/ref.mp4"],"reference_audio":["https://fixture.example/ref.mp3"]}}`, videoVersion)
	require.Equal(t, 200, ref.Code, ref.Body.String())
	require.Len(t, f.bodies, 3)
	encodedNative, err := common.Marshal(f.bodies[2])
	require.NoError(t, err)
	for _, expected := range []string{"reference_image", "reference_video", "reference_audio", "https://fixture.example/ref.png", "https://fixture.example/ref.mp4", "https://fixture.example/ref.mp3"} {
		assert.Contains(t, string(encodedNative), expected)
	}
	referenceRecord := unifiedHTTPFixture(t, f, "new-video-generic-reference-grammar", ref)
	referenceRecord["native_request"] = f.bodies[2]
	records = append(records, referenceRecord)
	upstream := service.GetHttpClient().Transport
	var nativeImageBody map[string]any
	var imageBytes bytes.Buffer
	require.NoError(t, png.Encode(&imageBytes, image.NewNRGBA(image.Rect(0, 0, 8, 8))))
	protected := service.GetSSRFProtectedHTTPClient()
	priorProtectedTransport := protected.Transport
	t.Cleanup(func() { protected.Transport = priorProtectedTransport })
	protected.Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "https://8.8.8.8/new-alias.png", request.URL.String())
		require.Equal(t, "GET", request.Method)
		assert.Empty(t, request.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/png"}, "Content-Length": []string{fmt.Sprint(imageBytes.Len())}}, Body: io.NopCloser(bytes.NewReader(imageBytes.Bytes())), ContentLength: int64(imageBytes.Len()), Request: request}, nil
	})
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != "ycapi.fixture" {
			return upstream.RoundTrip(request)
		}
		var body map[string]any
		var id any
		if request.Method == "POST" {
			f.posts++
			require.NoError(t, common.DecodeJson(request.Body, &body))
			assert.Equal(t, "doubao-seedream-5-0-pro", body["model_id"])
			nativeImageBody = body
			id = body["client_request_id"]
		} else {
			parts := strings.Split(request.URL.Path, "/")
			id = parts[len(parts)-1]
		}
		encoded, err := common.Marshal(map[string]any{"task_id": id, "model": "doubao-seedream-5-0-pro", "status": "completed", "is_final": true, "outputs": []any{map[string]any{"url": "https://8.8.8.8/new-alias.png"}}})
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(encoded)))}, nil
	})
	imageRecord := videoRecords["catalog-new-image"]
	imageVersion := model.ModelExecutionConfigurationVersion("catalog-new-image", imageRecord)
	image := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"catalog-new-image","prompt":"new image local fixture","resolution":"1k","size":"1:1","n":1}`, imageVersion)
	require.Equal(t, 202, image.Code, image.Body.String())
	createdImageRecord := unifiedHTTPFixture(t, f, "new-image-created", image)
	createdImageRecord["native_request"] = nativeImageBody
	records = append(records, createdImageRecord)
	imageID := image.Header().Get("X-New-Api-Task-Id")
	require.True(t, strings.HasPrefix(imageID, "task_"))
	for range 2 {
		service.RunTaskPollingOnce(context.Background(), nil)
	}
	imageRead := unifiedRequest(t, f, "GET", "/v1/tasks/"+imageID, "", "")
	require.Equal(t, 200, imageRead.Code, imageRead.Body.String())
	assert.Contains(t, imageRead.Body.String(), "SUCCESS")
	assert.Equal(t, 4, f.posts, "polling never resubmits a generated task")
	records = append(records, unifiedHTTPFixture(t, f, "new-image-completed-canonical-task", imageRead))
	artifacts := unifiedRequest(t, f, "GET", "/v1/tasks/"+imageID+"/artifacts", "", "")
	require.Equal(t, 200, artifacts.Code, artifacts.Body.String())
	artifactRecord := unifiedHTTPFixture(t, f, "new-image-artifacts", artifacts)
	artifactRecord["path"] = "/v1/tasks/" + imageID + "/artifacts"
	records = append(records, artifactRecord)
	content := unifiedRequest(t, f, "GET", "/v1/tasks/"+imageID+"/artifacts/image/content", "", "")
	require.Equal(t, 200, content.Code, content.Body.String())
	assert.Equal(t, imageBytes.Bytes(), content.Body.Bytes())
	records = append(records, map[string]any{"name": "new-image-artifact-content", "path": "/v1/tasks/" + imageID + "/artifacts/image/content", "status": content.Code, "headers": content.Header(), "body_base64": base64.StdEncoding.EncodeToString(content.Body.Bytes()), "observations": unifiedObservations(t, f)})
	publishUnifiedFixture(t, "catalog-new-text", func(def *model.ModelConfiguration) {
		def.ContextWindow = common.GetPointer(131072)
		def.MaxOutputTokens = common.GetPointer(3072)
		def.Source = "Synthetic local provider accepts 131072/3072 for second-turn interop; not a product or native supplier limit"
	})
	for _, path := range []string{"/v1/models", "/api/pricing", "/api/status"} {
		response := unifiedRequest(t, f, "GET", path, "", "")
		require.Equal(t, 200, response.Code, response.Body.String())
		record := unifiedHTTPFixture(t, f, "combined-after-update-"+strings.ReplaceAll(path, "/", "-"), response)
		record["path"] = path
		records = append(records, record)
	}
	assert.Equal(t, 4, f.posts)
	publishUnifiedFixture(t, "catalog-new-image", func(def *model.ModelConfiguration) { def.Pricing["ModelPrice"] = float64(0.02) })
	publishUnifiedFixture(t, "catalog-new-video", func(def *model.ModelConfiguration) {
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("local-video",u("seconds")*0.02)`}
	})
	for _, path := range []string{"/v1/models", "/api/pricing"} {
		response := unifiedRequest(t, f, "GET", path, "", "")
		require.Equal(t, 200, response.Code, response.Body.String())
		var catalog struct {
			Data []map[string]any `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &catalog))
		for _, entry := range catalog.Data {
			id, _ := entry["id"].(string)
			if id == "" {
				id, _ = entry["model_name"].(string)
			}
			if id != "catalog-new-image" && id != "catalog-new-video" {
				continue
			}
			prices, _ := entry["retail_price_rows"].([]any)
			require.NotEmpty(t, prices)
			for _, raw := range prices {
				assert.Equal(t, fmt.Sprint(0.02*operation_setting.USDExchangeRate), raw.(map[string]any)["retail_cny"])
			}
		}
		record := unifiedHTTPFixture(t, f, "combined-after-price-update-"+strings.ReplaceAll(path, "/", "-"), response)
		record["path"] = path
		records = append(records, record)
	}
	current, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	currentVersion := model.ModelExecutionConfigurationVersion("catalog-new-video", current["catalog-new-video"])
	updatedQuote := unifiedRequest(t, f, "POST", "/v1/video/quote", `{"model":"catalog-new-video","works_count":1,"segments":[{"id":"after-price","parameters":{"seconds":5,"resolution":"768P","ratio":"16:9"},"reference_counts":{"images":0,"videos":0,"audios":0}}]}`, currentVersion)
	require.Equal(t, 200, updatedQuote.Code, updatedQuote.Body.String())
	records = append(records, unifiedHTTPFixture(t, f, "new-video-quote-after-price-update", updatedQuote))
	assert.Equal(t, 4, f.posts, "catalog tariff calculation and changes never submit a generation")
	writeUnifiedFixtures(t, "new-media-catalog-http-fixtures.json", records)
}

func TestUnifiedModelConfigurationExistingH3AdmissionCompletesAfterChannelExtension(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	accepted := unifiedRequest(t, f, "POST", "/v1/videos", `{"model":"MiniMax-H3","prompt":"original paid task before local catalog edit","seconds":5}`, "")
	require.Equal(t, 200, accepted.Code, accepted.Body.String())
	id := accepted.Header().Get("X-New-Api-Task-Id")
	task := f.task(t, id)
	require.Equal(t, 1, f.posts)
	require.Equal(t, 1, f.occupied(t))
	originalBill, err := common.Marshal(task.PrivateData.BillingContext)
	require.NoError(t, err)
	wallet, token := f.balance(t)
	records := []map[string]any{unifiedHTTPFixture(t, f, "old-h3-accepted-before-model-addition", accepted)}
	publishUnifiedFixture(t, "local-later-video", func(def *model.ModelConfiguration) {
		def.Kind = "video"
		def.ContextWindow = nil
		def.MaxOutputTokens = nil
		def.Enabled = true
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 790, Group: "default", UpstreamModel: "MiniMax-H3", Enabled: true}}
	})
	assert.Equal(t, 1, f.occupied(t))
	assert.Equal(t, 1, f.posts)
	// New-submission guards must never be applied to a previously accepted
	// canonical task, even after its price and public route are withdrawn.
	currentPrices := ratio_setting.GetModelPriceCopy()
	delete(currentPrices, "MiniMax-H3")
	missingPrice, err := common.Marshal(currentPrices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(missingPrice)))
	assert.False(t, model.ModelBillingConfigured("MiniMax-H3"))
	require.NoError(t, f.db.Model(&model.Ability{}).Where("model = ?", "MiniMax-H3").Update("enabled", false).Error)
	readable := unifiedRequest(t, f, "GET", "/v1/tasks/"+id, "", "")
	require.Equal(t, 200, readable.Code, readable.Body.String())
	records = append(records, unifiedHTTPFixture(t, f, "old-h3-readable-after-model-addition", readable))
	originalTransport := service.GetHttpClient().Transport
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.Method != "GET" {
			return originalTransport.RoundTrip(request)
		}
		require.Equal(t, "metaso.cn", request.URL.Host)
		body, err := common.Marshal(map[string]any{"task": map[string]any{"id": task.GetUpstreamTaskID(), "status": "succeeded", "content": map[string]any{"url": "https://cdn.example/original-result.mp4"}}})
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	for range 2 {
		service.RunTaskPollingOnce(context.Background(), nil)
	}
	completed := f.task(t, id)
	assert.EqualValues(t, model.TaskStatusSuccess, completed.Status)
	assert.Equal(t, 0, f.occupied(t))
	assert.Equal(t, 1, f.posts)
	completedBill, err := common.Marshal(completed.PrivateData.BillingContext)
	require.NoError(t, err)
	assert.Equal(t, string(originalBill), string(completedBill))
	assert.Equal(t, task.GetUpstreamTaskID(), completed.GetUpstreamTaskID())
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, wallet, afterWallet)
	assert.Equal(t, token, afterToken)
	final := unifiedRequest(t, f, "GET", "/v1/tasks/"+id, "", "")
	require.Equal(t, 200, final.Code, final.Body.String())
	records = append(records, unifiedHTTPFixture(t, f, "old-h3-completed-original-result", final))
	writeUnifiedFixtures(t, "old-h3-live-task-http-fixtures.json", records)
}

func TestUnifiedModelConfigurationTextHTTPPricesAndCapacityPairs(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	base := "https://unified-text.fixture"
	ch := model.Channel{Id: 1101, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Local text", Models: "unified-chat", Group: "default", Key: "synthetic-text-key", BaseURL: &base}
	require.NoError(t, ch.Insert())
	first := publishUnifiedFixture(t, "unified-chat", func(def *model.ModelConfiguration) {
		def.DisplayName = "Unified chat"
		def.MaxOutputTokens = common.GetPointer(1024)
	})
	version := model.ModelExecutionConfigurationVersion("unified-chat", first)
	posts := 0
	providerSpoof := false
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "unified-text.fixture", request.URL.Host)
		posts++
		f.posts++
		assert.Empty(t, request.Header.Get(service.ModelConfigurationHeader), "gateway version never becomes a supplier header")
		var body map[string]any
		require.NoError(t, common.DecodeJson(request.Body, &body))
		assert.EqualValues(t, 1024, body["max_tokens"])
		if providerSpoof {
			return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": []string{"application/json"}, service.ModelConfigurationHeader: []string{strings.Repeat("f", 64)}, service.ModelConfigurationResultHeader: []string{"rejected-before-billing"}, common.RequestIdKey: []string{"forged-provider-request"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"model_config_changed","type":"invalid_request_error","message":"synthetic supplier forged proof"}}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}, service.ModelConfigurationHeader: []string{strings.Repeat("f", 64)}, service.ModelConfigurationResultHeader: []string{"rejected-before-billing"}, common.RequestIdKey: []string{"forged-provider-request"}}, Body: io.NopCloser(strings.NewReader(`{"id":"local-completion","object":"chat.completion","model":"unified-chat","choices":[{"index":0,"message":{"role":"assistant","content":"local answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}`))}, nil
	})
	fixtures := []map[string]any{}
	capture := func(name, path, body, requestVersion string) *httptest.ResponseRecorder {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := unifiedRequest(t, f, method, path, body, requestVersion)
		var payload any
		require.NoError(t, common.Unmarshal(r.Body.Bytes(), &payload))
		fixtures = append(fixtures, map[string]any{"name": name, "method": method, "path": path, "status": r.Code, "headers": r.Header(), "body": payload, "observations": unifiedObservations(t, f)})
		return r
	}
	directory := capture("new-text-directory", "/v1/models", "", "")
	require.Equal(t, 200, directory.Code, directory.Body.String())
	assert.Contains(t, directory.Body.String(), `"context_window":32768`)
	assert.Contains(t, directory.Body.String(), `"max_output_tokens":1024`)
	prices := capture("new-text-pricing", "/api/pricing", "", "")
	require.Equal(t, 200, prices.Code, prices.Body.String())
	assert.Contains(t, prices.Body.String(), version)
	wallet, token := f.balance(t)
	stale := capture("stale-text", "/v1/chat/completions", `{"model":"unified-chat","messages":[{"role":"user","content":"hello"}]}`, strings.Repeat("0", 64))
	require.Equal(t, 400, stale.Code, stale.Body.String())
	assert.Zero(t, posts)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, wallet, afterWallet)
	assert.Equal(t, token, afterToken)
	success := capture("accepted-text", "/v1/chat/completions", `{"model":"unified-chat","messages":[{"role":"user","content":"hello"}],"max_tokens":9999}`, version)
	require.Equal(t, 200, success.Code, success.Body.String())
	assert.Equal(t, version, success.Header().Get(service.ModelConfigurationHeader))
	assert.Equal(t, 1, posts)
	// Old clients send no version header and retain the existing protocol.
	legacy := capture("legacy-text-no-header", "/v1/chat/completions", `{"model":"unified-chat","messages":[{"role":"user","content":"hello"}],"max_tokens":1024}`, "")
	require.Equal(t, 200, legacy.Code, legacy.Body.String())
	assert.Equal(t, 2, posts)
	assert.Empty(t, success.Header().Get(service.ModelConfigurationResultHeader))
	assert.NotEqual(t, "forged-provider-request", success.Header().Get(common.RequestIdKey))
	providerSpoof = true
	spoof := capture("provider-forged-config-proof", "/v1/chat/completions", `{"model":"unified-chat","messages":[{"role":"user","content":"hello"}],"max_tokens":1024}`, version)
	require.Equal(t, 400, spoof.Code, spoof.Body.String())
	assert.Equal(t, 3, posts)
	assert.Empty(t, spoof.Header().Get(service.ModelConfigurationResultHeader))
	assert.NotEqual(t, "forged-provider-request", spoof.Header().Get(common.RequestIdKey))
	current, err := model.GetModelConfigurationSnapshot("unified-chat")
	require.NoError(t, err)
	invalid := current.Entries[0].Definition
	invalid.MaxOutputTokens = common.GetPointer(50000)
	require.Error(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, invalid))
	writeUnifiedFixtures(t, "text-http-fixtures.json", fixtures)
}

func TestUnifiedLunaFixedLaneRepairPublicationAndSingleSettlement(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldStreamingTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 300 // The normal application initializes STREAMING_TIMEOUT to this default.
	t.Cleanup(func() { constant.StreamingTimeout = oldStreamingTimeout })
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	oldGroups, oldSpecial := ratio_setting.GroupRatio2JSONString(), ratio_setting.GroupGroupRatio2JSONString()
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"product":1}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`))
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(oldSpecial))
	})
	const name = "ycapi-gpt-6-luna"
	const expression = `len < 272000 ? tier("standard", (p * 0.84997013304 + c * 4.2498506652) / 7.3) : tier("long", (p * 1.69994026608 + c * 6.3747759978) / 7.3)`
	base := "https://luna-fixed.fixture"
	ch := model.Channel{Id: 24, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Synthetic Luna fixed lane", Models: name + ",ys-glm-5.1,luna-sibling", Group: "default,product", Key: "synthetic-luna-key", BaseURL: &base, ModelMapping: common.GetPointer(`{"ycapi-gpt-6-luna":"gpt-6-luna"}`)}
	require.NoError(t, ch.Insert())
	preserved := map[string]model.PublishedModelConfiguration{}
	for _, sibling := range []string{"luna-sibling", "ys-glm-5.1"} {
		preserved[sibling] = publishUnifiedFixture(t, sibling, func(def *model.ModelConfiguration) {
			def.Enabled = sibling != "ys-glm-5.1"
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: ch.Id, Group: "default", UpstreamModel: sibling, TextProtocol: "openai", Enabled: true}}
		})
	}
	oldCost := model.ModelProfitCostRule{ChannelID: ch.Id, ModelName: name, Kind: "token", EffectiveFrom: time.Now().Unix() - 60, InputCostPerMillionCNY: common.GetPointer(0.06986), OutputCostPerMillionCNY: common.GetPointer(0.3493), Source: "Synthetic prior Luna procurement history"}
	_, err := model.SaveModelProfitCostRules(context.Background(), model.ModelProfitCostRules{SchemaVersion: 1, Rules: []model.ModelProfitCostRule{oldCost}})
	require.NoError(t, err)
	old := publishUnifiedFixture(t, name, func(def *model.ModelConfiguration) {
		def.Enabled = false
		def.ContextWindow, def.MaxOutputTokens = common.GetPointer(1050000), common.GetPointer(128000)
		def.BudgetField = "max_tokens"
		def.Routes = []model.ModelConfigurationRoute{
			{ChannelID: ch.Id, Group: "default", UpstreamModel: "gpt-6-luna", TextProtocol: "ycapi_fixed_lane", Enabled: true},
			{ChannelID: ch.Id, Group: "product", UpstreamModel: "gpt-6-luna", TextProtocol: "ycapi_fixed_lane", Enabled: true},
		}
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("old", (p * 0.21586 + c * 1.0793) / 7.3)`}
		def.CostRules = []model.ModelProfitCostRule{oldCost}
	})
	oldVersion := model.ModelExecutionConfigurationVersion(name, old)
	root := model.User{Username: "luna-configuration-root", AffCode: "lunaroot", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, f.db.Create(&root).Error)
	login, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "synthetic-luna-repair")
	require.NoError(t, err)
	admin := func(method, path string, body any) model.ModelConfigurationSnapshot {
		encoded, err := common.Marshal(body)
		require.NoError(t, err)
		request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer "+login.AccessToken)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var result struct {
			Success bool                             `json:"success"`
			Data    model.ModelConfigurationSnapshot `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		require.True(t, result.Success, response.Body.String())
		return result.Data
	}
	current := admin("GET", "/api/option/model_catalog?model="+name, nil)
	require.Len(t, current.Entries, 1)
	definition := current.Entries[0].Definition
	definition.Enabled = true
	require.Len(t, definition.Routes, 2)
	for i := range definition.Routes {
		require.False(t, definition.Routes[i].Enabled, "a disabled model's dashboard snapshot reflects disabled abilities")
		require.Equal(t, "ycapi_fixed_lane", definition.Routes[i].TextProtocol)
		require.Equal(t, "gpt-6-luna", definition.Routes[i].UpstreamModel)
		definition.Routes[i].Enabled = true
	}
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}
	newCost := oldCost
	newCost.InputCostPerMillionCNY, newCost.OutputCostPerMillionCNY = common.GetPointer(0.7083084442), common.GetPointer(3.541542221)
	newCost.InputThresholdTokens = common.GetPointer(int64(272000))
	newCost.LongInputCostPerMillionCNY, newCost.LongOutputCostPerMillionCNY = common.GetPointer(1.4166168884), common.GetPointer(5.3123133315)
	newCost.LongCacheCostPerMillionCNY = nil
	newCost.Source = "Synthetic OLX standard and long-context procurement evidence"
	definition.CostRules = []model.ModelProfitCostRule{newCost}
	draft := admin("PUT", "/api/option/model_catalog/draft?model="+name, map[string]any{"revision": current.Revision, "base_version": current.Entries[0].BaseVersion, "definition": definition})
	admin("POST", "/api/option/model_catalog/publish", map[string]any{"revision": draft.Revision, "models": []string{name}})
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	require.Equal(t, definition.Routes, published[name].Definition.Routes, "publication retains the explicit fixed-lane adapter in both groups")
	require.Equal(t, expression, published[name].Definition.Pricing["billing_setting.billing_expr"])
	for sibling, before := range preserved {
		require.Equal(t, before, published[sibling], "a Luna-only publication cannot modify its sibling or reenable GLM")
	}
	costs, err := model.GetModelProfitCostRules(context.Background())
	require.NoError(t, err)
	require.Len(t, costs.Rules, 2)
	require.Equal(t, oldCost, costs.Rules[0], "old financial evidence is immutable")
	require.Greater(t, costs.Rules[1].EffectiveFrom, oldCost.EffectiveFrom)
	require.Equal(t, *newCost.InputCostPerMillionCNY, *costs.Rules[1].InputCostPerMillionCNY)
	require.Equal(t, *newCost.OutputCostPerMillionCNY, *costs.Rules[1].OutputCostPerMillionCNY)
	require.Equal(t, newCost.InputThresholdTokens, costs.Rules[1].InputThresholdTokens)
	require.Equal(t, newCost.LongInputCostPerMillionCNY, costs.Rules[1].LongInputCostPerMillionCNY)
	require.Equal(t, newCost.LongOutputCostPerMillionCNY, costs.Rules[1].LongOutputCostPerMillionCNY)
	require.Nil(t, costs.Rules[1].LongCacheCostPerMillionCNY, "an unverified long-context cache price cannot become a verified zero cost")
	version := model.ModelExecutionConfigurationVersion(name, published[name])
	require.NotEqual(t, oldVersion, version)
	posts, promptTokens := 0, 1000
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "luna-fixed.fixture", request.URL.Host, "all provider IO is intercepted")
		require.Equal(t, "POST", request.Method)
		require.Equal(t, "/api/v1/model-runtime/invoke", request.URL.Path)
		posts++
		f.posts++
		var body map[string]any
		require.NoError(t, common.DecodeJson(request.Body, &body))
		require.Equal(t, "gpt-6-luna", body["model_id"])
		require.Equal(t, "gpt-6-luna@OLX:openai-gpt-1", body["lane_id"])
		require.Equal(t, true, body["stream"])
		params, ok := body["params"].(map[string]any)
		require.True(t, ok)
		require.EqualValues(t, 1024, params["max_tokens"])
		require.Contains(t, params, "tools")
		stream := "data: " + `{"id":"synthetic-luna","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"synthetic Luna answer","tool_calls":[{"index":0,"id":"call_luna_read","type":"function","function":{"name":"read","arguments":"{\"file_path\":\"synthetic.txt\"}"}}]},"finish_reason":"tool_calls"}],"billing":{"private":true},"lane":{"id":"private-lane"}}` + "\n\n"
		stream += fmt.Sprintf("data: {\"id\":\"synthetic-luna\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":100,\"total_tokens\":%d,\"cost_rmb\":900}}\n\n", promptTokens, promptTokens+100)
		stream += "data: " + `{"id":"synthetic-luna","object":"chat.completion.chunk","choices":[],"usage":{"cost_rmb":900,"balance_rmb":1},"billing":{"private":true},"lane":{"id":"private-lane"}}` + "\n\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream)), Request: request}, nil
	})
	payload := `{"model":"ycapi-gpt-6-luna","messages":[{"role":"user","content":"one synthetic Luna operation"}],"max_tokens":1024,"stream":true,"stream_options":{"include_usage":true},"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}}]}`
	before := unifiedObservations(t, f)
	var beforeFunding int64
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Count(&beforeFunding).Error)
	stale := unifiedRequest(t, f, "POST", "/v1/chat/completions", payload, oldVersion)
	require.Equal(t, http.StatusBadRequest, stale.Code, stale.Body.String())
	require.Equal(t, "rejected-before-billing", stale.Header().Get(service.ModelConfigurationResultHeader))
	require.Equal(t, before, unifiedObservations(t, f))
	var afterFunding int64
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Count(&afterFunding).Error)
	require.Equal(t, beforeFunding, afterFunding, "stale configuration creates no funding intent")
	for _, tc := range []struct {
		name   string
		prompt int
	}{{"standard", 271999}, {"long", 272000}} {
		t.Run(tc.name, func(t *testing.T) {
			promptTokens = tc.prompt
			wallet, token := f.balance(t)
			beforePosts := posts
			var beforeLogs int64
			require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&beforeLogs).Error)
			response := unifiedRequest(t, f, "POST", "/v1/chat/completions", payload, version)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Equal(t, beforePosts+1, posts, "a fresh operation is sent exactly once")
			require.Contains(t, response.Body.String(), "synthetic Luna answer")
			require.Contains(t, response.Body.String(), "call_luna_read")
			for _, private := range []string{`"billing"`, `"lane"`, "cost_rmb", "balance_rmb", "private-lane"} {
				require.NotContains(t, response.Body.String(), private)
			}
			require.NotContains(t, response.Body.String(), `"usage":{}`, "a finance-only tail cannot overwrite cumulative public usage")
			require.Contains(t, response.Body.String(), fmt.Sprintf(`"prompt_tokens":%d`, tc.prompt))
			var logs []model.Log
			require.NoError(t, f.logDB.Where("request_id = ? AND type = ?", response.Header().Get(common.RequestIdKey), model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, 1)
			require.Equal(t, tc.prompt, logs[0].PromptTokens)
			require.Equal(t, 100, logs[0].CompletionTokens)
			amount, trace, err := billingexpr.RunExpr(expression, billingexpr.TokenParams{P: float64(tc.prompt), Len: float64(tc.prompt), C: 100})
			require.NoError(t, err)
			require.Equal(t, tc.name, trace.MatchedTier)
			expected, clamp := common.QuotaRoundChecked(amount / 1000000 * common.QuotaPerUnit)
			require.Nil(t, clamp)
			require.Equal(t, expected, logs[0].Quota, "settle the tier once, without multiplying supplier charges again")
			afterWallet, afterToken := f.balance(t)
			require.Equal(t, expected, wallet-afterWallet)
			require.Equal(t, expected, token-afterToken)
			var afterLogs int64
			require.NoError(t, f.logDB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&afterLogs).Error)
			require.Equal(t, beforeLogs+1, afterLogs)
		})
	}
}

func TestUnifiedModelConfigurationQuoteVersionAndQueueOldSchema(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldDisplay := operation_setting.GetGeneralSetting().QuotaDisplayType
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeCNY
	t.Cleanup(func() { operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplay })
	policy := publishUnifiedFixture(t, "MiniMax-H3", func(def *model.ModelConfiguration) {
		def.Kind = "video"
		def.ContextWindow = nil
		def.MaxOutputTokens = nil
		def.Parameters = map[string]any{"type": "object", "properties": map[string]any{"seconds": map[string]any{"type": "integer", "enum": []any{float64(5), float64(10)}}}}
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": billing_setting.BillingModeTieredExpr, "billing_setting.billing_expr": `tier("video", u("seconds") * 0.01)`}
	})
	version := model.ModelExecutionConfigurationVersion("MiniMax-H3", policy)
	quote := unifiedRequest(t, f, "POST", "/v1/video/quote", `{"model":"MiniMax-H3","works_count":1,"segments":[{"id":"one","parameters":{"seconds":5,"resolution":"768P"},"reference_counts":{"images":0,"videos":0,"audios":0}}]}`, version)
	require.Equal(t, 200, quote.Code, quote.Body.String())
	assert.Contains(t, quote.Body.String(), `"model_config_version":"`+version+`"`)
	assert.Zero(t, f.posts)
	var payload any
	require.NoError(t, common.Unmarshal(quote.Body.Bytes(), &payload))
	writeUnifiedFixtures(t, "quote-http-fixtures.json", []map[string]any{unifiedHTTPFixture(t, f, "managed-video-quote", quote)})
	// Recreate the released queue schema by removing only the new optional
	// column, retain an old accepted intent, then run the real migration twice.
	require.NoError(t, f.db.Migrator().DropColumn(&model.VideoQueueItem{}, "ModelConfigVersion"))
	old := model.VideoQueueItem{QueueID: "vq_00000000-0000-4000-8000-000000007201", UserID: 791, TokenID: 791, OperationID: "old-schema-intent", BodySHA256: strings.Repeat("0", 64), RequestBody: `{"model":"MiniMax-H3","seconds":5}`, Model: "MiniMax-H3", Count: 1, DurationSeconds: 5, TaskID: model.GenerateTaskID(), State: model.VideoQueueQueued, SubmissionState: "not_submitted"}
	require.NoError(t, f.db.Omit("ModelConfigVersion").Create(&old).Error)
	for range 2 {
		require.NoError(t, f.db.AutoMigrate(&model.VideoQueueItem{}, &model.VideoQueueGuard{}))
	}
	restored, err := model.GetVideoQueueOperation(context.Background(), 791, old.OperationID)
	require.NoError(t, err)
	assert.Equal(t, old.TaskID, restored.TaskID)
	assert.Empty(t, restored.ModelConfigVersion)
	assert.False(t, restored.SendFenced)
}

// Opt-in local browser fixture; no production credentials, data or transport.
func TestUnifiedModelConfigurationPreview(t *testing.T) {
	address := os.Getenv("UNIFIED_CONFIG_PREVIEW_ADDR")
	if address == "" {
		t.Skip("local preview not requested")
	}
	require.True(t, strings.HasPrefix(address, "127.0.0.1:"))
	f := unifiedConfigurationFixture(t)
	oldPhone := common.PhoneLoginEnabled
	common.PhoneLoginEnabled = true
	t.Cleanup(func() { common.PhoneLoginEnabled = oldPhone })
	oldSetup, oldSecure := constant.Setup, common.SessionCookieSecure
	constant.Setup, common.SessionCookieSecure = true, false
	t.Cleanup(func() { constant.Setup, common.SessionCookieSecure = oldSetup, oldSecure })
	require.NoError(t, f.db.AutoMigrate(&model.TwoFA{}, &model.PasskeyCredential{}, &model.AuthFlow{}, &model.PhoneLoginGrant{}, &model.UserOnboardingSurvey{}, &model.OnboardingSurveyConfigVersion{}, &model.OnboardingSurveyConfigState{}))
	require.NoError(t, model.InitializeSurveyConfiguration())
	hash, err := common.HashAccountPassword("LocalPreview-2026!39")
	require.NoError(t, err)
	require.NoError(t, f.db.Create(&model.User{Username: "unified-preview", Password: hash, AffCode: "uprev", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}).Error)
	publishUnifiedFixture(t, "MiniMax-H3", func(def *model.ModelConfiguration) {
		def.Kind = "video"
		def.ContextWindow = nil
		def.MaxOutputTokens = nil
		def.Parameters = map[string]any{"type": "object", "properties": map[string]any{"seconds": map[string]any{"type": "integer", "enum": []any{float64(5), float64(10)}}}}
	})
	if file := os.Getenv("UNIFIED_CONFIG_PREVIEW_PRICING_FILE"); file != "" {
		type publicPriceRow struct {
			ModelName string `json:"model_name"`
			Variants  []struct {
				Key        string `json:"plugin_key"`
				Expression string `json:"billing_expr"`
			} `json:"billing_plugin_variants"`
		}
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		var rows []publicPriceRow
		if common.Unmarshal(data, &rows) != nil {
			var envelope struct {
				Data []publicPriceRow `json:"data"`
			}
			require.NoError(t, common.Unmarshal(data, &envelope))
			rows = envelope.Data
		}
		variants := map[string]any{}
		for _, row := range rows {
			if row.ModelName == "MiniMax-H3" {
				for _, price := range row.Variants {
					variants[price.Key] = price.Expression
				}
			}
		}
		require.NotEmpty(t, variants, "preview must load an explicit tariff, never substitute a zero template")
		publishUnifiedFixture(t, "MiniMax-H3", func(def *model.ModelConfiguration) {
			def.Kind = "video"
			def.ContextWindow, def.MaxOutputTokens, def.Parameters = nil, nil, nil
			def.Pricing = model.PricingValues{"billing_setting.plugin_billing_expr": variants}
			def.Source = "Local preview only: existing tariff copied from a read-only historical public catalog; accounts and task transport are synthetic"
		})
	}
	listener, err := net.Listen("tcp", address)
	require.NoError(t, err)
	server := &http.Server{Handler: f.engine, ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	go server.Serve(listener)
	t.Logf("Local disposable preview listening on %s", address)
	time.Sleep(30 * time.Minute)
}

func TestUnifiedModelConfigurationImageSubmitAndChangedBeforeAdmission(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	_, err = jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	name := "ycapi-doubao-seedream-5-0-pro"
	base := "https://ycapi.fixture"
	ch := model.Channel{Id: 1102, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Local image", Models: name, Group: "default", Key: "synthetic-image-key", BaseURL: &base}
	ch.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, ch.Insert())
	require.NoError(t, model.RefreshMediaConcurrencyPools(context.Background()))
	first := publishUnifiedFixture(t, name, func(def *model.ModelConfiguration) {
		def.Kind = "image"
		def.ContextWindow = nil
		def.MaxOutputTokens = nil
		def.Parameters = map[string]any{"type": "object", "properties": map[string]any{"resolution": map[string]any{"type": "string", "enum": []any{"1k"}}, "n": map[string]any{"type": "integer", "enum": []any{float64(1)}}}}
	})
	version := model.ModelExecutionConfigurationVersion(name, first)
	posts := 0
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "ycapi.fixture", request.URL.Host)
		if request.Method == "POST" {
			posts++
			f.posts++
		}
		var body map[string]any
		if request.Method == "POST" {
			require.NoError(t, common.DecodeJson(request.Body, &body))
		}
		id := body["client_request_id"]
		if request.Method != "POST" {
			parts := strings.Split(request.URL.Path, "/")
			id = parts[len(parts)-1]
		}
		encoded, err := common.Marshal(map[string]any{"task_id": id, "model": "doubao-seedream-5-0-pro", "status": "completed", "is_final": true, "outputs": []any{map[string]any{"url": "https://cdn.example/local-image.png"}}})
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(encoded)))}, nil
	})
	var records []map[string]any
	invalid := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"local invalid spec","resolution":"2k","size":"1:1","n":1}`, version)
	records = append(records, unifiedHTTPFixture(t, f, "invalid-image-parameters", invalid))
	require.Equal(t, 400, invalid.Code, invalid.Body.String())
	assert.Zero(t, posts)
	accepted := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"local image","resolution":"1k","size":"1:1","n":1}`, version)
	records = append(records, unifiedHTTPFixture(t, f, "accepted-image", accepted))
	require.Equal(t, 202, accepted.Code, accepted.Body.String())
	assert.Equal(t, 1, posts)
	var task model.Task
	require.NoError(t, f.db.Order("id DESC").First(&task).Error)
	require.NotEmpty(t, task.PrivateData.MediaAdmissionID)
	require.NotEmpty(t, task.PrivateData.Key)
	require.NotEmpty(t, task.PrivateData.RouteDigest)
	wallet, token := f.balance(t)
	originalEngine := f.engine
	engine := gin.New()
	engine.Use(middleware.RequestId())
	engine.Use(func(c *gin.Context) {
		if c.Request.Method == "POST" {
			require.Nil(t, service.CaptureModelConfiguration(c, name))
			publishUnifiedFixture(t, name, func(def *model.ModelConfiguration) {
				def.DisplayName = "Changed during preparation"
				def.Pricing["ModelPrice"] = float64(0.02)
			})
		}
		c.Next()
	})
	SetRouter(engine, WebAssets{})
	f.engine = engine
	changed := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"configuration changed while preparing","resolution":"1k","size":"1:1","n":1}`, version)
	records = append(records, unifiedHTTPFixture(t, f, "changed-during-image-preparation", changed))
	require.Equal(t, 400, changed.Code, changed.Body.String())
	assert.Contains(t, changed.Body.String(), "model_config_changed")
	assert.Empty(t, changed.Header().Get(service.ModelConfigurationResultHeader), "an allocated task keeps its original full settlement receipt")
	assert.Equal(t, 1, posts)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, wallet, afterWallet)
	assert.Equal(t, token, afterToken)
	currentChannel, err := model.GetChannelById(ch.Id, true)
	require.NoError(t, err)
	require.True(t, model.MediaTaskRouteMatches(&task, currentChannel), "original route identity must survive unified publication")
	for range 2 {
		service.RunTaskPollingOnce(context.Background(), nil)
	}
	require.NoError(t, f.db.First(&task, task.ID).Error)
	require.EqualValues(t, model.TaskStatusSuccess, task.Status)
	f.engine = originalEngine
	stale := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"stale directory","resolution":"1k","size":"1:1","n":1}`, version)
	require.Equal(t, 400, stale.Code, stale.Body.String())
	assert.Equal(t, "rejected-before-billing", stale.Header().Get(service.ModelConfigurationResultHeader))
	assert.Contains(t, stale.Body.String(), `"accepted":false`)
	assert.Equal(t, 1, posts)
	records = append(records, unifiedHTTPFixture(t, f, "stale-image", stale))
	writeUnifiedFixtures(t, "image-http-fixtures.json", records)
}

// relayTerminalProofWriter observes the real pinger's first write. The supplier
// reply waits for that event, rather than racing a sleep against the handler.
type relayTerminalProofWriter struct {
	*httptest.ResponseRecorder
	ping chan struct{}
	once sync.Once
}

func (w *relayTerminalProofWriter) Write(body []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(body)
	if bytes.Contains(body, []byte(": PING")) {
		w.once.Do(func() { close(w.ping) })
	}
	return n, err
}

func TestRelayTerminalSSEFramingAndNoReplayAfterWrite(t *testing.T) {
	for _, tc := range []struct {
		name                                                                               string
		claude, ping, partial, fallback, recoverBeforeOutput, cancelled, nonSSE, hotSwitch bool
		retries, wantPosts                                                                 int
	}{
		{name: "uncommitted_headers_restore_json", wantPosts: 1},
		{name: "committed_ping_openai_no_retry", ping: true, retries: 1, wantPosts: 1},
		{name: "committed_ping_openai_no_fallback", ping: true, fallback: true, wantPosts: 1},
		{name: "committed_claude_partial_no_retry", claude: true, partial: true, retries: 1, wantPosts: 1},
		{name: "cancelled_ping_no_retry_or_terminal_write", ping: true, cancelled: true, retries: 1, wantPosts: 1},
		{name: "committed_non_sse_no_append_or_retry", nonSSE: true, retries: 1, wantPosts: 1},
		{name: "committed_ping_hot_switch_no_second_attempt", ping: true, hotSwitch: true, retries: 1, wantPosts: 1},
		{name: "pre_output_retry_preserved", recoverBeforeOutput: true, retries: 1, wantPosts: 2},
		{name: "pre_output_fallback_preserved", recoverBeforeOutput: true, fallback: true, wantPosts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_H3_SQL_DSN", "")
			t.Setenv("TEST_H3_LOG_SQL_DSN", "")
			f := unifiedConfigurationFixture(t)
			previousStreamingTimeout := constant.StreamingTimeout
			constant.StreamingTimeout = 30
			t.Cleanup(func() { constant.StreamingTimeout = previousStreamingTimeout })
			settings := operation_setting.GetGeneralSetting()
			savedSettings := *settings
			t.Cleanup(func() { *settings = savedSettings })
			settings.PingIntervalEnabled, settings.PingIntervalSeconds = tc.ping, 1
			fallbacks := operation_setting.GetModelFallbackSetting()
			savedFallbacks := *fallbacks
			t.Cleanup(func() { *fallbacks = savedFallbacks })
			fallbacks.ModelFallbackMap = ""
			if tc.fallback {
				fallbacks.ModelFallbackMap = `{"sse-proof":["sse-proof-fallback"]}`
			}
			fallbacks.ModelFallbackMaxCandidates = 1
			common.RetryTimes = tc.retries
			require.NoError(t, model.UpdateModelPricingOptions(map[string]string{
				"ModelPrice": `{"MiniMax-H3":0.01,"sse-proof":0.01,"sse-proof-fallback":0.01}`,
			}))
			base := "https://sse-terminal.fixture"
			channelType := constant.ChannelTypeOpenAI
			path := "/v1/chat/completions"
			if tc.claude {
				channelType, path = constant.ChannelTypeAnthropic, "/v1/messages"
			}
			ch := model.Channel{Id: 1191, Type: channelType, Status: common.ChannelStatusEnabled,
				Name: "Synthetic SSE terminal", Models: "sse-proof,sse-proof-fallback", Group: "default",
				Key: "synthetic-sse-only", BaseURL: &base}
			require.NoError(t, ch.Insert())
			writer := &relayTerminalProofWriter{ResponseRecorder: httptest.NewRecorder(), ping: make(chan struct{})}
			posts := 0
			var cancelRequest context.CancelFunc
			sentModels := []string{}
			service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
				allowedHost := request.URL.Host == "sse-terminal.fixture" || tc.hotSwitch && request.URL.Host == "sse-switched.fixture"
				require.True(t, allowedHost, "all real egress forbidden")
				require.Equal(t, http.MethodPost, request.Method)
				posts++
				var sent map[string]any
				require.NoError(t, common.DecodeJson(request.Body, &sent))
				sentModels = append(sentModels, fmt.Sprint(sent["model"]))
				if tc.ping {
					select {
					case <-writer.ping:
					case <-time.After(5 * time.Second):
						return nil, fmt.Errorf("synthetic pinger write not observed")
					}
				}
				if posts == 1 && tc.hotSwitch {
					require.NoError(t, f.db.Model(&model.Channel{}).Where("id = ?", ch.Id).Updates(map[string]any{"key": "synthetic-switched-key", "base_url": "https://sse-switched.fixture"}).Error)
					model.InitChannelCache()
				}
				if tc.cancelled {
					cancelRequest()
				}
				status := http.StatusServiceUnavailable
				contentType := "application/json"
				body := `{"error":{"type":"invalid_request_error","code":"model_config_changed","message":"synthetic upstream terminal failure"}}`
				if !tc.ping && !tc.partial && !tc.recoverBeforeOutput {
					status = http.StatusBadRequest
				}
				if tc.partial {
					status, contentType = http.StatusOK, "text/event-stream"
					body = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"synthetic-message\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"sse-proof\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"synthetic partial\"}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"synthetic stream terminal failure\"}}\n\n"
				}
				if tc.recoverBeforeOutput && posts == 2 {
					status, contentType = http.StatusOK, "text/event-stream"
					body = "data: {\"id\":\"synthetic-success\",\"object\":\"chat.completion.chunk\",\"model\":\"" + fmt.Sprint(sent["model"]) + "\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"synthetic recovered\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"synthetic-success\",\"object\":\"chat.completion.chunk\",\"model\":\"" + fmt.Sprint(sent["model"]) + "\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}},
					Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})
			body := `{"model":"sse-proof","messages":[{"role":"user","content":"synthetic terminal proof"}],"stream":true,"max_tokens":32}`
			if tc.nonSSE {
				// Keep this a nonstream request: DoRequest intentionally installs
				// SSE headers for stream:true, independently of terminal rendering.
				body = strings.Replace(body, `"stream":true`, `"stream":false`, 1)
			}
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			requestContext, cancel := context.WithCancel(request.Context())
			cancelRequest = cancel
			defer cancel()
			request = request.WithContext(requestContext)
			if tc.nonSSE {
				engine := gin.New()
				engine.Use(middleware.RequestId(), func(c *gin.Context) {
					c.Header("Content-Type", "text/event-streaming")
					_, _ = c.Writer.Write([]byte("synthetic non-SSE prefix"))
					c.Next()
				})
				SetRouter(engine, WebAssets{})
				f.engine = engine
			}
			request.Header.Set("Authorization", "Bearer sk-h3routeradmin")
			request.Header.Set("Content-Type", "application/json")
			f.engine.ServeHTTP(writer, request)
			result := writer.Result()
			responseBody := writer.Body.String()
			assert.Equal(t, tc.wantPosts, posts, "committed output must never cause another supplier POST")
			assert.Empty(t, result.Header.Get(service.ModelConfigurationResultHeader), "upstream error code cannot create host unsent proof")
			assert.NotContains(t, responseBody, `"accepted":false`)
			if tc.cancelled {
				assert.Equal(t, ": PING\n\n", responseBody, "canceled client gets no terminal error write")
			} else if tc.nonSSE {
				assert.Equal(t, "synthetic non-SSE prefix", responseBody)
				assert.Equal(t, "text/event-streaming", result.Header.Get("Content-Type"))
			} else if tc.recoverBeforeOutput {
				assert.Equal(t, http.StatusOK, result.StatusCode)
				assert.Contains(t, responseBody, "synthetic recovered")
				assert.Contains(t, responseBody, "data: [DONE]")
				if tc.fallback {
					assert.Equal(t, []string{"sse-proof", "sse-proof-fallback"}, sentModels)
				}
			} else if tc.ping || tc.partial {
				assert.Equal(t, http.StatusOK, result.StatusCode, "already committed status remains unchanged")
				assert.Contains(t, result.Header.Get("Content-Type"), "text/event-stream")
				assert.NotContains(t, responseBody, "[DONE]")
				assert.NotContains(t, responseBody, "event: message_stop")
				lastData := responseBody[strings.LastIndex(responseBody, "data: ")+len("data: "):]
				var terminal map[string]any
				if assert.NoError(t, common.Unmarshal([]byte(strings.TrimSpace(lastData)), &terminal)) {
					assert.Contains(t, terminal, "error")
					for _, field := range []string{"choices", "output", "accepted", "charged", "reserved"} {
						assert.NotContains(t, terminal, field)
					}
				}
				assert.NotContains(t, responseBody, "\n\n{", "terminal JSON must be inside one SSE data frame")
				if tc.claude {
					assert.Equal(t, 1, strings.Count(responseBody, "synthetic partial"))
					assert.Equal(t, 1, strings.Count(responseBody, "event: error\n"))
					assert.Contains(t, responseBody, `data: {"error":`)
				} else {
					assert.Contains(t, responseBody, ": PING\n\n")
					assert.Equal(t, 1, strings.Count(responseBody, `data: {"error":`))
				}
			} else {
				assert.Equal(t, http.StatusBadRequest, result.StatusCode)
				assert.Contains(t, result.Header.Get("Content-Type"), "application/json")
				assert.NotContains(t, result.Header.Get("Content-Type"), "text/event-stream")
				assert.Empty(t, result.Header.Get("Transfer-Encoding"))
				assert.Empty(t, result.Header.Get("Connection"))
				var rejection map[string]any
				require.NoError(t, common.Unmarshal(writer.Body.Bytes(), &rejection))
				assert.Equal(t, "model_config_changed", rejection["error"].(map[string]any)["code"])
			}
			if directory := os.Getenv("TEST_RELAY_TERMINAL_FIXTURE_DIR"); directory != "" {
				require.NoError(t, os.MkdirAll(directory, 0700))
				encoded, err := common.Marshal(map[string]any{"classification": "SYNTHETIC_ACTUAL_ROUTER_NOT_PRODUCTION",
					"case": tc.name, "path": path, "status": result.StatusCode, "headers": result.Header,
					"body": responseBody, "provider_posts": posts, "provider_models": sentModels})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(directory, tc.name+".json"), encoded, 0600))
			}
		})
	}
}

func TestRelayTerminalStaleStreamRemainsBeforeBilling(t *testing.T) {
	t.Setenv("TEST_H3_SQL_DSN", "")
	t.Setenv("TEST_H3_LOG_SQL_DSN", "")
	f := unifiedConfigurationFixture(t)
	base := "https://sse-stale.fixture"
	ch := model.Channel{Id: 1192, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled,
		Name: "Synthetic stale stream", Models: "sse-stale", Group: "default", Key: "synthetic-only", BaseURL: &base}
	require.NoError(t, ch.Insert())
	publishUnifiedFixture(t, "sse-stale", func(def *model.ModelConfiguration) { def.Kind = "text" })
	posts := 0
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(*http.Request) (*http.Response, error) {
		posts++
		return nil, fmt.Errorf("generation is forbidden for stale prebilling rejection")
	})
	wallet, token := f.balance(t)
	response := unifiedRequest(t, f, http.MethodPost, "/v1/chat/completions", `{"model":"sse-stale","messages":[{"role":"user","content":"synthetic stale proof"}],"stream":true}`, strings.Repeat("0", 64))
	assert.Equal(t, http.StatusBadRequest, response.Code)
	assert.Contains(t, response.Header().Get("Content-Type"), "application/json")
	assert.Equal(t, "rejected-before-billing", response.Header().Get(service.ModelConfigurationResultHeader))
	assert.Empty(t, response.Header().Get("X-New-Api-Task-Id"))
	assert.Zero(t, posts)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, wallet, afterWallet)
	assert.Equal(t, token, afterToken)
}

func TestRelayTerminalConvertedResponsesFailurePreservesUsage(t *testing.T) {
	t.Setenv("TEST_H3_SQL_DSN", "")
	t.Setenv("TEST_H3_LOG_SQL_DSN", "")
	f := unifiedConfigurationFixture(t)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	settings := operation_setting.GetGeneralSetting()
	oldPing := settings.PingIntervalEnabled
	settings.PingIntervalEnabled = false
	t.Cleanup(func() { settings.PingIntervalEnabled = oldPing })
	global := model_setting.GetGlobalSettings()
	oldPolicy := global.ChatCompletionsToResponsesPolicy
	global.ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{Enabled: true, ChannelIDs: []int{1193}, ModelPatterns: []string{"^responses-proof$"}}
	t.Cleanup(func() { global.ChatCompletionsToResponsesPolicy = oldPolicy })
	require.NoError(t, model.UpdateModelPricingOptions(map[string]string{"ModelPrice": `{"MiniMax-H3":0.01,"responses-proof":0.01}`}))
	base := "https://responses-terminal.fixture"
	ch := model.Channel{Id: 1193, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Synthetic converted stream", Models: "responses-proof", Group: "default", Key: "synthetic-only", BaseURL: &base}
	require.NoError(t, ch.Insert())
	posts := 0
	service.GetHttpClient().Transport = imageUploadRoundTripper(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "responses-terminal.fixture", request.URL.Host, "all real egress forbidden")
		require.Equal(t, "/v1/responses", request.URL.Path, "ordinary Chat actually uses Responses conversion policy")
		posts++
		body := strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"synthetic-response","model":"responses-proof","created_at":1710000000}}`,
			`data: {"type":"response.output_text.delta","delta":"synthetic delivered"}`,
			`data: {"type":"response.failed","response":{"id":"synthetic-response","model":"responses-proof","status":"failed","error":{"type":"server_error","code":"synthetic_failure","message":"synthetic conversion failure"},"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
			"",
		}, "\n\n")
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	wallet, token := f.balance(t)
	response := unifiedRequest(t, f, http.MethodPost, "/v1/chat/completions", `{"model":"responses-proof","messages":[{"role":"user","content":"synthetic converted partial"}],"stream":true,"max_tokens":32}`, "")
	wire := response.Result()
	text := response.Body.String()
	assert.Equal(t, 1, posts)
	assert.Contains(t, text, "synthetic delivered")
	assert.NotContains(t, text, "\n\n{", "converted failure must not append bare JSON")
	assert.Equal(t, 1, strings.Count(text, `data: {"error":`))
	assert.NotContains(t, text, "[DONE]")
	assert.NotContains(t, text, `"accepted":false`)
	assert.Empty(t, wire.Header.Get(service.ModelConfigurationResultHeader))
	var consumes []model.Log
	require.NoError(t, f.logDB.Where("type = ? AND model_name = ?", model.LogTypeConsume, "responses-proof").Find(&consumes).Error)
	require.Len(t, consumes, 1, "delivered-output accounting still settles exactly once")
	assert.Greater(t, consumes[0].Quota, 0)
	assert.Equal(t, 2, consumes[0].PromptTokens)
	assert.Equal(t, 3, consumes[0].CompletionTokens)
	afterWallet, afterToken := f.balance(t)
	assert.Equal(t, consumes[0].Quota, wallet-afterWallet)
	assert.Equal(t, consumes[0].Quota, token-afterToken)
	if directory := os.Getenv("TEST_RELAY_TERMINAL_FIXTURE_DIR"); directory != "" {
		require.NoError(t, os.MkdirAll(directory, 0700))
		raw, err := common.Marshal(map[string]any{"classification": "SYNTHETIC_ACTUAL_ROUTER_NOT_PRODUCTION", "case": "chat_via_responses_delivered_failure", "path": "/v1/chat/completions", "status": wire.StatusCode, "headers": wire.Header, "body": text, "provider_posts": posts, "consume_count": len(consumes), "quota": consumes[0].Quota, "prompt_tokens": consumes[0].PromptTokens, "completion_tokens": consumes[0].CompletionTokens, "wallet_delta": wallet - afterWallet, "token_delta": token - afterToken})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(directory, "chat_via_responses_delivered_failure.json"), raw, 0600))
	}
}

// One fresh synthetic database exercises normal administration, the actual
// DeepSeek adapters, one funding identity per request, and public projections.
func TestUnifiedReviewedOfficialFlashCostGuard(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	if common.MainDatabaseType() == common.DatabaseTypeSQLite {
		var actualSQLiteVersion string
		require.NoError(t, f.db.Raw("SELECT sqlite_version()").Scan(&actualSQLiteVersion).Error)
		t.Logf("Flash prefund actual Go SQLite %s", actualSQLiteVersion)
	}
	oldTrust := operation_setting.GetQuotaSetting().TrustQuotaUSD
	operation_setting.GetQuotaSetting().TrustQuotaUSD = 0
	t.Cleanup(func() { operation_setting.GetQuotaSetting().TrustQuotaUSD = oldTrust })
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	oldGroups, oldSpecial := ratio_setting.GroupRatio2JSONString(), ratio_setting.GroupGroupRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"product":1,"yunshu-managed":0,"Boss":1}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`))
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(oldSpecial))
	})
	base := "https://api.deepseek.com"
	ch := model.Channel{Id: 12, Type: constant.ChannelTypeDeepSeek, Status: common.ChannelStatusEnabled, Name: "Synthetic official Flash", Models: "yunshu-flash", Group: "default,product,yunshu-managed", Key: "synthetic-reviewed-flash-key", BaseURL: &base, ModelMapping: common.GetPointer(`{"yunshu-flash":"deepseek-flash"}`)}
	require.NoError(t, ch.Insert())
	now := time.Now().Unix()
	policy := billingexpr.TextCostPolicy{SchemaVersion: 1, Policy: "reviewed_official_flash", ChannelID: 12, ChannelConfigSHA256: model.CapacityChannelConfigHash(&ch), EvidenceSHA256: strings.Repeat("b", 64), EffectiveFrom: now - 3600, EffectiveUntil: now + 86400, InputCNYPerMillion: "1", CacheCNYPerMillion: "0.02", OutputCNYPerMillion: "4", PeakMultiplier: "2", CalendarSHA256: billingexpr.TextCostCalendarSHA256(), CNYPerUSD: "7.3", QuotaPerUSD: "500000", RetailExpressionSHA: billingexpr.ExprHashString(billingexpr.ReviewedFlashRetailExpression), RoundingPolicy: "expression_only_strict_margin"}
	record := publishUnifiedFixture(t, "yunshu-flash", func(def *model.ModelConfiguration) {
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": billingexpr.ReviewedFlashRetailExpression}
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 12, Group: "default", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true}, {ChannelID: 12, Group: "product", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true}, {ChannelID: 12, Group: "yunshu-managed", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true}}
		def.TextCostPolicy = &policy
	})
	activeChannel, err := model.GetChannelById(12, true)
	require.NoError(t, err)
	require.Equal(t, policy.ChannelConfigSHA256, model.CapacityChannelConfigHash(activeChannel), "normal publication must retain reviewed channel identity")
	version := model.ModelExecutionConfigurationVersion("yunshu-flash", record)
	snapshot, err := model.GetModelConfigurationSnapshot("yunshu-flash")
	require.NoError(t, err)
	draft := snapshot.Entries[0].Definition
	draft.DisplayName = "Flash renamed by an old dashboard"
	draft.TextCostPolicy = nil
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, draft))
	snapshot, err = model.GetModelConfigurationSnapshot("yunshu-flash")
	require.NoError(t, err)
	require.NotNil(t, snapshot.Entries[0].Draft.Definition.TextCostPolicy)
	for _, path := range []string{"/api/pricing", "/v1/models", "/v1/media-v2/models"} {
		public := unifiedRequest(t, f, "GET", path, "", "")
		require.Equal(t, 200, public.Code, public.Body.String())
		for _, private := range []string{"text_cost_policy", "channel_config_sha256", "evidence_sha256", "reviewed_text_cost", policy.ChannelConfigSHA256} {
			require.NotContains(t, public.Body.String(), private)
		}
	}
	posts, secondHop := 0, 0
	mode := "normal"
	var expectedFunds int64
	// Official DeepSeek requests select HTTP/1 even in auto mode. Intercept
	// the exact client the relay uses, and fail closed on the default client.
	shared := service.GetHttpClient()
	h1Client, err := service.GetHttpClientWithProxySettings("", kitdto.ChannelSettings{HTTPProtocol: kitdto.HTTPProtocolHTTP1, HTTP2ConnectionShards: 1})
	require.NoError(t, err)
	previousRedirect := h1Client.CheckRedirect
	sharedTransport, h1Transport := shared.Transport, h1Client.Transport
	t.Cleanup(func() {
		shared.Transport, h1Client.Transport = sharedTransport, h1Transport
	})
	shared.Transport = imageUploadRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected default transport for official Flash")
		return nil, fmt.Errorf("synthetic egress denied")
	})
	h1Client.Transport = imageUploadRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.deepseek.com" {
			secondHop++
			return nil, fmt.Errorf("synthetic egress denied")
		}
		posts++
		f.posts++
		var admittedFunds int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&admittedFunds).Error)
		require.Equal(t, expectedFunds, admittedFunds, "the first provider IO sees exactly one original admitted funding identity")
		require.Equal(t, "Bearer synthetic-reviewed-flash-key", req.Header.Get("Authorization"))
		require.NotNil(t, req.GetBody, "actual adapter retains replay-safe body metadata")
		var payload map[string]any
		require.NoError(t, common.DecodeJson(req.Body, &payload))
		require.Equal(t, "deepseek-flash", payload["model"])
		body := `{"id":"synthetic-flash","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":10}}`
		if req.URL.Path == "/anthropic/v1/messages" {
			body = `{"id":"synthetic-cc","type":"message","role":"assistant","model":"deepseek-flash","content":[{"type":"text","text":"synthetic CC answer"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2,"cache_read_input_tokens":90,"cache_creation_input_tokens":0}}`
		} else if req.URL.Path == "/responses" {
			body = `{"id":"synthetic-response","object":"response","model":"deepseek-flash","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic Responses answer"}]}],"usage":{"input_tokens":100,"output_tokens":2,"total_tokens":102,"input_tokens_details":{"cached_tokens":90},"output_tokens_details":{"reasoning_tokens":1}}}`
		} else if req.URL.Path == "/beta/completions" {
			body = `{"id":"synthetic-fim","object":"text_completion","model":"deepseek-flash","choices":[{"index":0,"text":"synthetic suffix","finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":10}}`
		} else {
			require.Equal(t, "/v1/chat/completions", req.URL.Path)
		}
		if mode == "missing" {
			body = `{"id":"missing-usage","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic estimate"},"finish_reason":"stop"}]}`
		}
		if mode == "retryable" {
			return &http.Response{StatusCode: 503, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"synthetic_unavailable","message":"synthetic first attempt"}}`))}, nil
		}
		if mode == "redirect" {
			return &http.Response{StatusCode: 307, Header: http.Header{"Location": []string{"https://not-reviewed.invalid/next"}}, Body: io.NopCloser(strings.NewReader("redirect"))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	wallet, token := f.balance(t)
	for _, tc := range []struct {
		name, path, body string
		status           string
	}{
		{"ordinary", "/v1/chat/completions", `{"model":"yunshu-flash","messages":[{"role":"user","content":"synthetic ordinary"}],"max_tokens":100}`, "REVIEWED_USAGE_COST_BOUND"},
		{"nativeCC", "/v1/messages", `{"model":"yunshu-flash","messages":[{"role":"user","content":[{"type":"text","text":"synthetic CC"},{"type":"tool_result","tool_use_id":"synthetic-call","content":"result"}]}],"max_tokens":100}`, "REVIEWED_USAGE_COST_BOUND"},
		{"responses", "/v1/responses", `{"model":"yunshu-flash","input":[{"role":"user","content":[{"type":"input_text","text":"synthetic Responses"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}],"max_output_tokens":100}`, "REVIEWED_USAGE_COST_BOUND"},
		{"fim", "/v1/completions", `{"model":"yunshu-flash","prompt":"synthetic prefix","suffix":"synthetic suffix","max_tokens":100}`, "REVIEWED_USAGE_COST_BOUND"},
		{"missing", "/v1/chat/completions", `{"model":"yunshu-flash","messages":[{"role":"user","content":"synthetic missing usage"}],"max_tokens":100}`, "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode = tc.name
			before := posts
			require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&expectedFunds).Error)
			expectedFunds++
			r := unifiedRequest(t, f, "POST", tc.path, tc.body, version)
			require.Equal(t, 200, r.Code, r.Body.String())
			require.Equal(t, before+1, posts)
			require.Empty(t, r.Header().Get(service.ModelConfigurationResultHeader))
			id := r.Header().Get(common.RequestIdKey)
			require.NotEmpty(t, id)
			var requests []model.WalletFundingRequest
			require.NoError(t, f.db.Where("request_id = ?", id).Find(&requests).Error)
			require.Len(t, requests, 1)
			var events []model.WalletFundingEvent
			require.NoError(t, f.db.Where("funding_request_id = ?", requests[0].ID).Find(&events).Error)
			net := int64(0)
			for _, event := range events {
				net += event.DeltaQuota
			}
			require.Equal(t, requests[0].Quota, net)
			var logs []model.Log
			require.NoError(t, f.logDB.Where("request_id = ? AND type = ?", id, model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, 1)
			require.EqualValues(t, requests[0].Quota, logs[0].Quota)
			require.Contains(t, logs[0].Other, `"status":"`+tc.status+`"`)
			if tc.status != "UNKNOWN" {
				require.Contains(t, logs[0].Other, `"actual_supplier_invoice":false`)
			}
			userLogs, _, err := model.GetUserLogs(791, model.LogFilter{}, 0, 100)
			require.NoError(t, err)
			for _, log := range userLogs {
				require.NotContains(t, log.Other, "reviewed_text_cost")
				require.NotContains(t, log.Other, "channel_config_sha256")
			}
		})
	}
	afterWallet, afterToken := f.balance(t)
	require.Less(t, afterWallet, wallet)
	require.Equal(t, wallet-afterWallet, token-afterToken)
	mode = "redirect"
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&expectedFunds).Error)
	expectedFunds++
	before := posts
	redirect := unifiedRequest(t, f, "POST", "/v1/chat/completions", `{"model":"yunshu-flash","messages":[{"role":"user","content":"synthetic redirect"}]}`, version)
	require.Equal(t, 400, redirect.Code, redirect.Body.String())
	require.Contains(t, redirect.Body.String(), `"code":"model_price_error"`)
	require.Equal(t, before+1, posts)
	require.Zero(t, secondHop)
	require.Empty(t, redirect.Header().Get(service.ModelConfigurationResultHeader))
	require.NotContains(t, redirect.Body.String(), `"accepted":false`)
	require.Equal(t, fmt.Sprintf("%p", previousRedirect), fmt.Sprintf("%p", h1Client.CheckRedirect), "per-request redirect callback never mutates the cached HTTP/1 client")

	// Fresh invalid cost/domain requests may not even create a funding journal,
	// unlike the earlier before-provider-only qualification.
	t.Run("invalid-before-funding", func(t *testing.T) {
		for _, invalid := range []string{"fx", "effective-group", "provider-web"} {
			t.Run(invalid, func(t *testing.T) {
				beforeWallet, beforeToken := f.balance(t)
				var beforeRequests, beforeEvents int64
				require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&beforeRequests).Error)
				require.NoError(t, f.db.Model(&model.WalletFundingEvent{}).Where("user_id = ?", 791).Count(&beforeEvents).Error)
				oldPosts := posts
				path := "/v1/chat/completions"
				body := `{"model":"yunshu-flash","messages":[{"role":"user","content":"new invalid synthetic operation"}]}`
				switch invalid {
				case "fx":
					operation_setting.USDExchangeRate = 7.4
					defer func() { operation_setting.USDExchangeRate = 7.3 }()
				case "effective-group":
					require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{"default":{"default":0.5}}`))
					defer func() { require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`)) }()
				case "provider-web":
					path = "/v1/responses"
					body = `{"model":"yunshu-flash","input":"unreviewed supplier tool domain","tools":[{"type":"web_search"}]}`
				}
				rejected := unifiedRequest(t, f, "POST", path, body, "")
				require.Equal(t, 400, rejected.Code, rejected.Body.String())
				require.Contains(t, rejected.Body.String(), `"code":"model_price_error"`)
				require.Equal(t, oldPosts, posts)
				var afterRequests, afterEvents int64
				require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&afterRequests).Error)
				require.NoError(t, f.db.Model(&model.WalletFundingEvent{}).Where("user_id = ?", 791).Count(&afterEvents).Error)
				require.Equal(t, beforeRequests, afterRequests)
				require.Equal(t, beforeEvents, afterEvents)
				afterWallet, afterToken := f.balance(t)
				require.Equal(t, beforeWallet, afterWallet)
				require.Equal(t, beforeToken, afterToken)
				require.Empty(t, rejected.Header().Get(service.ModelConfigurationResultHeader))
				require.NotContains(t, rejected.Body.String(), `"accepted":false`)
			})
		}
	})
	t.Run("first-attempt-only", func(t *testing.T) {
		mode = "retryable"
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&expectedFunds).Error)
		expectedFunds++
		beforeWallet, beforeToken := f.balance(t)
		beforePosts := posts
		rejected := unifiedRequest(t, f, "POST", "/v1/chat/completions", `{"model":"yunshu-flash","messages":[{"role":"user","content":"new single synthetic provider attempt"}]}`, version)
		require.Equal(t, 400, rejected.Code, rejected.Body.String())
		require.Contains(t, rejected.Body.String(), `"code":"model_price_error"`)
		require.Equal(t, beforePosts+1, posts, "normal retry budget cannot dispatch a second supplier request")
		var funds []model.WalletFundingRequest
		require.NoError(t, f.db.Where("request_id = ?", rejected.Header().Get(common.RequestIdKey)).Find(&funds).Error)
		require.Len(t, funds, 1)
		require.Zero(t, funds[0].Quota)
		var events []model.WalletFundingEvent
		require.NoError(t, f.db.Where("funding_request_id = ?", funds[0].ID).Find(&events).Error)
		net := int64(0)
		for _, event := range events {
			net += event.DeltaQuota
		}
		require.Zero(t, net)
		afterWallet, afterToken := f.balance(t)
		require.Equal(t, beforeWallet, afterWallet)
		require.Equal(t, beforeToken, afterToken)
	})
	// Exercise the actual pre-IO cost guard on the captured normal configuration;
	// these are not attempts and do not create a second funding identity.
	t.Run("selected-route-bindings", func(t *testing.T) {
		for _, change := range []string{"none", "key", "base", "group", "fx", "qpu", "nil-old", "managed", "nil-fallback", "already-attempted", "expired-at-send"} {
			t.Run(change, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
				require.Nil(t, service.CaptureModelConfiguration(c, "yunshu-flash"))
				info := &relaycommon.RelayInfo{OriginModelName: "yunshu-flash", UsingGroup: "default", UserGroup: "default", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 12, ChannelType: constant.ChannelTypeDeepSeek, ApiKey: ch.Key, UpstreamModelName: "deepseek-flash"}, PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}, TieredBillingSnapshot: &billingexpr.BillingSnapshot{BillingTime: now, ExprString: billingexpr.ReviewedFlashRetailExpression, ExprHash: policy.RetailExpressionSHA, GroupRatio: 1, QuotaPerUnit: 500000}}
				service.BindCapturedTextRoutes(c, info)
				req, _ := http.NewRequest("POST", "https://api.deepseek.com/v1/chat/completions", strings.NewReader(`{"model":"deepseek-flash","messages":[{"role":"user","content":"synthetic"}]}`))
				req.Header.Set("Authorization", "Bearer "+ch.Key)
				switch change {
				case "key":
					info.ApiKey = "different-synthetic-key"
					req.Header.Set("Authorization", "Bearer "+info.ApiKey)
				case "base":
					req.URL.Host = "different.invalid"
				case "group":
					info.PriceData.GroupRatioInfo.GroupRatio = .5
				case "fx":
					operation_setting.USDExchangeRate = 7.4
					defer func() { operation_setting.USDExchangeRate = 7.3 }()
				case "qpu":
					common.QuotaPerUnit = 500001
					defer func() { common.QuotaPerUnit = 500000 }()
				case "nil-old":
					info.TextCostPolicy = nil
				case "nil-fallback":
					require.True(t, service.DeferReviewedTextCostFunding(info))
					info.TextCostPolicy = nil
				case "already-attempted":
					require.True(t, service.DeferReviewedTextCostFunding(info))
					info.TextCostProviderAttempted = true
				case "expired-at-send":
					expired := *info.TextCostPolicy
					expired.EffectiveFrom = time.Now().Unix() - 3600
					expired.EffectiveUntil = time.Now().Unix() - 1
					info.TextCostPolicy = &expired
					info.TieredBillingSnapshot.BillingTime = expired.EffectiveUntil - 120
				case "managed":
					info.UsingGroup = "yunshu-managed"
					info.PriceData.GroupRatioInfo.GroupRatio = 0
				}
				err := service.PrepareReviewedTextCostOutbound(c, req, info)
				if change == "none" {
					require.NoError(t, err)
					require.NotNil(t, info.TextCostSnapshot)
				} else if change == "nil-old" || change == "managed" {
					require.NoError(t, err)
					require.Nil(t, info.TextCostSnapshot)
				} else {
					require.Error(t, err)
					apiErr := kittypes.NewError(err, kittypes.ErrorCodeDoRequestFailed)
					require.Equal(t, 400, apiErr.StatusCode)
					require.True(t, kittypes.IsSkipRetryError(apiErr))
					require.Equal(t, kittypes.ErrorCodeModelPriceError, apiErr.GetErrorCode())
				}
			})
		}
	})
	t.Run("published-official-alias-Boss-group", func(t *testing.T) {
		bossChannel := model.Channel{Id: 50, Type: constant.ChannelTypeDeepSeek, Status: common.ChannelStatusEnabled, Name: "Synthetic Boss official", Models: "boss-synthetic-flash", Group: "Boss", Key: "synthetic-boss-official-key", BaseURL: &base, ModelMapping: common.GetPointer(`{"boss-synthetic-flash":"deepseek-flash"}`)}
		require.NoError(t, bossChannel.Insert())
		aliasPolicy := policy
		aliasPolicy.ChannelID = 50
		aliasPolicy.ChannelConfigSHA256 = model.CapacityChannelConfigHash(&bossChannel)
		publishUnifiedFixture(t, "boss-synthetic-flash", func(def *model.ModelConfiguration) {
			def.Kind = "text"
			def.Enabled = true
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: 50, Group: "Boss", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true}}
			def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": billingexpr.ReviewedFlashRetailExpression}
			def.TextCostPolicy = &aliasPolicy
		})
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		require.Nil(t, service.CaptureModelConfiguration(ctx, "boss-synthetic-flash"))
		info := &relaycommon.RelayInfo{OriginModelName: "boss-synthetic-flash", UsingGroup: "Boss", UserGroup: "Boss", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 50, ChannelType: constant.ChannelTypeDeepSeek, ApiKey: bossChannel.Key, UpstreamModelName: "deepseek-flash"}, PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}, TieredBillingSnapshot: &billingexpr.BillingSnapshot{BillingTime: now, ExprString: billingexpr.ReviewedFlashRetailExpression, ExprHash: aliasPolicy.RetailExpressionSHA, GroupRatio: 1, QuotaPerUnit: 500000}}
		service.BindCapturedTextRoutes(ctx, info)
		req, _ := http.NewRequest("POST", "https://api.deepseek.com/v1/chat/completions", strings.NewReader(`{"model":"deepseek-flash","messages":[{"role":"user","content":"synthetic Boss"}]}`))
		req.Header.Set("Authorization", "Bearer "+bossChannel.Key)
		require.NoError(t, service.PrepareReviewedTextCostOutbound(ctx, req, info))
		require.NotNil(t, info.TextCostSnapshot)
		info.PriceData.GroupRatioInfo.GroupRatio = .5
		require.Error(t, service.PrepareReviewedTextCostOutbound(ctx, req, info), "discounted aliases must not borrow the ratio1 proof")
		require.Nil(t, info.Billing)
	})

	require.Zero(t, secondHop)
}

func TestOfficialFlashHTTP1SettingRebindPreservesPublishedContract(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	oldGroups, oldSpecial := ratio_setting.GroupRatio2JSONString(), ratio_setting.GroupGroupRatio2JSONString()
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"product":1,"yunshu-managed":0}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`))
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(oldSpecial))
	})
	base := "https://api.deepseek.com"
	channel := model.Channel{Id: 12, Type: constant.ChannelTypeDeepSeek, Status: common.ChannelStatusEnabled,
		Name: "Synthetic Flash transport rebind", Models: "yunshu-flash", Group: "default,product,yunshu-managed",
		Key: "synthetic-transport-flash-key", BaseURL: &base, ModelMapping: common.GetPointer(`{"yunshu-flash":"deepseek-flash"}`),
		Setting: common.GetPointer(`{"http_protocol":"auto","http2_connection_shards":1,"future_extension":{"preserve":true}}`),
		Weight:  common.GetPointer(uint(5)), Priority: common.GetPointer(int64(7))}
	require.NoError(t, channel.Insert())
	for _, id := range []int{48, 52} {
		other := model.Channel{Id: id, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled,
			Name: "Synthetic protected other channel", Models: "yunshu-flash", Group: channel.Group, Key: "synthetic-unused-other-key"}
		require.NoError(t, other.Insert())
		require.NoError(t, f.db.Model(&model.Ability{}).Where("channel_id = ?", id).Update("enabled", false).Error)
	}
	now := time.Now().Unix()
	policy := billingexpr.TextCostPolicy{SchemaVersion: 1, Policy: "reviewed_official_flash", ChannelID: 12,
		ChannelConfigSHA256: model.CapacityChannelConfigHash(&channel), EvidenceSHA256: strings.Repeat("c", 64),
		EffectiveFrom: now - 3600, EffectiveUntil: now + 86400, InputCNYPerMillion: "1", CacheCNYPerMillion: "0.02",
		OutputCNYPerMillion: "4", PeakMultiplier: "2", CalendarSHA256: billingexpr.TextCostCalendarSHA256(),
		CNYPerUSD: "7.3", QuotaPerUSD: "500000", RetailExpressionSHA: billingexpr.ExprHashString(billingexpr.ReviewedFlashRetailExpression),
		RoundingPolicy: "expression_only_strict_margin"}
	first := publishUnifiedFixture(t, "yunshu-flash", func(def *model.ModelConfiguration) {
		def.Kind, def.Enabled = "text", true
		def.ContextWindow, def.MaxOutputTokens, def.DefaultOutputTokens = common.GetPointer(1048576), common.GetPointer(393216), common.GetPointer(8192)
		def.BudgetField = "max_tokens"
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": billingexpr.ReviewedFlashRetailExpression}
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: 12, Group: "default", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true},
			{ChannelID: 12, Group: "product", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true},
			{ChannelID: 12, Group: "yunshu-managed", UpstreamModel: "deepseek-flash", TextProtocol: "openai", Enabled: true}}
		def.TextCostPolicy = &policy
		def.CostRules = []model.ModelProfitCostRule{{ChannelID: 12, ModelName: "yunshu-flash", Kind: "token", EffectiveFrom: now - 60,
			InputCostPerMillionCNY: common.GetPointer(1.0), CacheCostPerMillionCNY: common.GetPointer(0.02), OutputCostPerMillionCNY: common.GetPointer(4.0),
			DeepSeekPeakMultiplier: common.GetPointer(2.0), Source: "Synthetic immutable accounting evidence"}}
	})
	versionBefore := model.ModelExecutionConfigurationVersion("yunshu-flash", first)
	posts := map[string]int{"auto": 0, "http1": 0}
	provider := func(pool string) imageUploadRoundTripper {
		return func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "https://api.deepseek.com/v1/chat/completions", r.URL.String(), "only the intercepted synthetic official URL is allowed")
			posts[pool]++
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Request: r,
				Body: io.NopCloser(strings.NewReader(`{"id":"synthetic-transport-rebind","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"local answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":10}}`))}, nil
		}
	}
	shared := service.GetHttpClient()
	oldSharedTransport := shared.Transport
	shared.Transport = provider("auto")
	h1Client, err := service.GetHttpClientWithProxySettings("", kitdto.ChannelSettings{HTTPProtocol: kitdto.HTTPProtocolHTTP1, HTTP2ConnectionShards: 1})
	require.NoError(t, err)
	h1Transport, ok := h1Client.Transport.(*http.Transport)
	require.True(t, ok)
	require.False(t, h1Transport.ForceAttemptHTTP2)
	require.NotNil(t, h1Transport.TLSNextProto)
	require.Empty(t, h1Transport.TLSNextProto)
	h1Client.Transport = provider("http1")
	t.Cleanup(func() {
		shared.Transport = oldSharedTransport
		h1Client.Transport = h1Transport
		service.ResetProxyClientCache()
	})
	body := `{"model":"yunshu-flash","messages":[{"role":"user","content":"one independent local transport check"}],"max_tokens":100}`
	baseline := unifiedRequest(t, f, "POST", "/v1/chat/completions", body, versionBefore)
	require.Equal(t, 200, baseline.Code, baseline.Body.String())
	require.Equal(t, map[string]int{"auto": 0, "http1": 1}, posts)
	retainedTask := model.Task{TaskID: "synthetic-retained-transport-task", UserId: 791, ChannelId: 48, Status: model.TaskStatusSuccess, Quota: 17, Data: []byte(`{"retained":"original output"}`)}
	require.NoError(t, f.db.Create(&retainedTask).Error)
	var retainedFunding model.WalletFundingRequest
	require.NoError(t, f.db.Where("request_id = ?", baseline.Header().Get(common.RequestIdKey)).First(&retainedFunding).Error)
	retainedLedger := func() string {
		var funding model.WalletFundingRequest
		var events []model.WalletFundingEvent
		var allocations []model.WalletFundingAllocation
		var task model.Task
		var logs []model.Log
		require.NoError(t, f.db.First(&funding, retainedFunding.ID).Error)
		require.NoError(t, f.db.Where("funding_request_id = ?", retainedFunding.ID).Order("id").Find(&events).Error)
		require.NoError(t, f.db.Where("funding_request_id = ?", retainedFunding.ID).Order("id").Find(&allocations).Error)
		require.NoError(t, f.db.First(&task, retainedTask.ID).Error)
		require.NoError(t, f.logDB.Where("request_id = ? AND type = ?", retainedFunding.RequestID, model.LogTypeConsume).Order("id").Find(&logs).Error)
		raw, err := common.Marshal(map[string]any{"funding": funding, "events": events, "allocations": allocations, "task": task, "logs": logs})
		require.NoError(t, err)
		return fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	retainedLedgerSHA := retainedLedger()
	financialSnapshot := func() map[string]string {
		result := map[string]string{}
		for _, table := range []string{"wallet_funding_lots", "wallet_funding_requests", "wallet_funding_events", "wallet_funding_allocations", "tasks"} {
			var rows []map[string]any
			require.NoError(t, f.db.Table(table).Order("id").Find(&rows).Error)
			raw, err := common.Marshal(rows)
			require.NoError(t, err)
			result[table] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		var logs []model.Log
		require.NoError(t, f.logDB.Where("type = ?", model.LogTypeConsume).Order("id").Find(&logs).Error)
		raw, err := common.Marshal(logs)
		require.NoError(t, err)
		result["consume_logs"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		return result
	}
	protectedOptions := func() map[string]string {
		var options []model.Option
		require.NoError(t, f.db.Find(&options).Error)
		result := map[string]string{}
		for _, option := range options {
			if option.Key != model.ModelConfigurationKey && option.Key != model.ModelCapacityOptionKey && !strings.HasPrefix(option.Key, model.ModelConfigurationHistoryPrefix) {
				result[option.Key] = option.Value
			}
		}
		return result
	}
	beforeFinancial, beforeOptions := financialSnapshot(), protectedOptions()
	beforeCapacity, err := model.ReadModelCapacityConfig()
	require.NoError(t, err)
	var beforeDisabled []model.Ability
	require.NoError(t, f.db.Where("channel_id IN ?", []int{48, 52}).Order("channel_id, model").Order(clause.OrderByColumn{Column: clause.Column{Name: "group"}}).Find(&beforeDisabled).Error)
	require.Len(t, beforeDisabled, 6)
	for _, ability := range beforeDisabled {
		require.False(t, ability.Enabled)
	}
	captured, _ := gin.CreateTestContext(httptest.NewRecorder())
	captured.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	require.Nil(t, service.CaptureModelConfiguration(captured, "yunshu-flash"))
	oldCaptured := &relaycommon.RelayInfo{OriginModelName: "yunshu-flash"}
	service.BindCapturedTextRoutes(captured, oldCaptured)
	root := model.User{Username: "transport-rebind-root", AffCode: "trroot", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, f.db.Create(&root).Error)
	login, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "synthetic-transport-rebind")
	require.NoError(t, err)
	admin := func(method, path string, value any) *httptest.ResponseRecorder {
		raw, err := common.Marshal(value)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+login.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.engine.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		var result struct {
			Success bool `json:"success"`
		}
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
		require.True(t, result.Success, w.Body.String())
		return w
	}
	active, err := model.GetChannelById(12, true)
	require.NoError(t, err)
	require.Equal(t, "yunshu-flash", active.Models, "this procedure does not cover transport edits on multi-model channels")
	var ownAbilities []model.Ability
	require.NoError(t, f.db.Where("channel_id = ?", 12).Find(&ownAbilities).Error)
	require.Len(t, ownAbilities, 3)
	for _, ability := range ownAbilities {
		require.Equal(t, "yunshu-flash", ability.Model)
		require.True(t, ability.Enabled, "any same-channel disabled member stops this procedure before PUT")
	}
	newSetting, err := sjson.Set(*active.Setting, "http_protocol", "http1")
	require.NoError(t, err)
	newSetting, err = sjson.Set(newSetting, "http2_connection_shards", 1)
	require.NoError(t, err)
	admin("PUT", "/api/channel/", map[string]any{"id": 12, "type": active.Type, "name": active.Name, "models": active.Models, "group": active.Group, "base_url": *active.BaseURL, "model_mapping": *active.ModelMapping, "setting": newSetting})
	changed, err := model.GetChannelById(12, true)
	require.NoError(t, err)
	newHash := model.CapacityChannelConfigHash(changed)
	require.NotEqual(t, policy.ChannelConfigSHA256, newHash)
	require.Equal(t, kitdto.HTTPProtocolHTTP1, changed.GetSetting().HTTPProtocol)
	require.Equal(t, 1, changed.GetSetting().HTTP2ConnectionShards)
	require.Equal(t, newSetting, *changed.Setting)
	require.Equal(t, active.Key, changed.Key)
	require.Equal(t, beforeFinancial, financialSnapshot())
	intermediate := unifiedRequest(t, f, "POST", "/v1/chat/completions", body, versionBefore)
	require.Equal(t, 503, intermediate.Code, intermediate.Body.String())
	require.Contains(t, intermediate.Body.String(), `"code":"model_not_found"`)
	require.Empty(t, intermediate.Header().Get(service.ModelConfigurationResultHeader))
	require.Equal(t, beforeFinancial, financialSnapshot())
	require.Equal(t, map[string]int{"auto": 0, "http1": 1}, posts)
	snapshotReply := admin("GET", "/api/option/model_catalog?model=yunshu-flash", nil)
	var snapshot struct {
		Data model.ModelConfigurationSnapshot `json:"data"`
	}
	require.NoError(t, common.Unmarshal(snapshotReply.Body.Bytes(), &snapshot))
	entry := snapshot.Data.Entries[0]
	require.NotNil(t, entry.Published)
	rawDefinition, err := common.Marshal(entry.Published.Definition)
	require.NoError(t, err)
	var draft model.ModelConfiguration
	require.NoError(t, common.Unmarshal(rawDefinition, &draft))
	require.Equal(t, policy.ChannelConfigSHA256, draft.TextCostPolicy.ChannelConfigSHA256, "channel PUT does not rebind the procurement policy")
	draft.TextCostPolicy.ChannelConfigSHA256 = newHash
	saved := admin("PUT", "/api/option/model_catalog/draft?model=yunshu-flash", map[string]any{"revision": snapshot.Data.Revision, "base_version": entry.BaseVersion, "definition": draft})
	require.NoError(t, common.Unmarshal(saved.Body.Bytes(), &snapshot))
	admin("POST", "/api/option/model_catalog/publish", map[string]any{"revision": snapshot.Data.Revision, "models": []string{"yunshu-flash"}})
	published, err := model.CurrentPublishedModelConfigurations()
	require.NoError(t, err)
	second := published["yunshu-flash"]
	copy := second.Definition
	copyPolicy := *copy.TextCostPolicy
	copyPolicy.ChannelConfigSHA256 = policy.ChannelConfigSHA256
	copy.TextCostPolicy = &copyPolicy
	require.Equal(t, first.Definition, copy, "only the reviewed channel identity changes; all economic fields and limits stay exact")
	require.Equal(t, newHash, second.Definition.TextCostPolicy.ChannelConfigSHA256)
	afterCapacity, err := model.ReadModelCapacityConfig()
	require.NoError(t, err)
	require.Len(t, beforeCapacity.Routes, 3)
	require.Len(t, afterCapacity.Routes, 3)
	for i, route := range afterCapacity.Routes {
		require.Equal(t, newHash, route.ChannelConfigHash)
		route.ChannelConfigHash, route.VerifiedAt = beforeCapacity.Routes[i].ChannelConfigHash, beforeCapacity.Routes[i].VerifiedAt
		require.Equal(t, beforeCapacity.Routes[i], route)
	}
	var afterDisabled []model.Ability
	require.NoError(t, f.db.Where("channel_id IN ?", []int{48, 52}).Order("channel_id, model").Order(clause.OrderByColumn{Column: clause.Column{Name: "group"}}).Find(&afterDisabled).Error)
	require.Equal(t, beforeDisabled, afterDisabled)
	require.Equal(t, beforeOptions, protectedOptions(), "retail, cost history and unrelated options do not change")
	require.Equal(t, beforeFinancial, financialSnapshot(), "configuration work does not create or alter funding/tasks/consume rows")
	service.BindCapturedTextRoutes(captured, oldCaptured)
	require.Equal(t, policy, *oldCaptured.TextCostPolicy, "a captured request keeps its old immutable policy and is never resubmitted by configuration work")
	require.Equal(t, versionBefore, service.CapturedModelConfigurationVersion(captured))
	versionAfter := model.ModelExecutionConfigurationVersion("yunshu-flash", second)
	require.NotEqual(t, versionBefore, versionAfter)
	stale := unifiedRequest(t, f, "POST", "/v1/chat/completions", body, versionBefore)
	require.Equal(t, 400, stale.Code, stale.Body.String())
	require.Equal(t, "rejected-before-billing", stale.Header().Get(service.ModelConfigurationResultHeader))
	require.Contains(t, stale.Body.String(), `"code":"model_config_changed"`)
	require.Equal(t, beforeFinancial, financialSnapshot())
	require.Equal(t, map[string]int{"auto": 0, "http1": 1}, posts)
	newRequest := unifiedRequest(t, f, "POST", "/v1/chat/completions", body, versionAfter)
	require.Equal(t, 200, newRequest.Code, newRequest.Body.String())
	require.Equal(t, map[string]int{"auto": 0, "http1": 2}, posts, "only a new independent synthetic request adds a second HTTP/1 call")
	require.Equal(t, retainedLedgerSHA, retainedLedger(), "the new synthetic request cannot rewrite the original funding/event/allocation/task/consume receipt")
	if output := os.Getenv("TEST_FLASH_HTTP1_REBIND_OUTPUT"); output != "" {
		raw, err := common.Marshal(map[string]any{"synthetic": true, "scope": "actual local SQLite admin PUT/draft/publish and intercepted supplier; no network or production",
			"channel_hash_before": policy.ChannelConfigSHA256, "channel_hash_after": newHash, "model_version_before": versionBefore, "model_version_after": versionAfter,
			"capacity_groups": []string{"default", "product", "yunshu-managed"}, "capacity_rows": len(afterCapacity.Routes), "disabled_other_channel_routes": len(afterDisabled),
			"pricing_cost_options_unchanged": true, "financial_tables_unchanged_through_configuration": beforeFinancial, "intermediate_unbound_status": intermediate.Code, "old_prepared_status": stale.Code,
			"new_independent_synthetic_status": newRequest.Code, "provider_posts": posts, "old_captured_not_replayed": true, "retained_immutable_ledger_sha256": retainedLedgerSHA, "real_supplier_or_paid_calls": 0})
		require.NoError(t, err)
		file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, err)
		_, writeErr := file.Write(append(raw, '\n'))
		require.NoError(t, file.Close())
		require.NoError(t, writeErr)
	}
}

func TestUnifiedSupplierTokenLiabilityGuard(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	oldGroups := ratio_setting.GroupRatio2JSONString()
	oldSpecial := ratio_setting.GroupGroupRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"product":1,"yunshu-managed":0}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`))
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(oldSpecial))
	})
	base := "https://supplier-token.invalid"
	ch := model.Channel{Id: 1170, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "Synthetic reviewed token", Models: "synthetic-strict-token", Group: "default", Key: "synthetic-token-key", BaseURL: &base, ModelMapping: common.GetPointer(`{"synthetic-strict-token":"synthetic-native-token"}`)}
	require.NoError(t, ch.Insert())
	expression := `tier("reviewed", (p+cr+c>0 ? max((p+cr*0.02+c*4)*1.2, p+cr*0.02+c*4+14.6) : 0.0)/7.3)`
	now := time.Now().Unix()
	policy := billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("d", 64), EffectiveFrom: now - 60, EffectiveUntil: now + 3600, CNYPerUSD: "7.3", QuotaPerUSD: "500000", Routes: []billingexpr.SupplierLiabilityRoute{{ID: "token-route", ChannelID: ch.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(&ch), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(ch.Key))), UpstreamModel: "synthetic-native-token", Protocol: "openai", Method: "POST", Origin: base, Path: "/v1/chat/completions"}}, Domains: []billingexpr.SupplierLiabilityDomain{{ID: "ordinary", RouteID: "token-route", Kind: "token_affine", Currency: "CNY", RetailExpressionSHA256: billingexpr.ExprHashString(expression), Token: &billingexpr.SupplierTokenLiability{InputAmount: "1", OutputAmount: "4", CacheReadAmount: "0.02", CacheWriteAmount: "0", CacheWrite1HAmount: "0", Units: 1000000, CacheMode: "read", InputSemantic: "openai_includes_cache", MaximumTokens: 32768, RateScope: "maximum_reviewed_domain"}}}}
	publish := func(expr string, p billingexpr.SupplierLiabilityPolicy) string {
		p.Domains = append([]billingexpr.SupplierLiabilityDomain(nil), p.Domains...)
		p.Domains[0].RetailExpressionSHA256 = billingexpr.ExprHashString(expr)
		record := publishUnifiedFixture(t, "synthetic-strict-token", func(def *model.ModelConfiguration) {
			def.Kind = "text"
			def.Enabled = true
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: ch.Id, Group: "default", UpstreamModel: "synthetic-native-token", TextProtocol: "openai", Enabled: true}}
			def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expr}
			def.SupplierLiabilityPolicy = &p
		})
		return model.ModelExecutionConfigurationVersion("synthetic-strict-token", record)
	}
	version := publish(expression, policy)
	for _, path := range []string{"/api/pricing", "/v1/models"} {
		public := unifiedRequest(t, f, "GET", path, "", "")
		require.Equal(t, 200, public.Code, public.Body.String())
		for _, private := range []string{"supplier_liability_policy", "credential_sha256", "maximum_reviewed_domain", policy.EvidenceSHA256} {
			require.NotContains(t, public.Body.String(), private)
		}
	}
	snapshot, err := model.GetModelConfigurationSnapshot("synthetic-strict-token")
	require.NoError(t, err)
	inherited := snapshot.Entries[0].Definition
	inherited.DisplayName = "old dashboard preserves private authority"
	inherited.SupplierLiabilityPolicy = nil
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, inherited))
	snapshot, err = model.GetModelConfigurationSnapshot("synthetic-strict-token")
	require.NoError(t, err)
	require.NotNil(t, snapshot.Entries[0].Draft.Definition.SupplierLiabilityPolicy)
	posts := 0
	var expectedFunding int64
	client := service.GetHttpClient()
	priorTransport := client.Transport
	t.Cleanup(func() { client.Transport = priorTransport })
	client.Transport = imageUploadRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "supplier-token.invalid" {
			return nil, fmt.Errorf("synthetic egress denied")
		}
		posts++
		var actual int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&actual).Error)
		require.Equal(t, expectedFunding, actual, "one original funding identity exists before provider IO")
		body := `{"id":"synthetic","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102,"prompt_tokens_details":{"cached_tokens":90}}}`
		if strings.HasSuffix(req.URL.Path, "/embeddings") {
			body = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]},{"object":"embedding","index":1,"embedding":[0.2,0.3]}],"model":"synthetic-native-embedding","usage":{"prompt_tokens":100,"total_tokens":100}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, tc := range []struct {
		name, expr, body string
		max              int64
		admitted         bool
	}{
		{"approved-function", expression, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}],"max_tokens":10}`, 32768, true},
		{"provider-tool", expression, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"tools":[{"type":"web_search"}],"max_tokens":10}`, 32768, false},
		{"image-domain", expression, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://not-read.invalid/image"}}]}],"max_tokens":10}`, 32768, false},
		{"capacity-not-short-profile", expression, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"max_tokens":1}`, 100, false},
		{"equal-not-strict", `tier("equal",(p+cr*0.02+c*4)/7.3)`, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"max_tokens":10}`, 32768, false},
		{"integer-folding", `tier("retail",(p+cr+c>0 ? (p+cr+c)+((1000000000000*1000000000000)/1000000000000/1000000000000)*4 : 0.0))`, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"max_tokens":10}`, 32768, false},
		{"max-unsafe-other-branch", `max(tier("reviewed",(p+cr+c>0 ? p+cr*0.02+c*4+14.6 : 0.0)/7.3),tier("unsafe",p*1000000000000))`, `{"model":"synthetic-strict-token","messages":[{"role":"user","content":"synthetic"}],"max_tokens":10}`, 32768, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := policy
			copy.Domains = append([]billingexpr.SupplierLiabilityDomain(nil), policy.Domains...)
			token := *policy.Domains[0].Token
			token.MaximumTokens = tc.max
			copy.Domains[0].Token = &token
			version = publish(tc.expr, copy)
			var beforeFunding int64
			require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&beforeFunding).Error)
			expectedFunding = beforeFunding
			if tc.admitted {
				expectedFunding++
			}
			beforePosts := posts
			beforeWallet, beforeToken := f.balance(t)
			r := unifiedRequest(t, f, "POST", "/v1/chat/completions", tc.body, version)
			var afterFunding int64
			require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&afterFunding).Error)
			if tc.admitted {
				require.Equal(t, 200, r.Code, r.Body.String())
				require.Equal(t, beforePosts+1, posts)
				require.Equal(t, beforeFunding+1, afterFunding)
				var logs []model.Log
				require.NoError(t, f.logDB.Where("request_id = ? AND type = ?", r.Header().Get(common.RequestIdKey), model.LogTypeConsume).Find(&logs).Error)
				require.Len(t, logs, 1)
				require.Greater(t, logs[0].Quota, 0)
				require.NoError(t, service.AssertSupplierLiabilityQuota(logs[0].Quota, "0.0000198", "CNY", "", "7.3", "500000"))
			} else {
				require.Equal(t, 400, r.Code, r.Body.String())
				require.Contains(t, r.Body.String(), `"code":"model_price_error"`)
				require.Equal(t, beforePosts, posts)
				require.Equal(t, beforeFunding, afterFunding)
				afterWallet, afterToken := f.balance(t)
				require.Equal(t, beforeWallet, afterWallet)
				require.Equal(t, beforeToken, afterToken)
			}
			require.NotContains(t, r.Body.String(), "supplier_liability_policy")
			require.NotContains(t, r.Body.String(), `"accepted":false`)
		})
	}
	t.Run("embedding-aggregate-input-only", func(t *testing.T) {
		embeddingChannel := ch
		embeddingChannel.Id = 1171
		embeddingChannel.Type = constant.ChannelTypeAli
		embeddingChannel.Models = "synthetic-strict-embedding"
		embeddingChannel.ModelMapping = common.GetPointer(`{"synthetic-strict-embedding":"synthetic-native-embedding"}`)
		require.NoError(t, embeddingChannel.Insert())
		embeddingExpression := `tier("embedding",p>0 ? max(p*0.5*1.2,p*0.5+14.6)/7.3 : 0.0)`
		embeddingPolicy := policy
		embeddingPolicy.Routes = append([]billingexpr.SupplierLiabilityRoute(nil), policy.Routes...)
		embeddingPolicy.Domains = append([]billingexpr.SupplierLiabilityDomain(nil), policy.Domains...)
		embeddingPolicy.Routes[0].ChannelID = 1171
		embeddingPolicy.Routes[0].ChannelConfigSHA256 = model.CapacityChannelConfigHash(&embeddingChannel)
		embeddingPolicy.Routes[0].UpstreamModel = "synthetic-native-embedding"
		embeddingPolicy.Routes[0].Protocol = "embedding"
		embeddingPolicy.Routes[0].Path = "/compatible-mode/v1/embeddings"
		embeddingPolicy.Domains[0].RetailExpressionSHA256 = billingexpr.ExprHashString(embeddingExpression)
		embeddingPolicy.Domains[0].Token = &billingexpr.SupplierTokenLiability{InputAmount: "0.5", OutputAmount: "0", Units: 1000000, CacheMode: "none", InputSemantic: "openai_includes_cache", MaximumTokens: 65536, RateScope: "maximum_reviewed_domain"}
		record := publishUnifiedFixture(t, "synthetic-strict-embedding", func(def *model.ModelConfiguration) {
			def.Kind = "text"
			def.Enabled = true
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: 1171, Group: "default", UpstreamModel: "synthetic-native-embedding", TextProtocol: "openai", Enabled: true}}
			def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": embeddingExpression}
			def.SupplierLiabilityPolicy = &embeddingPolicy
		})
		embeddingVersion := model.ModelExecutionConfigurationVersion("synthetic-strict-embedding", record)
		candidates, err := model.ListClientModelCandidates()
		require.NoError(t, err)
		for _, candidate := range candidates {
			if candidate.ID == "synthetic-strict-embedding" {
				require.False(t, candidate.ChatEligible, "reviewed token billing does not advertise Chat support")
			}
		}
		var beforeChatFunds int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&beforeChatFunds).Error)
		beforeChatPosts := posts
		chat := unifiedRequest(t, f, "POST", "/v1/chat/completions", `{"model":"synthetic-strict-embedding","messages":[{"role":"user","content":"not an embedding request"}],"max_tokens":10}`, embeddingVersion)
		require.Equal(t, 400, chat.Code, chat.Body.String())
		require.Equal(t, beforeChatPosts, posts)
		var afterChatFunds int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&afterChatFunds).Error)
		require.Equal(t, beforeChatFunds, afterChatFunds)
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&expectedFunding).Error)
		expectedFunding++
		before := posts
		positive := unifiedRequest(t, f, "POST", "/v1/embeddings", `{"model":"synthetic-strict-embedding","input":["first","second"]}`, embeddingVersion)
		require.Equal(t, 200, positive.Code, positive.Body.String())
		var vectors struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(positive.Body.Bytes(), &vectors))
		require.Len(t, vectors.Data, 2)
		require.Equal(t, 0, vectors.Data[0].Index)
		require.Equal(t, 1, vectors.Data[1].Index)
		require.Equal(t, []float64{0.2, 0.3}, vectors.Data[1].Embedding)
		require.Equal(t, before+1, posts)
		negative := unifiedRequest(t, f, "POST", "/v1/embeddings", `{"model":"synthetic-strict-embedding","input":["first","second","third"]}`, embeddingVersion)
		require.Equal(t, 400, negative.Code, negative.Body.String())
		require.Contains(t, negative.Body.String(), `"code":"model_price_error"`)
		require.Equal(t, before+1, posts)
		var actualFunds int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&actualFunds).Error)
		require.Equal(t, expectedFunding, actualFunds)
	})
	t.Run("disabled-is-old-flow-but-cannot-drop-sticky-fence", func(t *testing.T) {
		info := &relaycommon.RelayInfo{SupplierLiabilityPolicy: &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "disabled"}}
		require.False(t, service.DeferSupplierLiabilityFunding(info))
		info.SupplierLiabilityPolicy = &policy
		require.True(t, service.DeferSupplierLiabilityFunding(info))
		info.SupplierLiabilityPolicy = nil
		require.True(t, service.DeferSupplierLiabilityFunding(info))
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		require.Error(t, service.PrepareSupplierLiabilityFunding(ctx, nil, info))
	})
}

func TestUnifiedSupplierMediaLiabilityGuard(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	oldGroups, oldSpecial := ratio_setting.GroupRatio2JSONString(), ratio_setting.GroupGroupRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"product":1,"yunshu-managed":0}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{}`))
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(oldSpecial))
	})
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	loaded, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	const name = "ycapi-doubao-seedream-5-0-pro"
	base := "https://supplier-media.invalid"
	ch := model.Channel{Id: 1172, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Synthetic whole-order supplier", Models: name, Group: "default", Key: "synthetic-whole-order-key", BaseURL: &base}
	ch.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	require.NoError(t, ch.Insert())
	require.NoError(t, model.RefreshMediaConcurrencyPools(context.Background()))
	expression := `tier("synthetic_whole_order", 0.01)`
	now := time.Now().Unix()
	policy := billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("e", 64), EffectiveFrom: now - 60, EffectiveUntil: now + 3600, CNYPerUSD: "7.3", QuotaPerUSD: "500000", Routes: []billingexpr.SupplierLiabilityRoute{{ID: "image-task", ChannelID: ch.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(&ch), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(ch.Key))), UpstreamModel: name, Protocol: "task_plugin", Method: "POST", Origin: base, Path: "/api/v1/model-runtime/invoke", PluginKey: "ycapi", PluginVersion: loaded.Meta.Version, PluginSourceSHA256: loaded.SourceHash}}, Domains: []billingexpr.SupplierLiabilityDomain{{ID: "single-square-generation", RouteID: "image-task", Kind: "task_fixed", MaximumAmount: "0.005", Currency: "USD", RetailExpressionSHA256: billingexpr.ExprHashString(expression), SettlementUsagePolicy: "retail_invariant", ParamsExact: map[string]any{"model_id": "doubao-seedream-5-0-pro", "modality": "image", "operation": "generate", "lane_id": "doubao-seedream-5-0-pro@MTK:default", "count": float64(1), "mode": "text-to-image", "resolution": "1k", "size": "1:1"}}}}
	publish := func(p billingexpr.SupplierLiabilityPolicy) string {
		record := publishUnifiedFixture(t, name, func(def *model.ModelConfiguration) {
			def.Kind, def.Enabled = "image", true
			def.ContextWindow, def.MaxOutputTokens, def.DefaultOutputTokens = nil, nil, nil
			def.Parameters = map[string]any{"type": "object", "properties": map[string]any{"resolution": map[string]any{"type": "string", "enum": []any{"1k"}}, "n": map[string]any{"type": "integer", "enum": []any{float64(1)}}}}
			def.Routes = []model.ModelConfigurationRoute{{ChannelID: ch.Id, Group: "default", UpstreamModel: name, Enabled: true}}
			def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression, "billing_setting.plugin_billing_expr": map[string]any{"ycapi": expression}}
			def.SupplierLiabilityPolicy = &p
		})
		return model.ModelExecutionConfigurationVersion(name, record)
	}
	posts, deniedEgress := 0, 0
	client := service.GetHttpClient()
	priorTransport := client.Transport
	t.Cleanup(func() { client.Transport = priorTransport })
	client.Transport = imageUploadRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "supplier-media.invalid" || req.Method != "POST" || req.URL.Path != "/api/v1/model-runtime/invoke" {
			deniedEgress++
			return nil, fmt.Errorf("synthetic egress denied")
		}
		posts++
		var funding int64
		require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&funding).Error)
		require.EqualValues(t, 1, funding, "the final task transport retains exactly its original pre-funded identity")
		var body map[string]any
		require.NoError(t, common.DecodeJson(req.Body, &body))
		require.Equal(t, "doubao-seedream-5-0-pro", body["model_id"])
		require.NotEmpty(t, body["client_request_id"])
		encoded, err := common.Marshal(map[string]any{"task_id": "synthetic-original-supplier-task", "status": "pending", "is_final": false})
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(encoded)), Request: req}, nil
	})
	var ref bytes.Buffer
	require.NoError(t, png.Encode(&ref, image.NewNRGBA(image.Rect(0, 0, 1, 1))))
	referenceBody, err := common.Marshal(map[string]any{"model": name, "prompt": "synthetic unreviewed reference", "resolution": "1k", "size": "1:1", "n": 1, "images": []string{"data:image/png;base64," + base64.StdEncoding.EncodeToString(ref.Bytes())}})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body string
		alter      func(*billingexpr.SupplierLiabilityPolicy)
	}{
		{"explicit-unavailable-cost", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"synthetic","resolution":"1k","size":"1:1","n":1}`, func(p *billingexpr.SupplierLiabilityPolicy) {
			p.Policy, p.Domains = "cost_unavailable", nil
		}},
		{"wrong-public-model", `{"model":"synthetic-unregistered-image","prompt":"synthetic","n":1}`, nil},
		{"wrong-native-identity", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"synthetic","resolution":"1k","size":"1:1","n":1}`, func(p *billingexpr.SupplierLiabilityPolicy) {
			p.Domains[0].ParamsExact["model_id"] = "different-unreviewed-native"
		}},
		{"reference-not-in-domain", string(referenceBody), nil},
		{"equal-retail-liability", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"synthetic","resolution":"1k","size":"1:1","n":1}`, func(p *billingexpr.SupplierLiabilityPolicy) { p.Domains[0].MaximumAmount = "0.01" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := policy
			copy.Domains = append([]billingexpr.SupplierLiabilityDomain(nil), policy.Domains...)
			copy.Domains[0].ParamsExact = maps.Clone(policy.Domains[0].ParamsExact)
			if tc.alter != nil {
				tc.alter(&copy)
			}
			version := publish(copy)
			wallet, token := f.balance(t)
			r := unifiedRequest(t, f, "POST", "/v1/images/generations", tc.body, version)
			if tc.name == "wrong-public-model" {
				// rc.52 distinguishes an unconfigured model from a configured
				// model whose channels are temporarily unavailable.
				require.Equal(t, http.StatusNotFound, r.Code, r.Body.String())
				require.Contains(t, r.Body.String(), `"code":"model_not_found"`)
			} else {
				require.Equal(t, 400, r.Code, r.Body.String())
				if tc.name == "reference-not-in-domain" {
					// The existing generation schema rejects this unsupported key
					// before the cost guard. Preserve its actual classification.
					require.Contains(t, r.Body.String(), "Unsupported generation parameter: images")
				} else {
					require.Contains(t, r.Body.String(), `"code":"model_price_error"`)
				}
			}
			require.Zero(t, posts)
			var funding int64
			require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&funding).Error)
			require.Zero(t, funding)
			afterWallet, afterToken := f.balance(t)
			require.Equal(t, wallet, afterWallet)
			require.Equal(t, token, afterToken)
		})
	}
	version := publish(policy)
	accepted := unifiedRequest(t, f, "POST", "/v1/images/generations", `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"one new synthetic whole-order","resolution":"1k","size":"1:1","n":1}`, version)
	require.Equal(t, 202, accepted.Code, accepted.Body.String())
	require.Equal(t, 1, posts)
	id := accepted.Header().Get("X-New-Api-Task-Id")
	require.NotEmpty(t, id)
	var original model.Task
	require.NoError(t, f.db.Where("task_id = ?", id).First(&original).Error)
	require.Equal(t, "synthetic-original-supplier-task", original.GetUpstreamTaskID())
	require.NotEmpty(t, original.PrivateData.FundingRequestId)
	originalBill, err := common.Marshal(original.PrivateData.BillingContext)
	require.NoError(t, err)
	require.NotNil(t, original.PrivateData.Execution)
	require.NotNil(t, original.PrivateData.Execution.TaskPlugin)
	originalPlugin, err := common.Marshal(original.PrivateData.Execution.TaskPlugin)
	require.NoError(t, err)
	beforeWallet, beforeToken := f.balance(t)
	readBefore := unifiedRequest(t, f, "GET", "/v1/tasks/"+id, "", "")
	require.Equal(t, 200, readBefore.Code, readBefore.Body.String())
	changed := policy
	changed.Domains = append([]billingexpr.SupplierLiabilityDomain(nil), policy.Domains...)
	changed.Domains[0].MaximumAmount = "0.02"
	publish(changed)
	for range 2 {
		read := unifiedRequest(t, f, "GET", "/v1/tasks/"+id, "", "")
		require.Equal(t, 200, read.Code, read.Body.String())
		require.Equal(t, readBefore.Body.String(), read.Body.String())
	}
	var restored model.Task
	require.NoError(t, f.db.First(&restored, original.ID).Error)
	retainedBill, err := common.Marshal(restored.PrivateData.BillingContext)
	require.NoError(t, err)
	require.NotNil(t, restored.PrivateData.Execution)
	retainedPlugin, err := common.Marshal(restored.PrivateData.Execution.TaskPlugin)
	require.NoError(t, err)
	require.Equal(t, originalBill, retainedBill)
	require.Equal(t, originalPlugin, retainedPlugin)
	require.Equal(t, original.TaskID, restored.TaskID)
	require.Equal(t, original.GetUpstreamTaskID(), restored.GetUpstreamTaskID())
	require.Equal(t, original.PrivateData.FundingRequestId, restored.PrivateData.FundingRequestId)
	var funding int64
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Where("user_id = ?", 791).Count(&funding).Error)
	require.EqualValues(t, 1, funding)
	require.Equal(t, 1, posts)
	require.Zero(t, deniedEgress)
	afterWallet, afterToken := f.balance(t)
	require.Equal(t, beforeWallet, afterWallet)
	require.Equal(t, beforeToken, afterToken)
}

// This exercises normal configuration persistence only. The private route,
// evidence digest and tariff are synthetic; no provider or admission proof is
// created by storing them, and no model request is submitted.
func TestUnifiedSupplierTaskUsagePolicyPersistence(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	const name = "MiniMax-H3"
	base := "https://supplier-task-policy.invalid"
	channel := model.Channel{Id: 1173, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Synthetic task policy storage", Models: name, Group: "default", Key: "synthetic-policy-storage-key", BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "hailuo"})
	require.NoError(t, channel.Insert())
	plugin, ok := jsplugin.DefaultRegistry.Get("hailuo")
	require.True(t, ok)
	expression := `tier("synthetic_policy_storage", u("seconds") * 0.1)`
	now := time.Now().Unix()
	policy := &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("a", 64), EffectiveFrom: now - 60, EffectiveUntil: now + 3600, CNYPerUSD: "7.3", QuotaPerUSD: "500000",
		Routes:  []billingexpr.SupplierLiabilityRoute{{ID: "synthetic-h3-storage", ChannelID: channel.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(&channel), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(channel.Key))), UpstreamModel: name, Protocol: "task_plugin", Method: "POST", Origin: base, Path: "/v2/video_generation", PluginKey: "hailuo", PluginVersion: plugin.Meta.Version, PluginSourceSHA256: plugin.SourceHash, HeadersExact: map[string]string{"x-policy-fixture": "storage-only"}}},
		Domains: []billingexpr.SupplierLiabilityDomain{{ID: "synthetic-usage-storage", RouteID: "synthetic-h3-storage", Kind: "task_usage", Currency: "CNY", RetailExpressionSHA256: billingexpr.ExprHashString(expression), SettlementUsagePolicy: "bounded_components", ParamsExact: map[string]any{"model": name, "ratio": "16:9", "context_ir_enabled": false, "fast_mode": false}, UsageExact: map[string]any{"long_video": false}, TaskUsage: &billingexpr.SupplierTaskUsageLiability{Profile: "hailuo_h3", AllowedMaterials: []string{"image", "video"}}}}}
	for _, rate := range []struct{ resolution, amount string }{{"480P", "0.06000236"}, {"768P", "0.0897396"}, {"1080P", "0.13997618"}, {"2K", "0.149566"}} {
		maximum := "30"
		if rate.resolution == "2K" {
			maximum = "15"
		}
		policy.Domains[0].TaskUsage.Variants = append(policy.Domains[0].TaskUsage.Variants, billingexpr.SupplierTaskUsageVariant{UsageExact: map[string]any{"resolution": rate.resolution, "long_video": false}, Multiplier: "1",
			UsageBounds: map[string]billingexpr.SupplierLiabilityBound{"seconds": {Min: "4", Max: maximum}, "input_images": {Min: "0", Max: "9"}, "input_video_seconds": {Min: "0", Max: "15"}},
			Components:  []billingexpr.SupplierTaskUsageComponent{{UsageKey: "seconds", Unit: "second", Amount: rate.amount, FreeQuantity: "0"}, {UsageKey: "input_video_seconds", Unit: "second", Amount: rate.amount, FreeQuantity: "0"}, {UsageKey: "input_images", Unit: "count", Amount: "0.0501486", FreeQuantity: "5"}}})
	}
	readStored := func() (model.ModelConfigurationDocument, string) {
		var option model.Option
		require.NoError(t, f.db.Where(&model.Option{Key: model.ModelConfigurationKey}).First(&option).Error)
		var document model.ModelConfigurationDocument
		require.NoError(t, common.UnmarshalJsonStr(option.Value, &document))
		return document, option.Value
	}
	snapshot, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.Len(t, snapshot.Entries, 1)
	definition := snapshot.Entries[0].Definition
	definition.Kind, definition.Enabled = "video", true
	definition.ContextWindow, definition.MaxOutputTokens, definition.DefaultOutputTokens = nil, nil, nil
	definition.Parameters = nil
	definition.Source = "Synthetic private policy JSON persistence; not provider, route or profit qualification"
	definition.Routes = []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: name, Enabled: true}}
	definition.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression, "billing_setting.plugin_billing_expr": map[string]any{"hailuo": expression}}
	definition.SupplierLiabilityPolicy = policy
	require.NoError(t, model.SaveModelConfigurationDraft(snapshot.Revision, snapshot.Entries[0].BaseVersion, definition))
	draft, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.NotNil(t, draft.Entries[0].Draft)
	require.Equal(t, policy, draft.Entries[0].Draft.Definition.SupplierLiabilityPolicy)
	stored, _ := readStored()
	require.Equal(t, policy, stored.Drafts[name].Definition.SupplierLiabilityPolicy, "read the actual dialect JSON document, not just the cache")
	require.NoError(t, model.PublishModelConfigurations(draft.Revision, []string{name}, ""))
	stored, beforeRejectedSave := readStored()
	require.Equal(t, policy, stored.Published[name].Definition.SupplierLiabilityPolicy)
	_, stillDraft := stored.Drafts[name]
	require.False(t, stillDraft)
	current, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.Equal(t, policy, current.Entries[0].Definition.SupplierLiabilityPolicy)
	text := current.Entries[0].Definition
	text.Kind, text.Parameters = "text", nil
	text.ContextWindow, text.MaxOutputTokens = common.GetPointer(32768), common.GetPointer(4096)
	text.BudgetField = "max_tokens"
	err = model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, text)
	require.ErrorContains(t, err, "Supplier liability domain does not match the model kind")
	_, afterRejectedSave := readStored()
	require.Equal(t, beforeRejectedSave, afterRejectedSave, "the rejected text-kind save cannot modify the published policy or add a draft")
	require.Zero(t, f.posts)
	for _, table := range []any{&model.Task{}, &model.WalletFundingRequest{}} {
		var count int64
		require.NoError(t, f.db.Model(table).Count(&count).Error)
		require.Zero(t, count)
	}
}

func TestUnifiedSupplierPolicySeparatesVerifiedNativeOverlap(t *testing.T) {
	f := unifiedConfigurationFixture(t)
	isolateNativeMediaFixtureOptions(t)
	isolateNativeMediaFixtureTables(t, f)
	f.engine = gin.New()
	f.engine.Use(middleware.RequestId())
	f.engine.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-Untyped-Native") == "1" {
			c.Set("host_media_generation_v2_quote", map[string]any{"spec": "media-v2"})
		}
	})
	SetRouter(f.engine, WebAssets{})
	oldFX, oldQPU := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = oldFX, oldQPU })
	source, err := plugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister("ycapi") })
	const name = "ycapi-doubao-seedream-5-0-pro"
	contract, ok := ycapi.LookupMediaContract(name)
	require.True(t, ok)
	legacy, ok := ycapi.Lookup(name)
	require.True(t, ok, "the same ID must actually support both existing execution families")
	base, lane := "https://ycapi.token6688.com", contract.NativeID+"@synthetic-overlap:head"
	channel := model.Channel{Id: 1174, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Name: "Synthetic overlap policy regression", Models: name, Group: "default", Key: "synthetic-overlap-key", BaseURL: &base}
	channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "ycapi"})
	channel.SetOtherSettings(kitdto.ChannelOtherSettings{DisableTaskPollingSleep: true})
	require.NoError(t, channel.Insert())
	model.InitChannelCache()
	expression := `u("spec") == "media-v2" ? tier("native", u("vendor_credits") * 1.2 / 7.2) : tier("legacy", 0.01)`
	legacySpec := ""
	for _, offer := range legacy.Offers {
		if offer.Params["resolution"] == "1k" && offer.Params["size"] == "1:1" {
			legacySpec = offer.ID
			break
		}
	}
	require.NotEmpty(t, legacySpec)
	now := time.Now().Unix()
	policy := &billingexpr.SupplierLiabilityPolicy{SchemaVersion: 1, Policy: "reviewed_domains", EvidenceSHA256: strings.Repeat("b", 64), EffectiveFrom: now - 60, EffectiveUntil: now + 3600, CNYPerUSD: "7.3", QuotaPerUSD: "500000",
		Routes:  []billingexpr.SupplierLiabilityRoute{{ID: "legacy-only", ChannelID: channel.Id, ChannelConfigSHA256: model.CapacityChannelConfigHash(&channel), CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(channel.Key))), UpstreamModel: name, Protocol: "task_plugin", Method: "POST", Origin: base, Path: "/api/v1/model-runtime/invoke", PluginKey: "ycapi", PluginVersion: plugin.Meta.Version, PluginSourceSHA256: plugin.SourceHash}},
		Domains: []billingexpr.SupplierLiabilityDomain{{ID: "legacy-unprofitable", RouteID: "legacy-only", Kind: "task_fixed", MaximumAmount: "0.02", Currency: "USD", RetailExpressionSHA256: billingexpr.ExprHashString(expression), SettlementUsagePolicy: "retained_exact", UsageExact: map[string]any{"spec": legacySpec, "vendor_credits": float64(0)}, ParamsExact: map[string]any{"model_id": contract.NativeID, "modality": "image", "operation": "generate", "lane_id": legacy.Prices[0].LaneID, "count": float64(1), "mode": "text-to-image", "resolution": "1k", "size": "1:1"}}}}
	published := publishUnifiedFixture(t, name, func(def *model.ModelConfiguration) {
		def.Kind, def.Enabled, def.Parameters = "image", true, nil
		def.ContextWindow, def.MaxOutputTokens, def.DefaultOutputTokens = nil, nil, nil
		def.Source = "Synthetic overlap namespace regression only; not supplier qualification"
		def.Routes = []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", UpstreamModel: name, Enabled: true}}
		def.Pricing = model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}
		def.SupplierLiabilityPolicy = policy
		def.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: lane, LegacyPolicy: "preserve", ParameterPolicy: "reviewed_contract", Intents: []string{"text"}, ContractSHA256: service.MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-30"}
	})
	invokes := 0
	client, oldTransport := service.GetHttpClient(), service.GetHttpClient().Transport
	t.Cleanup(func() { client.Transport = oldTransport })
	client.Transport = imageUploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "ycapi.token6688.com", r.URL.Host, "all egress is intercepted and synthetic")
		var reply any
		switch r.URL.Path {
		case "/v1/pricing-estimate":
			reply = map[string]any{"effective_total_rmb": .02, "required_freeze_rmb": .02, "billing_mode": "fixed_amount", "param_adjustments": []any{}, "channels": []any{map[string]any{"lane": lane, "is_delivery_head": true}}}
		case "/api/v1/model-runtime/dry-run":
			var body map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &body))
			reply = map[string]any{"object": "model_runtime.dry_run", "would_call_vendor": false, "pinned_lane": lane, "modality": "image", "wire": map[string]any{"channel_id": lane, "method": "POST", "body": body["params"]}}
		case "/v1/skills/balance":
			reply = map[string]any{"credits": map[string]any{"unit": "CREDIT", "per_usd": 7.2}}
		case "/api/v1/model-runtime/invoke":
			invokes++
			var body map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &body))
			require.Equal(t, lane, body["lane_id"], "a native operation must never use the legacy procurement lane")
			reply = map[string]any{"task_id": "synthetic-overlap-original", "status": "pending", "is_final": false, "model": map[string]any{"public_model": contract.UpstreamPublicID}}
		default:
			return nil, fmt.Errorf("overlap fixture denies unexpected outbound %s", r.URL.Path)
		}
		raw, err := common.Marshal(reply)
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})
	legacyBody := `{"model":"ycapi-doubao-seedream-5-0-pro","prompt":"synthetic legacy","resolution":"1k","size":"1:1","n":1}`
	for _, header := range []string{"", "X-Test-Untyped-Native", "X-Native-Spec"} {
		req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(legacyBody))
		req.Header.Set("Authorization", "Bearer sk-h3routermember")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Prefer", "respond-async")
		if header != "" {
			req.Header.Set(header, "1")
		}
		response := httptest.NewRecorder()
		f.engine.ServeHTTP(response, req)
		require.Equal(t, 400, response.Code, response.Body.String())
		if header != "X-Test-Untyped-Native" {
			require.Contains(t, response.Body.String(), "model_price_error")
		}
		require.Zero(t, invokes)
	}
	var funded int64
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Count(&funded).Error)
	require.Zero(t, funded)
	request := service.MediaGenerationRequest{ClientOperationID: "82255011-f6bb-4a29-a00e-b76e8daa06f4", Model: name, ModelVersion: model.ModelExecutionConfigurationVersion(name, published), Intent: ycapi.MediaIntentText, Parameters: map[string]any{"prompt": "synthetic native", "mode": "text-to-image", "resolution": "1k", "size": "1:1", "count": float64(1)}, Assets: map[string][]string{}}
	raw, err := common.Marshal(request)
	require.NoError(t, err)
	quoted := f.request(t, "POST", "/v1/media-v2/quotes", string(raw), "h3routermember")
	require.Equal(t, 200, quoted.Code, quoted.Body.String())
	var quoteReply struct {
		Data service.MediaGenerationQuoteReply `json:"data"`
	}
	require.NoError(t, common.Unmarshal(quoted.Body.Bytes(), &quoteReply))
	var quote model.MediaGenerationQuote
	require.NoError(t, f.db.Where("quote_id = ?", quoteReply.Data.QuoteID).Take(&quote).Error)
	var frozen service.MediaGenerationFrozen
	require.NoError(t, common.UnmarshalJsonStr(string(quote.UsageFactsJSON), &frozen))
	require.NotEqual(t, expression, frozen.StrictMargin.Expression, "the effective positive-step expression must differ, reproducing the duplicate-validation boundary")
	attached := func() (*gin.Context, *relaycommon.RelayInfo) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/media-v2/tasks", nil)
		ctx.Set("id", 792)
		ctx.Set("token_id", 792)
		ctx.Set("token_key", "h3routermember")
		common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
		common.SetContextKey(ctx, constant.ContextKeyUsingGroup, "default")
		require.Nil(t, middleware.SetupContextForSelectedChannel(ctx, &channel, name))
		require.Nil(t, service.CaptureModelConfiguration(ctx, name))
		require.NoError(t, service.AttachMediaGenerationQuote(ctx, &quote), "normal host attachment verifies the actual saved quote")
		info := &relaycommon.RelayInfo{UserId: 792, TokenId: 792, OriginModelName: name, UsingGroup: "default", UserGroup: "default", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id, ApiKey: channel.Key}, TieredBillingSnapshot: &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprVersion: 1, ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), TaskUsageBilling: true, GroupRatio: 1, QuotaPerUnit: 500000, UsageFacts: frozen.Facts}}
		require.NoError(t, service.ValidateMediaGenerationQuotedPrice(ctx, info))
		return ctx, info
	}
	ctx, info := attached()
	service.BindCapturedSupplierLiability(ctx, info)
	require.Nil(t, info.SupplierLiabilityPolicy, "only the verified native namespace avoids the independent legacy policy")
	for _, condition := range []string{"missing-binding", "untyped", "required", "attempted", "already-bound-legacy"} {
		ctx, info := attached()
		switch condition {
		case "missing-binding":
			ctx.Request = ctx.Request.WithContext(context.Background())
		case "untyped":
			ctx.Set("host_media_generation_v2_quote", map[string]any{"spec": "media-v2"})
		case "required":
			info.SupplierLiabilityFundingRequired = true
		case "attempted":
			info.SupplierLiabilityProviderAttempted = true
		case "already-bound-legacy":
			info.SupplierLiabilityPolicy = policy
		}
		service.BindCapturedSupplierLiability(ctx, info)
		require.NotNil(t, info.SupplierLiabilityPolicy, condition)
	}
	submit, err := common.Marshal(map[string]any{"quote_id": quote.QuoteID, "client_operation_id": quote.ClientOpID, "request_sha256": quote.RequestSHA256})
	require.NoError(t, err)
	accepted := f.request(t, "POST", "/v1/media-v2/tasks", string(submit), "h3routermember")
	require.Equal(t, 200, accepted.Code, accepted.Body.String())
	require.Equal(t, 1, invokes)
	require.NoError(t, f.db.Where("quote_id = ?", quote.QuoteID).Take(&quote).Error)
	require.NotEmpty(t, quote.TaskID)
	original := f.task(t, quote.TaskID)
	require.EqualValues(t, quote.ReserveQuota, original.Quota)
	require.Equal(t, frozen.StrictMargin.Expression, original.PrivateData.BillingContext.TieredSnapshot.ExprString)
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Count(&funded).Error)
	require.EqualValues(t, 1, funded)
	// Accepted receipt-first remains independent of expiry and current config.
	current, err := model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	changed := current.Entries[0].Definition
	changed.SupplierLiabilityPolicy.Domains[0].MaximumAmount = "0.03"
	require.NoError(t, model.SaveModelConfigurationDraft(current.Revision, current.Entries[0].BaseVersion, changed))
	current, err = model.GetModelConfigurationSnapshot(name)
	require.NoError(t, err)
	require.NoError(t, model.PublishModelConfigurations(current.Revision, []string{name}, ""))
	require.NoError(t, f.db.Model(&model.MediaGenerationQuote{}).Where("quote_id = ?", quote.QuoteID).Update("expires_at", 1).Error)
	replayed := f.request(t, "POST", "/v1/media-v2/tasks", string(submit), "h3routermember")
	require.Equal(t, 200, replayed.Code, replayed.Body.String())
	require.Contains(t, replayed.Body.String(), quote.TaskID)
	require.Contains(t, replayed.Body.String(), `"replayed":true`)
	require.Equal(t, 1, invokes)
	retained := f.task(t, quote.TaskID)
	require.Equal(t, original.PrivateData.FundingRequestId, retained.PrivateData.FundingRequestId)
	require.Equal(t, original.Quota, retained.Quota)
	require.NoError(t, f.db.Model(&model.WalletFundingRequest{}).Count(&funded).Error)
	require.EqualValues(t, 1, funded)
}
