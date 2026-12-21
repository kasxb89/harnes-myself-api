package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/ycapi"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMediaGenerationReviewedSchedulerSelectsThenPinsExactHead(t *testing.T) {
	c, ok := ycapi.LookupMediaContract("ycapi-muse-image")
	require.True(t, ok)
	lane := c.NativeID + "@reviewed:head"
	discovery := map[string]any{"effective_total_rmb": 0.05, "max_effective_total_rmb": 0.32, "required_freeze_rmb": 0.32, "billing_mode": "fixed_amount", "channels": []any{map[string]any{"lane": lane, "is_delivery_head": true}, map[string]any{"lane": c.NativeID + "@other:expensive", "is_delivery_head": false}}}
	selected, err := mediaGenerationSchedulerLane(c, discovery)
	require.NoError(t, err)
	assert.Equal(t, lane, selected)
	_, err = mediaGenerationVendorQuote(discovery, selected, "7.2")
	require.Error(t, err, "the discovery union maximum is never the selected-lane reservation")
	pinned := map[string]any{"model": c.NativeID, "modality": c.Kind, "effective_total_rmb": 0.05, "max_effective_total_rmb": 0.05, "required_freeze_rmb": 0.05, "billing_mode": "fixed_amount", "channels": []any{map[string]any{"lane": lane, "is_delivery_head": true}}}
	require.NoError(t, mediaGenerationVerifyPinnedEstimate(c, selected, pinned))
	cost, err := mediaGenerationVendorQuote(pinned, selected, "7.2")
	require.NoError(t, err)
	assert.Equal(t, "0.05", cost.MaximumCredits)
	assert.Equal(t, MediaGenerationDigest(pinned), cost.QuoteSHA256)
	for name, mutate := range map[string]func(map[string]any){
		"wrong-model": func(e map[string]any) { e["model"] = "another-model" },
		"wrong-kind":  func(e map[string]any) { e["modality"] = "video" },
		"two-heads": func(e map[string]any) {
			e["channels"] = []any{map[string]any{"lane": lane, "is_delivery_head": true}, map[string]any{"lane": c.NativeID + "@other:lane", "is_delivery_head": true}}
		},
		"wrong-model-prefix": func(e map[string]any) {
			e["channels"] = []any{map[string]any{"lane": "other-model@reviewed:head", "is_delivery_head": true}}
		},
		"no-head": func(e map[string]any) { e["channels"] = []any{} },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := maps.Clone(pinned)
			mutate(invalid)
			_, err := mediaGenerationSchedulerLane(c, invalid)
			require.Error(t, err)
		})
	}
	require.Error(t, mediaGenerationVerifyPinnedEstimate(c, c.NativeID+"@unexpected:lane", pinned))
}

func TestMediaGenerationAvatarEstimateUsesMeasuredAudioWithoutChangingNative(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-avatar")
	require.True(t, ok)
	for _, quality := range []string{"std", "pro"} {
		for _, seconds := range []float64{2, 29.875, 30, 300} {
			t.Run(fmt.Sprintf("%s-%g", quality, seconds), func(t *testing.T) {
				params := map[string]any{"mode": "avatar", "quality": quality, "count": float64(1),
					"images": []string{"https://media.invalid/original-image.png"},
					"audios": []string{"https://media.invalid/original-audio.wav"}}
				bindings := map[string][]model.MediaGenerationAsset{
					"images": {{Kind: "image", SHA256: strings.Repeat("a", 64)}},
					"audios": {{Kind: "audio", DurationSeconds: seconds, SHA256: strings.Repeat("b", 64)}},
				}
				facts := map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": seconds}
				request := MediaGenerationRequest{ClientOperationID: "original-avatar-operation", Model: contract.ID,
					Intent: ycapi.MediaIntentTransform, Parameters: map[string]any{"mode": "avatar", "quality": quality, "count": float64(1)},
					Assets: map[string][]string{"images": {"original-image-id"}, "audios": {"original-audio-id"}}}
				before := MediaGenerationDigest([]any{request, params, bindings, facts})
				estimate, err := mediaGenerationEstimateParameters(contract, params, bindings, facts)
				require.NoError(t, err)
				assert.Equal(t, seconds, estimate["duration"], "the free price API receives measured audio length, never its 5s default or rounded length")
				assert.NotContains(t, params, "duration", "the extra metering coordinate is not a generation parameter")
				assert.Equal(t, before, MediaGenerationDigest([]any{request, params, bindings, facts}), "original UUID, parameters and ordered materials remain frozen")
				require.NoError(t, validateMediaGenerationQuoteSemantics(contract, params, map[string]any{"price_basis": map[string]any{"output_duration_sec": seconds}}, facts))
				for _, quoted := range []any{nil, float64(5), float64(15)} {
					require.Error(t, validateMediaGenerationQuoteSemantics(contract, params, map[string]any{"price_basis": map[string]any{"output_duration_sec": quoted}}, facts), "the hint cannot replace supplier confirmation of the actual length")
				}
			})
		}
	}

	params := map[string]any{"mode": "avatar", "quality": "std", "count": float64(1)}
	for _, tc := range []struct {
		name     string
		bindings map[string][]model.MediaGenerationAsset
		facts    map[string]any
	}{
		{"missing-source", nil, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(30)}},
		{"two-audios", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: 15}, {Kind: "audio", DurationSeconds: 15}}}, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(30)}},
		{"source-mismatch", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: 15}}}, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(30)}},
		{"zero-audio", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: 0}}}, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(0)}},
		{"negative-audio", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: -1}}}, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(-1)}},
		{"unbounded-audio", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: common.MaxTaskDurationSeconds + 1}}}, map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(common.MaxTaskDurationSeconds + 1)}},
		{"video-present", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: 30}}, "videos": {{Kind: "video", DurationSeconds: 30}}}, map[string]any{"input_video_seconds": float64(30), "input_audio_seconds": float64(30)}},
		{"video-fact-mismatch", map[string][]model.MediaGenerationAsset{"audios": {{Kind: "audio", DurationSeconds: 30}}}, map[string]any{"input_video_seconds": float64(30), "input_audio_seconds": float64(30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mediaGenerationEstimateParameters(contract, params, tc.bindings, tc.facts)
			require.ErrorContains(t, err, "native parameters changed")
		})
	}
	for _, name := range []string{"ycapi-kling-lip-sync", "ycapi-seedance-2-5"} {
		t.Run(name+"-unchanged", func(t *testing.T) {
			other, ok := ycapi.LookupMediaContract(name)
			require.True(t, ok)
			original := map[string]any{"mode": "reference", "duration": "30", "audios": []string{"original-audio"}, "videos": []string{"video-first", "video-second"}}
			bindings := map[string][]model.MediaGenerationAsset{"videos": {{Kind: "video", DurationSeconds: 12}, {Kind: "video", DurationSeconds: 18}}, "audios": {{Kind: "audio", DurationSeconds: 15}}}
			before := MediaGenerationDigest([]any{original, bindings})
			estimate, err := mediaGenerationEstimateParameters(other, original, bindings, nil)
			require.NoError(t, err)
			assert.Equal(t, "30", estimate["duration"], "a caller-selected duration is not replaced by audio metering")
			assert.Equal(t, float64(30), estimate["video_total_duration_sec"], "existing summed video metering is unchanged")
			assert.Equal(t, before, MediaGenerationDigest([]any{original, bindings}))
		})
	}
}

func TestMediaGenerationSourceDurationQuoteRequiresMeasuredOutput(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-avatar")
	require.True(t, ok)
	for _, tc := range []struct {
		name         string
		params       map[string]any
		video, audio any
		quoted       any
		valid        bool
	}{
		{"audio30", nil, float64(0), float64(30), float64(30), true},
		{"video30-before-audio15", nil, float64(30), float64(15), "30", true},
		{"fractional-audio", nil, float64(0), 29.875, 29.875, true},
		{"explicit-duration-preserved", map[string]any{"duration": "15"}, float64(0), float64(30), float64(15), true},
		{"audio30-quoted15", nil, float64(0), float64(30), float64(15), false},
		{"audio30-default5", nil, float64(0), float64(30), float64(5), false},
		{"missing-output-proof", nil, float64(0), float64(30), nil, false},
		{"missing-source-proof", nil, float64(0), nil, float64(30), false},
		{"zero-source", nil, float64(0), float64(0), float64(5), false},
		{"negative-source", nil, float64(0), float64(-30), float64(30), false},
		{"unbounded-source", nil, float64(0), float64(common.MaxTaskDurationSeconds + 1), float64(30), false},
		{"fraction-is-not-rounded", nil, float64(0), 29.875, float64(30), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := map[string]any{"input_video_seconds": tc.video, "input_audio_seconds": tc.audio}
			before := MediaGenerationDigest([]any{tc.params, facts})
			err := validateMediaGenerationQuoteSemantics(contract, tc.params, map[string]any{"price_basis": map[string]any{"output_duration_sec": tc.quoted}}, facts)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "native parameters changed")
			}
			assert.Equal(t, before, MediaGenerationDigest([]any{tc.params, facts}), "validation never invents a duration or alters measured facts")
		})
	}
}

func TestMediaGenerationSourceDurationCachedProofAndAcceptedReceipt(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-avatar")
	require.True(t, ok)
	params := map[string]any{"mode": "avatar", "quality": "std", "count": float64(1),
		"images": []string{"https://assets.token6688.com/sha256/" + strings.Repeat("1", 64) + ".png"},
		"audios": []string{"https://assets.token6688.com/sha256/" + strings.Repeat("2", 64) + ".wav"}}
	request := MediaGenerationRequest{ClientOperationID: "source-duration-original-operation", Model: contract.ID,
		Intent: ycapi.MediaIntentTransform, Parameters: map[string]any{"mode": "avatar", "quality": "std", "count": float64(1)},
		Assets: map[string][]string{"images": {"original-image-asset"}, "audios": {"original-audio-asset"}}}
	frozen := MediaGenerationFrozen{Request: request, Parameters: params,
		Facts:   map[string]any{"input_video_seconds": float64(0), "input_audio_seconds": float64(30), "seconds": float64(30)},
		CostCNY: "1", QuotedOutputSeconds: "30"}
	rawParams, err := common.Marshal(params)
	require.NoError(t, err)
	quote := model.MediaGenerationQuote{Model: contract.ID, ClientOpID: request.ClientOperationID, RequestSHA256: MediaGenerationRequestDigest(request),
		SupplierLane: "synthetic-original-lane", CostCNY: "1", RetailCNY: "2", NativeParamsJSON: model.LongText(rawParams)}
	frozen.NativeSpecificationSHA256 = mediaGenerationNativeSpecificationSHA(contract, quote.SupplierLane, params, frozen.Facts, frozen.CostCNY, frozen.QuotedOutputSeconds)
	require.NoError(t, validateMediaGenerationFrozenSemantics(&quote, contract, frozen))
	for _, proof := range []string{"", "5", "15", "29.999"} {
		t.Run("cached-proof-"+proof, func(t *testing.T) {
			old := frozen
			old.QuotedOutputSeconds = proof
			old.NativeSpecificationSHA256 = mediaGenerationNativeSpecificationSHA(contract, quote.SupplierLane, params, old.Facts, old.CostCNY, proof)
			require.ErrorContains(t, validateMediaGenerationFrozenSemantics(&quote, contract, old), "quote_changed", "old unaccepted evidence cannot authorize a new task")
		})
	}
	tampered := frozen
	tampered.QuotedOutputSeconds = "15"
	require.ErrorContains(t, validateMediaGenerationFrozenSemantics(&quote, contract, tampered), "quote_changed", "the private proof is bound by the existing specification digest")
	legacy := frozen
	legacy.QuotedOutputSeconds = ""
	legacy.NativeSpecificationSHA256 = mediaGenerationNativeSpecificationSHA(contract, quote.SupplierLane, params, legacy.Facts, legacy.CostCNY, "")
	assert.Equal(t, MediaGenerationDigest([]any{"native-quote-semantics-v1", mediaGenerationContractSHA(contract), quote.SupplierLane, params, legacy.Facts, legacy.CostCNY}), legacy.NativeSpecificationSHA256, "empty proof preserves historical digest bytes")
	raw, err := common.Marshal(legacy)
	require.NoError(t, err)
	quote.TaskID, quote.UsageFactsJSON = "original-accepted-task", model.LongText(raw)
	reply, err := MediaGenerationQuoteProjection(&quote)
	require.NoError(t, err, "accepted receipt projection does not apply new unaccepted quote gates")
	assert.Equal(t, "accepted", reply.OperationState)
	assert.Equal(t, request.ClientOperationID, reply.ClientOperationID)
	assert.Equal(t, request.Assets, reply.Assets)
	assert.Equal(t, "2", reply.RetailCNY)
	public, err := common.Marshal(reply)
	require.NoError(t, err)
	assert.NotContains(t, string(public), "quoted_output_duration_sec")
}

func TestMediaGenerationRetainedActualAudio30QuoteProjection(t *testing.T) {
	output := os.Getenv("YC_AUDIO30_ACTUAL_GO_OUTPUT")
	if output == "" {
		t.Skip("Root supplies a new output path for this scope's retained free HTTP evidence")
	}
	const requestID = "91181573-d922-4413-bf98-ff915cdd0e8f"
	const directory = "/Users/kasxbls/Documents/新科技/output/diagnostics/yc-six-parameter-audio30-20261220-91181573"
	require.Equal(t, directory, filepath.Dir(output))
	require.True(t, strings.HasPrefix(filepath.Base(output), "ACTUAL-GO-AUDIO30-") && strings.HasSuffix(output, ".json"))
	inputs := map[string]string{
		"FREE-AUDIO30-HTTP-R01.jsonl":            "bb9718207f1f4f450d71ad80dc8013e8c69ccf8442d7f139d9d3ae9829b10c81",
		"FREE-AUDIO30-QUOTE-PLAN-R01.json":       "4490407f337ed6484d0678e625ae76980d174f505b9483d14f5abc54f5593cee",
		"CURRENT-NINE-POLICY-INVENTORY-R01.json": "c69dd9815456c4c4684959303bd24089dc3441125bc1b5d4a7187d575fedd4ba",
		"QUOTE-OWNED-ASSET-MANIFEST-R01.json":    "8a8ddd9727b0878aea956dd08006689d48cc7da01a3c59bc6a39954ae847de1d",
	}
	retained := map[string][]byte{}
	for name, expected := range inputs {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		require.NoError(t, err)
		require.True(t, info.Mode().IsRegular() && info.Size() > 0 && info.Size() < 2<<20)
		real, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		require.Equal(t, path, real)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, expected, fmt.Sprintf("%x", sha256.Sum256(raw)), name)
		retained[name] = raw
	}
	var plan struct {
		RequestID string           `json:"request_id"`
		Rows      []map[string]any `json:"rows"`
	}
	require.NoError(t, common.Unmarshal(retained["FREE-AUDIO30-QUOTE-PLAN-R01.json"], &plan))
	require.Equal(t, requestID, plan.RequestID)
	require.Len(t, plan.Rows, 8)
	var inventory struct {
		RequestID string `json:"request_id"`
		Data      struct {
			Published map[string]model.PublishedModelConfiguration `json:"published"`
			Options   map[string]string                            `json:"options"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(retained["CURRENT-NINE-POLICY-INVENTORY-R01.json"], &inventory))
	require.Equal(t, requestID, inventory.RequestID)
	for _, key := range []string{"QuotaPerUnit", "USDExchangeRate", "console_setting.usd_exchange_rate", "GroupGroupRatio", "group_ratio_setting.group_group_ratio"} {
		require.NotContains(t, inventory.Data.Options, key, "this capture uses the normal source defaults and no special group-pair override")
	}
	for _, key := range []string{"GroupRatio", "group_ratio_setting.group_ratio"} {
		var groups map[string]float64
		require.NoError(t, common.UnmarshalJsonStr(inventory.Data.Options[key], &groups))
		require.Equal(t, float64(1), groups["product"])
	}
	require.Equal(t, float64(500000), common.QuotaPerUnit)
	require.Equal(t, 7.3, operation_setting.USDExchangeRate)
	type exchange struct {
		Kind, State, Path, Asset, URL string
		OperationID                   string         `json:"operation_id"`
		Request                       map[string]any `json:"request"`
		RequestSHA256                 string         `json:"request_sha256"`
		Ordinal                       int
		At                            float64
		Response                      struct {
			HTTPStatus   int            `json:"http_status"`
			Body         map[string]any `json:"body"`
			BodySHA256   string         `json:"body_sha256"`
			BodyRedacted bool           `json:"body_redacted_credentials"`
		} `json:"response"`
		SourceSHA256        string         `json:"source_sha256"`
		SourceBytes         int64          `json:"source_bytes"`
		Counts              map[string]int `json:"counts"`
		GenerationSubmitted int            `json:"generation_submissions"`
	}
	byOperation := map[string][]exchange{}
	ready := map[string]exchange{}
	counts, ordinals := map[string]int{}, map[string]map[int]bool{}
	var balance map[string]any
	var final exchange
	for line := range strings.SplitSeq(strings.TrimSpace(string(retained["FREE-AUDIO30-HTTP-R01.jsonl"])), "\n") {
		var row exchange
		require.NoError(t, common.UnmarshalJsonStr(line, &row))
		if row.Kind != "" {
			require.Equal(t, "RECEIVED", row.State)
			paths := map[string]string{"upload": "/v1/files", "estimate": "/v1/pricing-estimate", "dry_run": "/api/v1/model-runtime/dry-run", "balance": "/v1/skills/balance"}
			require.Contains(t, paths, row.Kind)
			require.Equal(t, paths[row.Kind], row.Path)
			require.NotNil(t, row.Response.Body)
			require.Regexp(t, "^[0-9a-f]{64}$", row.Response.BodySHA256)
			if ordinals[row.Kind] == nil {
				ordinals[row.Kind] = map[int]bool{}
			}
			require.Positive(t, row.Ordinal)
			require.False(t, ordinals[row.Kind][row.Ordinal], "each original HTTP receipt occurs once")
			ordinals[row.Kind][row.Ordinal] = true
			counts[row.Kind]++
			if row.Request != nil {
				require.Equal(t, row.RequestSHA256, MediaGenerationDigest(row.Request), "the original canonical request bytes are revalidated")
			}
			if row.Kind == "balance" {
				require.Equal(t, 200, row.Response.HTTPStatus)
				balance = row.Response.Body
			} else {
				byOperation[row.OperationID] = append(byOperation[row.OperationID], row)
			}
		}
		if row.State == "OWNED_UPLOAD_READY" {
			require.NotContains(t, ready, row.Asset)
			require.True(t, validMediaNativeAssetURL(row.URL))
			ready[row.Asset] = row
		}
		if row.State == "FINISHED" {
			final = row
		}
	}
	require.Equal(t, map[string]int{"upload": 3, "estimate": 13, "dry_run": 5, "balance": 1}, counts)
	require.Len(t, ready, 3)
	for kind, count := range counts {
		require.Equal(t, count, final.Counts[kind])
	}
	for _, kind := range []string{"invoke", "task", "paid", "retry"} {
		require.Zero(t, final.Counts[kind])
	}
	require.Equal(t, "FINISHED", final.State)
	require.Zero(t, final.GenerationSubmitted)
	perUSD, err := mediaGenerationVendorRate(balance)
	require.NoError(t, err)
	var assetManifest struct {
		Assets []struct {
			Path, SHA256 string
			Bytes        int64
			Probe        struct {
				Streams []struct {
					Width, Height int
				} `json:"streams"`
				Format struct{ Duration string } `json:"format"`
			} `json:"probe"`
		} `json:"assets"`
	}
	require.NoError(t, common.Unmarshal(retained["QUOTE-OWNED-ASSET-MANIFEST-R01.json"], &assetManifest))
	metadata, assetIDs := map[string]ycapi.MediaAssetMetadata{}, map[string]string{}
	for _, asset := range assetManifest.Assets {
		name := filepath.Base(asset.Path)
		upload, ok := ready[name]
		require.True(t, ok)
		require.Equal(t, asset.SHA256, upload.SourceSHA256)
		require.Equal(t, asset.Bytes, upload.SourceBytes)
		meta := ycapi.MediaAssetMetadata{Bytes: asset.Bytes}
		switch name {
		case "audio30.wav":
			meta.Kind, meta.MIMEType, meta.Format = "audio", "audio/wav", "wav"
		case "video30.mp4":
			meta.Kind, meta.MIMEType, meta.Format = "video", "video/mp4", "mp4"
		case "image.png":
			meta.Kind, meta.MIMEType, meta.Format = "image", "image/png", "png"
		default:
			t.Fatalf("unexpected owned asset %q", name)
		}
		_, digest, valid := mediaNativeAssetIdentity(upload.URL, meta.MIMEType)
		require.True(t, valid)
		require.Equal(t, asset.SHA256, digest)
		require.Len(t, byOperation[upload.OperationID], 1)
		originalUpload := byOperation[upload.OperationID][0]
		require.Equal(t, "upload", originalUpload.Kind)
		require.Equal(t, 201, originalUpload.Response.HTTPStatus)
		require.Equal(t, upload.URL, originalUpload.Response.Body["url"])
		require.Equal(t, meta.MIMEType, originalUpload.Response.Body["content_type"])
		require.Equal(t, float64(asset.Bytes), originalUpload.Response.Body["bytes"])
		if meta.Kind != "image" {
			seconds, err := decimal.NewFromString(asset.Probe.Format.Duration)
			require.NoError(t, err)
			require.True(t, seconds.Equal(decimal.NewFromInt(30)))
			meta.DurationSeconds = seconds.InexactFloat64()
		}
		require.Len(t, asset.Probe.Streams, 1)
		meta.Width, meta.Height = asset.Probe.Streams[0].Width, asset.Probe.Streams[0].Height
		metadata[upload.URL], assetIDs[name] = meta, "ma2_"+upload.OperationID
	}
	quotes, blocked := []map[string]any{}, []map[string]any{}
	priced := 0
	seen := map[string]bool{}
	for _, row := range plan.Rows {
		original := maps.Clone(row)
		delete(original, "plan_sha256")
		require.Equal(t, row["plan_sha256"], MediaGenerationDigest(original))
		operation, modelID := row["operation_id"].(string), row["model"].(string)
		require.False(t, seen[operation])
		seen[operation] = true
		contract, ok := ycapi.LookupMediaContract(modelID)
		require.True(t, ok)
		params := maps.Clone(row["params"].(map[string]any))
		bindings, selectedMetadata := map[string][]string{}, map[string]ycapi.MediaAssetMetadata{}
		for field, raw := range row["asset_bindings"].(map[string]any) {
			urls := []string{}
			for _, value := range raw.([]any) {
				name := value.(string)
				upload, ok := ready[name]
				require.True(t, ok)
				urls = append(urls, upload.URL)
				bindings[field] = append(bindings[field], assetIDs[name])
				selectedMetadata[upload.URL] = metadata[upload.URL]
			}
			params[field] = urls
		}
		normalized, err := ycapi.ValidateMediaContractParamsFor(contract, params, selectedMetadata)
		require.NoError(t, err)
		intent := ycapi.MediaIntentTransform
		if normalized["mode"] == "reference" {
			intent = ycapi.MediaIntentReference
		}
		facts := mediaGenerationUsage(contract, normalized, selectedMetadata, intent)
		require.Equal(t, float64(30), facts["seconds"])
		exchanges := byOperation[operation]
		require.NotEmpty(t, exchanges)
		first := exchanges[0]
		require.Equal(t, "estimate", first.Kind)
		expectedRequest := map[string]any{"model": modelID, "modality": "video", "params": maps.Clone(params), "include_all_channels": true}
		if value, present := row["measured_video_total_duration_sec"]; present {
			expectedRequest["params"].(map[string]any)["video_total_duration_sec"] = value
		}
		require.Equal(t, MediaGenerationDigest(expectedRequest), MediaGenerationDigest(first.Request))
		evidence := map[string]any{"operation_id": operation, "model": contract.ID, "spec": row["spec"], "expected_output_seconds": row["expected_output_seconds"], "first_request_sha256": first.RequestSHA256,
			"first_recorded_original_http_body_sha256": first.Response.BodySHA256, "first_retained_decoded_body_sha256": MediaGenerationDigest(first.Response.Body)}
		semanticErr := validateMediaGenerationQuoteSemantics(contract, normalized, first.Response.Body, facts)
		if first.Response.HTTPStatus != 200 || semanticErr != nil {
			require.Len(t, exchanges, 1, "a blocked original never acquired another quote or dry-run")
			evidence["supplier_http_status"], evidence["price_basis"] = first.Response.HTTPStatus, first.Response.Body["price_basis"]
			if first.Response.HTTPStatus == 200 {
				require.Equal(t, "kling-avatar", modelID)
				require.ErrorContains(t, semanticErr, "native parameters changed")
				evidence["reason"] = "measured_output_duration_not_confirmed"
			} else {
				require.Equal(t, 422, first.Response.HTTPStatus)
				require.Equal(t, "flash-720p", row["spec"])
				evidence["reason"] = "upstream_rejected_exact_reference_selection"
			}
			blocked = append(blocked, evidence)
			continue
		}
		require.Len(t, exchanges, 3)
		pinned, dry := exchanges[1], exchanges[2]
		require.Equal(t, "estimate", pinned.Kind)
		require.Equal(t, "dry_run", dry.Kind)
		require.Equal(t, 200, pinned.Response.HTTPStatus)
		require.Equal(t, 200, dry.Response.HTTPStatus)
		require.True(t, dry.Response.BodyRedacted)
		lane, err := mediaGenerationSchedulerLane(contract, first.Response.Body)
		require.NoError(t, err)
		expectedRequest["pinned_lane_id"] = lane
		require.Equal(t, MediaGenerationDigest(expectedRequest), MediaGenerationDigest(pinned.Request))
		require.NoError(t, validateMediaGenerationQuoteSemantics(contract, normalized, pinned.Response.Body, facts))
		require.NoError(t, mediaGenerationVerifyPinnedEstimate(contract, lane, pinned.Response.Body))
		native, err := ycapi.BuildMediaRuntimeRequestFor(contract, normalized, lane, "free-validate-"+operation, intent)
		require.NoError(t, err)
		nativeWire, err := common.Marshal(native)
		require.NoError(t, err)
		var nativeObject map[string]any
		require.NoError(t, common.Unmarshal(nativeWire, &nativeObject))
		require.Equal(t, dry.Request, nativeObject, "all native fields and ordered assets must match; struct/map JSON key order is not a parameter difference")
		drySHA, dryErr := verifyMediaNativeDryRunResult(native, selectedMetadata, dry.Response.Body, contract)
		vendor, err := mediaGenerationVendorQuote(pinned.Response.Body, lane, perUSD)
		require.NoError(t, err)
		maximum, err := decimal.NewFromString(vendor.MaximumCredits)
		require.NoError(t, err)
		facts["vendor_credits"] = maximum.InexactFloat64()
		record := inventory.Data.Published[contract.ID]
		require.Equal(t, contract.ID, record.Definition.ModelName)
		expression, ok := record.Definition.Pricing["billing_setting.billing_expr"].(string)
		require.True(t, ok)
		batch, err := mediaGenerationBatchUsage(record.Definition, contract, normalized, facts, expression)
		require.NoError(t, err)
		policy, quota, retail, err := buildMediaGenerationStrictMargin(expression, facts, 1, vendor)
		require.NoError(t, err)
		priced++
		evidence["reserve_quota"], evidence["retail_cny"], evidence["strict_policy"] = quota, retail.String(), policy.Policy
		evidence["supplier_maximum_credits"], evidence["supplier_credit_per_usd"] = vendor.MaximumCredits, vendor.PerUSD
		evidence["pinned_request_sha256"], evidence["pinned_recorded_original_http_body_sha256"] = pinned.RequestSHA256, pinned.Response.BodySHA256
		evidence["pinned_retained_decoded_body_sha256"], evidence["dry_run_request_sha256"] = MediaGenerationDigest(pinned.Response.Body), dry.RequestSHA256
		evidence["dry_run_recorded_original_http_body_sha256"], evidence["dry_run_retained_redacted_body_sha256"] = dry.Response.BodySHA256, MediaGenerationDigest(dry.Response.Body)
		evidence["normal_native_struct_wire_sha256"], evidence["normal_native_request_object_sha256"] = fmt.Sprintf("%x", sha256.Sum256(nativeWire)), MediaGenerationDigest(nativeObject)
		if dryErr != nil {
			require.Equal(t, "kling-lip-sync", modelID)
			require.ErrorContains(t, dryErr, "native reference mapping changed")
			require.Equal(t, true, dry.Response.Body["reference_prep_skipped"])
			evidence["reason"], evidence["normal_dry_run_error"] = "reference_preparation_mapping_unconfirmed", dryErr.Error()
			evidence["price_evaluation_only"], evidence["admission_ready"] = true, false
			evidence["boundary"] = "The exact30 price is evaluable, but placeholder session/face IDs do not prove preservation of the original source video; no successful quote DTO is issued"
			blocked = append(blocked, evidence)
			continue
		}
		fx, err := decimal.NewFromString(policy.CNYPerUSD)
		require.NoError(t, err)
		rate, err := decimal.NewFromString(vendor.PerUSD)
		require.NoError(t, err)
		cost := maximum.Mul(fx).DivRound(rate, 24)
		request := MediaGenerationRequest{ClientOperationID: operation, Model: contract.ID, ModelVersion: record.Version, Intent: intent, Parameters: row["params"].(map[string]any), Assets: bindings}
		proof := ""
		if normalized["duration"] == nil && normalized["seconds"] == nil {
			seconds, err := mediaGenerationVideoOutputSeconds(normalized, facts)
			require.NoError(t, err)
			proof = seconds.String()
		}
		frozen := MediaGenerationFrozen{Request: request, Parameters: normalized, Facts: facts, CostCNY: cost.String(), DryRunSHA256: drySHA, StrictMargin: policy,
			VendorCost: vendor, Batch: batch, QuotedOutputSeconds: proof, RetailPolicySHA256: MediaGenerationDigest(policy), SupplierQuoteCount: 2,
			LaneSelectionSHA256: MediaGenerationDigest(first.Response.Body), NativeSpecificationSHA256: mediaGenerationNativeSpecificationSHA(contract, lane, normalized, facts, cost.String(), proof, vendor)}
		rawFrozen, err := common.Marshal(frozen)
		require.NoError(t, err)
		rawParams, err := common.Marshal(normalized)
		require.NoError(t, err)
		quote := model.MediaGenerationQuote{QuoteID: "mgq_" + operation, Model: contract.ID, ModelConfigVersion: record.Version, ClientOpID: operation, RequestSHA256: MediaGenerationRequestDigest(request),
			CostCNY: cost.String(), RetailCNY: retail.String(), ReserveQuota: int64(quota), SupplierLane: lane, PricingVersion: mediaGenerationStrictPricingVersion(policy),
			UsageFactsJSON: model.LongText(rawFrozen), NativeParamsJSON: model.LongText(rawParams), ExpiresAt: int64(pinned.At) + 120}
		require.NoError(t, validateMediaGenerationFrozenSemantics(&quote, contract, frozen))
		require.NoError(t, validateMediaGenerationVendorCost(frozen, expression))
		require.NoError(t, validateMediaGenerationStrictQuote(&quote, frozen, expression))
		projection, err := MediaGenerationQuoteProjection(&quote)
		require.NoError(t, err)
		evidence["quote_response"] = map[string]any{"success": true, "data": projection}
		evidence["request"], evidence["admission_ready"] = request, true
		evidence["verified_compiled_wire_sha256"] = drySHA
		quotes = append(quotes, evidence)
	}
	require.Equal(t, 5, priced)
	require.Len(t, quotes, 4)
	require.Len(t, blocked, 4)
	result := map[string]any{"request_id": requestID, "classification": "ACTUAL_GO_PURE_FUNCTIONS_OVER_RETAINED_REAL_FREE_HTTP_NOT_CONTINUOUS_CONTROLLER_OR_GENERATION",
		"input_file_sha256": inputs, "quotes": quotes, "blocked": blocked, "retained_original_http_counts": counts,
		"exact30_price_evaluations": priced, "admission_ready_count": len(quotes), "blocked_count": len(blocked),
		"new_http": 0, "new_uploads": 0, "new_quotes": 0, "generation_submissions": 0, "product_quote_DB_writes": 0, "funding_writes": 0,
		"pricing_basis": map[string]any{"using_group": "product", "group_ratio": 1, "vendor_credit_per_usd": perUSD, "quota_per_usd": common.QuotaPerUnit, "CNY_per_usd": operation_setting.USDExchangeRate,
			"FX_and_quota_basis": "normal source defaults; exact readonly options capture has no override", "product_points_rate": "not synthesized; released normal Host supplies its own current conversion"},
		"projection_scope":   "existing Go quote projection only; IDs are fixture projections, published configuration revision is not claimed as a live execution version, expiry derives from original free HTTP time",
		"body_hash_boundary": "original HTTP SHA values are retained runner receipts bound by whole immutable JSONL SHA; decoded-body SHAs are separate, dry-run credentials and balance amounts were redacted before export",
		"paid_qualification": false, "reference_preparation_qualified": false, "final_commit_binding": "Root binds this compiled-test output to its final normal source separately"}
	raw, err := common.Marshal(result)
	require.NoError(t, err)
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	defer file.Close()
	_, err = file.Write(raw)
	require.NoError(t, err)
	require.NoError(t, file.Sync())
	t.Logf("retained actual free evidence: four complete Go quote projections, one exact30 price-only mapping block, three other blockers; new HTTP/task/funding=0, output=%s", output)
}

func TestMediaGenerationRetainedAudio30BlockerQuoteProjection(t *testing.T) {
	output := os.Getenv("YC_AUDIO30_BLOCKERS_ACTUAL_GO_OUTPUT")
	if output == "" {
		t.Skip("Root explicitly enables this scope's retained free-HTTP projection")
	}
	const directory = "/Users/kasxbls/Documents/新科技/output/diagnostics/yc-audio30-blockers-20261220-205960a9"
	const requestID = "205960a9-08da-4617-8e62-258626574793"
	require.Equal(t, directory, filepath.Dir(output))
	require.True(t, strings.HasPrefix(filepath.Base(output), "ACTUAL-GO-AUDIO30-BLOCKERS-") && strings.HasSuffix(output, ".json"))
	inputs := map[string]string{
		"FREE-METER-ROUTE-HTTP-R01.jsonl":           "6fbd8fd95933c17522f901d548d095218e27f6e278954129e517e0829e86aa30",
		"FREE-QUOTE-MATRIX-HTTP-R01.jsonl":          "062008d8f9dfa40db2bca2704cb24d82aa134ef8153ee670f10ef5a5fcf78ae3",
		"FREE-FLASH-AFTER-KEY-ROUTE-HTTP-R01.jsonl": "10f302db2554663c0053ee36defec2cc78fc6d63eadf23ed110d66f7d3b3e22d",
		"FREE-FLASH-FINAL-ROUTE-HTTP-R01.jsonl":     "2dd5d338b73092f7b52d176c9884ba199ccd699e78c238f80988832058e2e765",
		"FREE-CREDIT-UNIT-HTTP-R01.jsonl":           "4a12dbcfe353b88cc8371e32d46e783cd2745e402196ba9a2f578e05c1d76cb9",
		"QUOTE-POLICY-INVENTORY-R01.json":           "8fb090cd138a824616da55f6fa7531174d72a5db47396d03ecc49a1640b9dfa8",
		"OWNED-ASSET-PROVENANCE-R01.json":           "2b203de8badae42ec7a1d89b21236bcaf3c274164f4917e7ea9fee9bbebcdde8",
	}
	retained := map[string][]byte{}
	for name, expected := range inputs {
		path := filepath.Join(directory, name)
		info, err := os.Lstat(path)
		require.NoError(t, err)
		require.True(t, info.Mode().IsRegular() && info.Size() > 0 && info.Size() < 2<<20)
		real, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		require.Equal(t, path, real)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, expected, fmt.Sprintf("%x", sha256.Sum256(raw)), name)
		retained[name] = raw
	}
	var inventory struct {
		RequestID string `json:"request_id"`
		Data      struct {
			Published map[string]model.PublishedModelConfiguration `json:"published"`
			Options   map[string]string                            `json:"options"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(retained["QUOTE-POLICY-INVENTORY-R01.json"], &inventory))
	require.Equal(t, requestID, inventory.RequestID)
	require.Len(t, inventory.Data.Published, 3)
	for _, key := range []string{"QuotaPerUnit", "USDExchangeRate", "console_setting.usd_exchange_rate", "GroupGroupRatio", "group_ratio_setting.group_group_ratio"} {
		require.NotContains(t, inventory.Data.Options, key)
	}
	for _, key := range []string{"GroupRatio", "group_ratio_setting.group_ratio"} {
		var groups map[string]float64
		require.NoError(t, common.UnmarshalJsonStr(inventory.Data.Options[key], &groups))
		require.Equal(t, float64(1), groups["product"])
	}
	require.Equal(t, float64(500000), common.QuotaPerUnit)
	require.Equal(t, 7.3, operation_setting.USDExchangeRate)
	type exchange struct {
		Kind, State, Method, Path string
		OperationID               string         `json:"operation_id"`
		Ordinal                   int            `json:"ordinal"`
		Request                   map[string]any `json:"request"`
		RequestSHA256             string         `json:"request_sha256"`
		At                        float64
		Response                  struct {
			Status        int            `json:"status"`
			Body          map[string]any `json:"body"`
			RawBodySHA256 string         `json:"raw_body_sha256"`
		} `json:"response"`
		Counts                map[string]int `json:"counts"`
		GenerationSubmissions int            `json:"generation_submissions"`
	}
	byFile, counts := map[string][]exchange{}, map[string]map[string]int{}
	var balance map[string]any
	for _, name := range []string{"FREE-METER-ROUTE-HTTP-R01.jsonl", "FREE-QUOTE-MATRIX-HTTP-R01.jsonl", "FREE-FLASH-AFTER-KEY-ROUTE-HTTP-R01.jsonl", "FREE-FLASH-FINAL-ROUTE-HTTP-R01.jsonl", "FREE-CREDIT-UNIT-HTTP-R01.jsonl"} {
		sent, received, actual := map[string]string{}, map[string]bool{}, map[string]int{}
		var final exchange
		for line := range strings.SplitSeq(strings.TrimSpace(string(retained[name])), "\n") {
			var row exchange
			require.NoError(t, common.UnmarshalJsonStr(line, &row))
			if row.State == "FINISHED" {
				final = row
				continue
			}
			if row.State == "READY" || row.State == "CASE_OBSERVED" || row.State == "ESTIMATE_REJECTED" {
				require.Empty(t, row.Kind)
				require.Empty(t, row.Method)
				continue
			}
			kind := row.Kind
			if kind == "" {
				kind = row.Method
			}
			key := fmt.Sprintf("%s/%d", kind, row.Ordinal)
			if row.State == "SENDING" {
				require.NotContains(t, sent, key)
				sent[key] = row.RequestSHA256
				continue
			}
			require.Equal(t, "RECEIVED", row.State)
			require.False(t, received[key], "one retained receipt per original HTTP")
			received[key] = true
			if row.Request != nil {
				require.Equal(t, row.RequestSHA256, MediaGenerationDigest(row.Request))
				require.Equal(t, row.RequestSHA256, sent[key])
			}
			require.Regexp(t, "^[0-9a-f]{64}$", row.Response.RawBodySHA256)
			require.NotNil(t, row.Response.Body)
			counter := kind
			if counter == "estimate" {
				counter = "pricing_estimate"
			}
			actual[counter]++
			byFile[name] = append(byFile[name], row)
			if row.Method == "GET" {
				require.Equal(t, "/v1/skills/balance", row.Path)
				require.Equal(t, 200, row.Response.Status)
				balance = row.Response.Body
			}
		}
		require.Equal(t, "FINISHED", final.State)
		for kind, count := range actual {
			require.Equal(t, count, final.Counts[kind], name+":"+kind)
		}
		for _, kind := range []string{"generation", "invoke", "paid", "retry"} {
			require.Zero(t, final.Counts[kind])
		}
		require.Zero(t, final.GenerationSubmissions)
		counts[name] = actual
	}
	require.Equal(t, map[string]int{"batch": 1, "pricing_estimate": 2, "dry_run": 2}, counts["FREE-METER-ROUTE-HTTP-R01.jsonl"])
	require.Equal(t, map[string]int{"pricing_estimate": 9, "dry_run": 4}, counts["FREE-QUOTE-MATRIX-HTTP-R01.jsonl"])
	require.Equal(t, map[string]int{"pricing_estimate": 4, "dry_run": 2}, counts["FREE-FLASH-AFTER-KEY-ROUTE-HTTP-R01.jsonl"])
	require.Equal(t, map[string]int{"pricing_estimate": 4, "dry_run": 2}, counts["FREE-FLASH-FINAL-ROUTE-HTTP-R01.jsonl"])
	require.Equal(t, map[string]int{"GET": 1}, counts["FREE-CREDIT-UNIT-HTTP-R01.jsonl"])
	perUSD, err := mediaGenerationVendorRate(balance)
	require.NoError(t, err)
	require.Equal(t, "7.2", perUSD)
	var provenance struct {
		RequestID string `json:"request_id"`
		Assets    []struct {
			Path, SHA256 string
			Bytes        int64
			Probe        struct {
				Streams []struct{ Width, Height int }
				Format  struct{ Duration string }
			}
		}
		Ready []struct {
			Asset, State, URL string
			OperationID       string `json:"operation_id"`
			SourceSHA256      string `json:"source_sha256"`
			SourceBytes       int64  `json:"source_bytes"`
		} `json:"owned_upload_ready"`
	}
	require.NoError(t, common.Unmarshal(retained["OWNED-ASSET-PROVENANCE-R01.json"], &provenance))
	require.Equal(t, requestID, provenance.RequestID)
	require.Len(t, provenance.Assets, 3)
	require.Len(t, provenance.Ready, 3)
	metadata, assets := map[string]ycapi.MediaAssetMetadata{}, map[string]model.MediaGenerationAsset{}
	for _, original := range provenance.Assets {
		name := filepath.Base(original.Path)
		for _, ready := range provenance.Ready {
			if ready.Asset != name {
				continue
			}
			require.Equal(t, "OWNED_UPLOAD_READY", ready.State)
			require.Equal(t, original.SHA256, ready.SourceSHA256)
			require.Equal(t, original.Bytes, ready.SourceBytes)
			meta := ycapi.MediaAssetMetadata{Bytes: original.Bytes}
			switch name {
			case "audio30.wav":
				meta.Kind, meta.MIMEType, meta.Format = "audio", "audio/wav", "wav"
			case "video30.mp4":
				meta.Kind, meta.MIMEType, meta.Format = "video", "video/mp4", "mp4"
			case "image.png":
				meta.Kind, meta.MIMEType, meta.Format = "image", "image/png", "png"
			default:
				t.Fatalf("unexpected owned asset %q", name)
			}
			_, digest, valid := mediaNativeAssetIdentity(ready.URL, meta.MIMEType)
			require.True(t, valid)
			require.Equal(t, original.SHA256, digest)
			if meta.Kind != "image" {
				seconds, err := decimal.NewFromString(original.Probe.Format.Duration)
				require.NoError(t, err)
				require.True(t, seconds.Equal(decimal.NewFromInt(30)))
				meta.DurationSeconds = seconds.InexactFloat64()
			}
			require.Len(t, original.Probe.Streams, 1)
			meta.Width, meta.Height = original.Probe.Streams[0].Width, original.Probe.Streams[0].Height
			metadata[ready.URL] = meta
			assets[ready.URL] = model.MediaGenerationAsset{ID: "ma2_" + ready.OperationID, Kind: meta.Kind, DurationSeconds: meta.DurationSeconds}
		}
	}
	require.Len(t, metadata, 3)
	type sample struct {
		Name                           string
		Discovery, Pinned, Dry, Native exchange
	}
	samples := []sample{}
	meter := byFile["FREE-METER-ROUTE-HTTP-R01.jsonl"]
	batch := meter[0]
	require.Equal(t, "batch", batch.Kind)
	batchResults := batch.Response.Body["results"].([]any)
	require.Len(t, batchResults, 5)
	for index, operation := range []string{"bc9e6c43-148c-4d6e-90e9-86683ce7b9ff", "a32a92c8-0f45-41a2-8448-6c11d4daf2a7"} {
		var dry, original exchange
		for _, row := range byFile["FREE-QUOTE-MATRIX-HTTP-R01.jsonl"] {
			if row.OperationID == operation {
				if row.Kind == "dry_run" {
					dry = row
				} else if row.Request["pinned_lane_id"] == nil {
					original = row
				}
			}
		}
		discovery := batch
		discovery.Response.Body = batchResults[index+2].(map[string]any)["estimate"].(map[string]any)
		samples = append(samples, sample{Name: fmt.Sprintf("avatar-%s", dry.Request["params"].(map[string]any)["quality"]), Discovery: discovery, Pinned: meter[index+1], Dry: dry, Native: original})
	}
	flash := byFile["FREE-FLASH-FINAL-ROUTE-HTTP-R01.jsonl"]
	require.Len(t, flash, 6)
	for index := 0; index < 6; index += 3 {
		samples = append(samples, sample{Name: "flash-" + flash[index].Request["params"].(map[string]any)["resolution"].(string), Discovery: flash[index], Pinned: flash[index+1], Dry: flash[index+2], Native: flash[index]})
	}
	lip := byFile["FREE-QUOTE-MATRIX-HTTP-R01.jsonl"]
	for _, row := range lip {
		if row.Kind == "dry_run" && row.Request["model_id"] == "kling-lip-sync" {
			var discovery, pinned exchange
			for _, estimate := range lip {
				if estimate.Kind == "estimate" && estimate.OperationID == row.OperationID {
					if estimate.Request["pinned_lane_id"] == nil {
						discovery = estimate
					} else if estimate.Request["pinned_lane_id"] == row.Request["lane_id"] {
						pinned = estimate
					}
				}
			}
			samples = append(samples, sample{Name: row.Request["lane_id"].(string), Discovery: discovery, Pinned: pinned, Dry: row, Native: discovery})
		}
	}
	require.Len(t, samples, 6)
	quotes, blocked, negatives, mappingFailures := []map[string]any{}, []map[string]any{}, []map[string]any{}, []map[string]any{}
	for _, sample := range samples {
		modelID := sample.Dry.Request["model_id"].(string)
		contract, ok := ycapi.LookupMediaContract(modelID)
		require.True(t, ok)
		params := maps.Clone(sample.Dry.Request["params"].(map[string]any))
		userParams := maps.Clone(params)
		bindings, selectedMetadata := map[string][]model.MediaGenerationAsset{}, map[string]ycapi.MediaAssetMetadata{}
		assetIDs := map[string][]string{}
		for _, field := range []string{"images", "audios", "videos"} {
			delete(userParams, field)
			if values, present := params[field].([]any); present {
				for _, value := range values {
					url := value.(string)
					require.Contains(t, metadata, url)
					selectedMetadata[url] = metadata[url]
					bindings[field] = append(bindings[field], assets[url])
					assetIDs[field] = append(assetIDs[field], assets[url].ID)
				}
			}
		}
		normalized, err := ycapi.ValidateMediaContractParamsFor(contract, params, selectedMetadata)
		require.NoError(t, err, sample.Name)
		intent := ycapi.MediaIntentTransform
		if normalized["mode"] == "reference" {
			intent = ycapi.MediaIntentReference
		}
		facts := mediaGenerationUsage(contract, normalized, selectedMetadata, intent)
		require.Equal(t, float64(30), facts["seconds"])
		before := MediaGenerationDigest(normalized)
		if sample.Name == "flash-720p" {
			previous := byFile["FREE-FLASH-AFTER-KEY-ROUTE-HTTP-R01.jsonl"][5]
			require.Equal(t, "seedance-2-5@TPFL:default", previous.Request["lane_id"])
			previousNative, err := ycapi.BuildMediaRuntimeRequestFor(contract, normalized, previous.Request["lane_id"].(string), previous.Request["client_request_id"].(string), intent)
			require.NoError(t, err)
			_, err = verifyMediaNativeDryRunResult(previousNative, selectedMetadata, previous.Response.Body, contract)
			require.ErrorContains(t, err, "native reference mapping changed")
			mappingFailures = append(mappingFailures, map[string]any{"operation_id": previous.OperationID, "lane": previous.Request["lane_id"], "reason": "native reference mapping changed", "original_http_body_sha256": previous.Response.RawBodySHA256, "retained_decoded_body_sha256": MediaGenerationDigest(previous.Response.Body), "retained_without_rewrite": true})
		}
		estimateParams, err := mediaGenerationEstimateParameters(contract, normalized, bindings, facts)
		require.NoError(t, err)
		require.Equal(t, before, MediaGenerationDigest(normalized))
		require.Equal(t, MediaGenerationDigest(estimateParams), MediaGenerationDigest(sample.Pinned.Request["params"]))
		lane, err := mediaGenerationSchedulerLane(contract, sample.Discovery.Response.Body)
		require.NoError(t, err)
		if modelID == "kling-lip-sync" {
			lane = sample.Pinned.Request["pinned_lane_id"].(string) // Both observed candidates remain mapping-blocked.
		}
		require.Equal(t, lane, sample.Pinned.Request["pinned_lane_id"])
		for _, exchange := range []exchange{sample.Pinned, sample.Dry} {
			require.Equal(t, 200, exchange.Response.Status)
		}
		require.NoError(t, validateMediaGenerationQuoteSemantics(contract, normalized, sample.Pinned.Response.Body, facts))
		require.NoError(t, mediaGenerationVerifyPinnedEstimate(contract, lane, sample.Pinned.Response.Body))
		native, err := ycapi.BuildMediaRuntimeRequestFor(contract, normalized, lane, sample.Dry.Request["client_request_id"].(string), intent)
		require.NoError(t, err)
		nativeWire, err := common.Marshal(native)
		require.NoError(t, err)
		var nativeObject map[string]any
		require.NoError(t, common.Unmarshal(nativeWire, &nativeObject))
		require.Equal(t, sample.Dry.Request, nativeObject)
		if modelID == "kling-avatar" {
			require.NotContains(t, native.Params, "duration")
			require.Equal(t, float64(30), estimateParams["duration"])
			require.ErrorContains(t, validateMediaGenerationQuoteSemantics(contract, normalized, sample.Native.Response.Body, facts), "native parameters changed")
			negative15 := batchResults[4].(map[string]any)["estimate"].(map[string]any)
			require.ErrorContains(t, validateMediaGenerationQuoteSemantics(contract, normalized, negative15, facts), "native parameters changed")
			negatives = append(negatives, map[string]any{"spec": sample.Name, "missing_duration_response_sha256": MediaGenerationDigest(sample.Native.Response.Body), "fifteen_second_response_sha256": MediaGenerationDigest(negative15), "reason": "measured30_output_not_confirmed"})
		}
		drySHA, dryErr := verifyMediaNativeDryRunResult(native, selectedMetadata, sample.Dry.Response.Body, contract)
		vendor, err := mediaGenerationVendorQuote(sample.Pinned.Response.Body, lane, perUSD)
		require.NoError(t, err)
		maximum, err := decimal.NewFromString(vendor.MaximumCredits)
		require.NoError(t, err)
		facts["vendor_credits"] = maximum.InexactFloat64()
		record := inventory.Data.Published[contract.ID]
		require.Equal(t, contract.ID, record.Definition.ModelName)
		expression := record.Definition.Pricing["billing_setting.billing_expr"].(string)
		batch, err := mediaGenerationBatchUsage(record.Definition, contract, normalized, facts, expression)
		require.NoError(t, err)
		policy, quota, retail, err := buildMediaGenerationStrictMargin(expression, facts, 1, vendor)
		require.NoError(t, err)
		evidence := map[string]any{"spec": sample.Name, "original_operation_id": sample.Dry.OperationID, "lane": lane, "supplier_maximum_credits": vendor.MaximumCredits,
			"supplier_credit_per_usd": perUSD, "retail_cny": retail.String(), "reserve_quota": quota, "strict_policy": policy.Policy,
			"pinned_request_sha256": sample.Pinned.RequestSHA256, "pinned_original_http_body_sha256": sample.Pinned.Response.RawBodySHA256, "pinned_retained_decoded_body_sha256": MediaGenerationDigest(sample.Pinned.Response.Body),
			"dry_request_sha256": sample.Dry.RequestSHA256, "dry_original_http_body_sha256": sample.Dry.Response.RawBodySHA256, "dry_retained_redacted_body_sha256": MediaGenerationDigest(sample.Dry.Response.Body),
			"normal_native_struct_wire_sha256": fmt.Sprintf("%x", sha256.Sum256(nativeWire)), "normal_native_object_sha256": MediaGenerationDigest(nativeObject), "estimate_parameters": estimateParams}
		if modelID == "kling-lip-sync" {
			require.ErrorContains(t, dryErr, "native reference mapping changed")
			require.Equal(t, true, sample.Dry.Response.Body["reference_prep_skipped"])
			evidence["price_evaluation_only"], evidence["admission_ready"], evidence["reason"] = true, false, "reference_preparation_mapping_unconfirmed"
			blocked = append(blocked, evidence)
			continue
		}
		require.NoError(t, dryErr, sample.Name)
		fx, err := decimal.NewFromString(policy.CNYPerUSD)
		require.NoError(t, err)
		rate, err := decimal.NewFromString(vendor.PerUSD)
		require.NoError(t, err)
		cost := maximum.Mul(fx).DivRound(rate, 24)
		request := MediaGenerationRequest{ClientOperationID: sample.Dry.OperationID, Model: contract.ID, ModelVersion: record.Version, Intent: intent, Parameters: userParams, Assets: assetIDs}
		requestSHA := MediaGenerationRequestDigest(request)
		proof := ""
		if normalized["duration"] == nil && normalized["seconds"] == nil {
			seconds, err := mediaGenerationVideoOutputSeconds(normalized, facts)
			require.NoError(t, err)
			proof = seconds.String()
		}
		frozen := MediaGenerationFrozen{Request: request, Parameters: normalized, Facts: facts, CostCNY: cost.String(), DryRunSHA256: drySHA, StrictMargin: policy, VendorCost: vendor, Batch: batch,
			QuotedOutputSeconds: proof, RetailPolicySHA256: MediaGenerationDigest(policy), SupplierQuoteCount: 2, LaneSelectionSHA256: MediaGenerationDigest(sample.Discovery.Response.Body),
			NativeSpecificationSHA256: mediaGenerationNativeSpecificationSHA(contract, lane, normalized, facts, cost.String(), proof, vendor)}
		rawFrozen, err := common.Marshal(frozen)
		require.NoError(t, err)
		rawParams, err := common.Marshal(normalized)
		require.NoError(t, err)
		quote := model.MediaGenerationQuote{QuoteID: "mgq_" + request.ClientOperationID, Model: contract.ID, ModelConfigVersion: record.Version, ClientOpID: request.ClientOperationID, RequestSHA256: requestSHA,
			CostCNY: cost.String(), RetailCNY: retail.String(), ReserveQuota: int64(quota), SupplierLane: lane, PricingVersion: mediaGenerationStrictPricingVersion(policy), UsageFactsJSON: model.LongText(rawFrozen), NativeParamsJSON: model.LongText(rawParams), ExpiresAt: int64(sample.Pinned.At) + 120}
		require.NoError(t, validateMediaGenerationFrozenSemantics(&quote, contract, frozen))
		require.NoError(t, validateMediaGenerationVendorCost(frozen, expression))
		require.NoError(t, validateMediaGenerationStrictQuote(&quote, frozen, expression))
		projection, err := MediaGenerationQuoteProjection(&quote)
		require.NoError(t, err)
		require.Equal(t, requestSHA, MediaGenerationRequestDigest(request))
		evidence["quote_response"], evidence["request"], evidence["admission_ready"] = map[string]any{"success": true, "data": projection}, request, true
		evidence["quoted_output_seconds"], evidence["verified_compiled_wire_sha256"] = proof, drySHA
		quotes = append(quotes, evidence)
	}
	require.Len(t, quotes, 4)
	require.Len(t, blocked, 2)
	require.Len(t, negatives, 2)
	require.Len(t, mappingFailures, 1)
	result := map[string]any{"request_id": requestID, "classification": "ACTUAL_GO_PURE_FUNCTIONS_OVER_RETAINED_REAL_FREE_HTTP_NOT_CONTINUOUS_CONTROLLER_OR_GENERATION", "input_file_sha256": inputs,
		"quotes": quotes, "blocked": blocked, "negative_duration_proofs": negatives, "retained_mapping_failures": mappingFailures, "retained_original_http_counts": counts, "admission_ready_count": 4, "price_only_blocked_count": 2,
		"new_http": 0, "new_uploads": 0, "new_quotes": 0, "generation_submissions": 0, "product_quote_DB_writes": 0, "funding_writes": 0, "paid_qualification": false,
		"pricing_basis":      map[string]any{"using_group": "product", "group_ratio": 1, "vendor_credit_per_usd": perUSD, "quota_per_usd": common.QuotaPerUnit, "CNY_per_usd": operation_setting.USDExchangeRate},
		"body_hash_boundary": "Original HTTP raw-body SHA values are immutable runner receipts; decoded/sanitized bodies have separate hashes. No HTTP was repeated by this test.",
		"projection_scope":   "Normal Go normalization, estimate-only metering, pinned semantic/cost/strict-margin/dry-run checks and public quote projection; no controller/DB, live funding or paid output qualification.", "final_commit_binding": "Root binds the normal final source separately"}
	raw, err := common.Marshal(result)
	require.NoError(t, err)
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	defer file.Close()
	_, err = file.Write(raw)
	require.NoError(t, err)
	require.NoError(t, file.Sync())
	t.Logf("retained free evidence: four normal quote projections, two price-only mapping blocks; HTTP/generation/funding=0; output=%s", output)
}

func TestMediaGenerationReviewedWholeOrderBatchKeepsOneMonetaryFact(t *testing.T) {
	contracts, err := ycapi.MediaContracts()
	require.NoError(t, err)
	countModels, unavailableModels, noCountModels := 0, 0, 0
	for _, c := range contracts {
		expression := `tier("whole", u("vendor_credits") * 1.2 / 7.3)`
		if c.Kind == "video" {
			expression = `u("spec") == "media-v2" ? ` + expression + ` : tier("legacy", u("seconds") * 0.01)`
		}
		modes := []string{}
		for _, v := range c.Parameters["mode"].Enum {
			available := true
			for _, option := range c.Parameters["mode"].Options {
				if option.Value == v && option.Available != nil && !*option.Available {
					available = false
				}
			}
			if available {
				modes = append(modes, v.(string))
			}
		}
		def := model.ModelConfiguration{ModelName: c.ID, Kind: c.Kind, Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LanePolicy: "reviewed_model_scheduler", ParameterPolicy: "reviewed_contract", ContractSHA256: MediaGenerationDigest(c), QualificationSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-29", Intents: ycapi.MediaContractIntents(c)}}
		p := &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "reviewed_native_whole_order", MaxCount: 50, Meter: "output_count", Modes: modes, DurationBasis: "unmetered", AdmissionUnit: "native_operation", OutputContract: "ordered_unique_media_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(expression), ContractSHA256: def.MediaExecution.ContractSHA256, QualificationSHA256: def.MediaExecution.QualificationSHA256, EvidenceSHA256: strings.Repeat("e", 64), CheckedAt: "2026-11-29"}
		def.MediaExecution.BatchPolicy = p
		if !c.Available {
			require.Equal(t, "ycapi-magi-2-special", c.ID)
			require.Empty(t, modes, "all currently unavailable mode options must stay unavailable")
			require.Error(t, model.ValidateModelMediaExecutionConfiguration(def), "source metadata cannot invent a selectable batch mode")
			_, err := ycapi.ValidateMediaContractParams(c.ID, map[string]any{"mode": "text-to-video", "prompt": "Synthetic unavailable-source check"}, nil)
			require.ErrorContains(t, err, "available supplier contract")
			unavailableModels++
			continue
		}
		if _, declared := c.Parameters["count"]; !declared {
			require.Error(t, model.ValidateModelMediaExecutionConfiguration(def), "the3 source-only processors never acquire invented count")
			noCountModels++
			continue
		}
		countModels++
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), c.ID)
		require.Equal(t, 50, mediaGenerationBatchMaximum(def, c, expression), c.ID)
		for _, version := range []string{"1", "2"} {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/models", nil)
			ctx.Request.Header.Set(MediaGenerationBatchClientVersionHeader, version)
			require.True(t, MediaGenerationBatchClientSupported(ctx))
			quantity := mediaGenerationClientQuantity(ctx, def, c, expression)
			if len(modes) == 0 && version == "1" {
				require.Nil(t, quantity, "old UI must not reject modeless cards even at count1")
			} else {
				require.NotNil(t, quantity, c.ID)
			}
		}

		params := map[string]any{"count": float64(50), "duration": "30"}
		if len(modes) > 0 {
			params["mode"] = modes[0]
		}
		facts := map[string]any{"seconds": float64(30), "image_count": float64(50), "vendor_credits": float64(2), "spec": "media-v2"}
		batch, err := mediaGenerationBatchUsage(def, c, params, facts, expression)
		require.NoError(t, err, c.ID)
		require.NotNil(t, batch, c.ID)
		assert.Equal(t, 50, batch.ExpectedMainOutputCount)
		assert.Zero(t, batch.TotalOutputSeconds, "whole-order cost is not multiplied by nominal seconds")
		assert.Equal(t, float64(2), facts["vendor_credits"])
		if c.Kind == "image" {
			assert.NotContains(t, facts, "output_count")
			assert.NotContains(t, facts, "total_output_seconds")
		}
		price, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, billingexpr.RequestInput{Usage: facts})
		require.NoError(t, err)
		assert.InDelta(t, 2.4/7.3, price, 1e-12)
		for _, bad := range []any{float64(0), float64(51), float64(2.5), "2", math.Inf(1)} {
			invalid := maps.Clone(params)
			invalid["count"] = bad
			require.Error(t, validateMediaGenerationBatchRequest(def, c, invalid, expression), c.ID)
		}
	}
	require.Equal(t, 71, countModels)
	require.Equal(t, 1, unavailableModels)
	require.Equal(t, 3, noCountModels)
	require.Equal(t, len(contracts), countModels+unavailableModels+noCountModels, "every source declaration retains a positive or explicit negative check")
	for _, expression := range []string{`tier("bad", u("vendor_credits") * u("output_count"))`, `tier("bad", u("vendor_credits") * u("seconds"))`, `tier("bad", u("vendor_credits") + u("image_count") * 0.1)`} {
		assert.False(t, mediaGenerationWholeOrderExpression(expression), "no duplicate whole-order multiplier or additive quantity fee")
	}
}

func TestMediaGenerationOldAdminSavePreservesOptionalNativeControls(t *testing.T) {
	previous := model.ModelConfiguration{ModelName: "ycapi-kling-v4", Kind: "video", MediaExecution: &model.ModelMediaExecutionConfiguration{ParameterPolicy: "reviewed_contract", LanePolicy: "reviewed_model_scheduler", GoNativeParameters: map[string]any{"properties": map[string]any{"duration": map[string]any{"type": "string", "const": "30"}}}}}
	before := MediaGenerationDigest(previous)
	oldDashboard := model.ModelConfiguration{ModelName: previous.ModelName, Kind: "video", MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: "kling-v4@descriptive:baseline"}}
	model.InheritMissingMediaExecutionControls(&oldDashboard, previous)
	assert.Equal(t, previous.MediaExecution.ParameterPolicy, oldDashboard.MediaExecution.ParameterPolicy)
	assert.Equal(t, previous.MediaExecution.LanePolicy, oldDashboard.MediaExecution.LanePolicy)
	assert.Equal(t, previous.MediaExecution.GoNativeParameters, oldDashboard.MediaExecution.GoNativeParameters)
	explicit := model.ModelConfiguration{ModelName: previous.ModelName, Kind: "video", MediaExecution: &model.ModelMediaExecutionConfiguration{ParameterPolicy: "legacy_fixed_specifications", LanePolicy: "fixed_lane", GoNativeParameters: map[string]any{}}}
	model.InheritMissingMediaExecutionControls(&explicit, previous)
	assert.Equal(t, "legacy_fixed_specifications", explicit.MediaExecution.ParameterPolicy)
	assert.Equal(t, "fixed_lane", explicit.MediaExecution.LanePolicy)
	require.NotNil(t, explicit.MediaExecution.GoNativeParameters)
	assert.Empty(t, explicit.MediaExecution.GoNativeParameters)
	assert.Equal(t, before, MediaGenerationDigest(previous))
}

func TestMediaGenerationConfiguredPriceExamplesAreEvidenceBoundRetailOnly(t *testing.T) {
	originalRegistry := jsplugin.DefaultRegistry
	jsplugin.DefaultRegistry = jsplugin.NewRegistry()
	t.Cleanup(func() { jsplugin.DefaultRegistry = originalRegistry })
	source, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{Key: "ycapi"})
	require.NoError(t, err)
	originalFX, originalUnit := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate, common.QuotaPerUnit = originalFX, originalUnit })
	contract, ok := ycapi.LookupMediaContract("ycapi-gpt-image-2.6-flare")
	require.True(t, ok)
	params := map[string]any{"mode": "text-to-image", "resolution": "1K", "quality": "low", "aspect_ratio": "1:1", "count": float64(2), "output_format": "png"}
	facts := mediaGenerationUsage(contract, params, nil, ycapi.MediaIntentText)
	facts["vendor_credits"] = float64(2)
	expression := `tier("retail", u("vendor_credits") * 1.2 / 7.3)`
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: contract.Kind, Enabled: true,
		Pricing:        model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression},
		MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic-price:only", Intents: []string{"text"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: MediaGenerationDigest(contract), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract"}}
	schema, _ := plugin.Meta.UsageForModels(contract.ID)
	def.MediaExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, LaneID: def.MediaExecution.LaneID, ContractSHA256: def.MediaExecution.ContractSHA256, QualificationSHA256: def.MediaExecution.QualificationSHA256, ExpressionSHA256: billingexpr.ExprHashString(expression), MetadataSHA256: MediaGenerationPriceExampleMetadataSHA(def, schema), CheckedAt: "2026-11-29",
		Rows: []model.ModelMediaPriceExample{{ID: "synthetic-base", Parameters: params, UsageFacts: facts, BillingUnit: "per_image", Quantity: 2, QuoteRequestSHA256: strings.Repeat("b", 64), QuoteResponseSHA256: strings.Repeat("c", 64)}}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	legacy, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	assert.Nil(t, legacy, "old private credit examples stay valid but do not invent a static CNY price")
	assert.Nil(t, MediaGenerationAdminPricebookQuote(model.PublishedModelConfiguration{Definition: def}, expression))
	def.MediaExecution.PriceExamples.CostConversion = &model.ModelMediaPriceCostConversion{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", CNYPerUSD: "7.3", BalanceEvidenceSHA256: strings.Repeat("e", 64)}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	v1, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, false)
	require.NoError(t, err)
	assert.Nil(t, v1, "old clients omit new image rows without hiding the model or quote capability")
	v2, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	require.NotNil(t, v2)
	rows := v2["specification_rows"].([]map[string]any)
	require.Len(t, rows, 1)
	vendor := &MediaGenerationVendorCost{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", MaximumCredits: "2", QuoteSHA256: strings.Repeat("c", 64), BalanceRateSHA256: MediaGenerationDigest([]any{"CREDIT", "7.2"})}
	_, _, expected, err := buildMediaGenerationStrictMargin(expression, facts, 1, vendor)
	require.NoError(t, err)
	assert.Equal(t, expected.String(), rows[0]["total_cny"], "static retail uses the same whole-order strict guard as live quotes")
	assert.Equal(t, expected.Div(decimal.NewFromInt(2)).String(), rows[0]["unit_price_cny"])
	admin := MediaGenerationAdminPricebookQuote(model.PublishedModelConfiguration{Definition: def}, expression)
	require.NotNil(t, admin)
	require.Len(t, admin.Prices, 1)
	assert.InDelta(t, 2*7.3/7.2/2, admin.Prices[0].ProcurementCNY, 1e-12, "CREDIT is converted to CNY before dividing the whole order by quantity once")
	require.NotNil(t, admin.Prices[0].RetailCNY)
	assert.InDelta(t, expected.Div(decimal.NewFromInt(2)).InexactFloat64(), *admin.Prices[0].RetailCNY, 1e-12)
	// A zero group is explicitly free. Never silently turn it into a charge.
	free, err := mediaGenerationSpecificationPricing(def, contract, expression, 0, true)
	require.NoError(t, err)
	require.Nil(t, free)
	_, _, _, err = buildMediaGenerationStrictMargin(expression, facts, 0, vendor)
	require.ErrorIs(t, err, ErrMediaPricePolicyUnavailable)
	for _, ratio := range []float64{0.01, 0.1} {
		guarded, err := mediaGenerationSpecificationPricing(def, contract, expression, ratio, true)
		require.NoError(t, err)
		require.NotNil(t, guarded)
		_, _, total, err := buildMediaGenerationStrictMargin(expression, facts, ratio, vendor)
		require.NoError(t, err)
		assert.Equal(t, total.String(), guarded["specification_rows"].([]map[string]any)[0]["total_cny"], "a group discount cannot expose the pre-guard loss price")
	}
	operation_setting.USDExchangeRate = 9.1
	staleFX, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	assert.Nil(t, staleFX, "a current FX change requires a fresh quote, not silent reinterpretation of the old evidence")
	assert.Nil(t, MediaGenerationAdminPricebookQuote(model.PublishedModelConfiguration{Definition: def}, expression))
	operation_setting.USDExchangeRate = 7.3
	public, err := common.Marshal(v2)
	require.NoError(t, err)
	for _, private := range []string{"vendor_credits", "usage_facts", "quote_request_sha256", strings.Repeat("b", 64), "@synthetic-price:only", "cost_conversion", "per_usd", "cny_per_usd", "balance_evidence_sha256", strings.Repeat("e", 64)} {
		assert.NotContains(t, string(public), private)
	}
	for _, mutate := range []func(*model.ModelMediaPriceExamples){
		func(p *model.ModelMediaPriceExamples) { p.ExpressionSHA256 = strings.Repeat("d", 64) },
		func(p *model.ModelMediaPriceExamples) { p.ContractSHA256 = strings.Repeat("d", 64) },
		func(p *model.ModelMediaPriceExamples) { p.MetadataSHA256 = strings.Repeat("d", 64) },
		func(p *model.ModelMediaPriceExamples) { p.LaneID += "-retired" },
		func(p *model.ModelMediaPriceExamples) { p.QualificationSHA256 = strings.Repeat("d", 64) },
	} {
		original := *def.MediaExecution.PriceExamples
		mutate(def.MediaExecution.PriceExamples)
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), "stale display evidence must not make an otherwise valid model unsaveable")
		stale, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
		require.NoError(t, err)
		assert.Nil(t, stale)
		*def.MediaExecution.PriceExamples = original
	}
	anchor := def.MediaExecution.LaneID
	def.MediaExecution.LanePolicy, def.MediaExecution.LaneID = "reviewed_model_scheduler", ""
	staleRoute, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	assert.Nil(t, staleRoute, "changing route policy hides an old fixed-lane display example")
	def.MediaExecution.PriceExamples.MetadataSHA256 = MediaGenerationPriceExampleMetadataSHA(def, schema)
	scheduled, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	require.NotNil(t, scheduled, "the reviewed example retains its genuine original quote head while live quotes select and pin anew")
	def.MediaExecution.LanePolicy, def.MediaExecution.LaneID = "", anchor
	def.MediaExecution.PriceExamples.MetadataSHA256 = MediaGenerationPriceExampleMetadataSHA(def, schema)
	row := &def.MediaExecution.PriceExamples.Rows[0]
	row.UsageFacts["input_image_count"] = float64(1)
	withoutMeasurement, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	assert.Nil(t, withoutMeasurement, "a reference-dependent price cannot hide its material quantities")
	row.MaterialQuantities = map[string]float64{"image_count": 1}
	row.Parameters["mode"], row.UsageFacts["mode"], row.UsageFacts["intent"] = "image-edit", "image-edit", "reference"
	withMeasurement, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	require.NotNil(t, withMeasurement)
	assert.Equal(t, map[string]float64{"image_count": 1}, withMeasurement["specification_rows"].([]map[string]any)[0]["material_quantities"])
	row.Parameters["prompt"] = "must never enter a price catalog"
	redacted, err := mediaGenerationSpecificationPricing(def, contract, expression, 1, true)
	require.NoError(t, err)
	assert.Nil(t, redacted, "arbitrary content is not a scalar pricing selection")
	delete(row.Parameters, "prompt")
	for _, mutate := range []func(*model.ModelMediaPriceExamples){
		func(p *model.ModelMediaPriceExamples) { p.Rows[0].QuoteResponseSHA256 = "" },
		func(p *model.ModelMediaPriceExamples) { p.Rows[0].MaterialQuantities["image_count"] = math.Inf(1) },
		func(p *model.ModelMediaPriceExamples) { p.Rows = append(p.Rows, p.Rows[0]) },
		func(p *model.ModelMediaPriceExamples) { p.Rows = make([]model.ModelMediaPriceExample, 33) },
	} {
		raw, err := common.Marshal(def.MediaExecution.PriceExamples)
		require.NoError(t, err)
		var invalid model.ModelMediaPriceExamples
		require.NoError(t, common.Unmarshal(raw, &invalid))
		mutate(&invalid)
		prior := def.MediaExecution.PriceExamples
		def.MediaExecution.PriceExamples = &invalid
		require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
		def.MediaExecution.PriceExamples = prior
	}
	for _, change := range []func(*model.ModelMediaPriceCostConversion){
		func(c *model.ModelMediaPriceCostConversion) { c.SchemaVersion = 2 },
		func(c *model.ModelMediaPriceCostConversion) { c.Unit = "CNY" },
		func(c *model.ModelMediaPriceCostConversion) { c.PerUSD = "" },
		func(c *model.ModelMediaPriceCostConversion) { c.PerUSD = "0" },
		func(c *model.ModelMediaPriceCostConversion) { c.CNYPerUSD = "-7.3" },
		func(c *model.ModelMediaPriceCostConversion) { c.CNYPerUSD = "NaN" },
		func(c *model.ModelMediaPriceCostConversion) { c.BalanceEvidenceSHA256 = "" },
	} {
		conversion := *def.MediaExecution.PriceExamples.CostConversion
		change(&conversion)
		prior := def.MediaExecution.PriceExamples.CostConversion
		def.MediaExecution.PriceExamples.CostConversion = &conversion
		require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
		assert.Nil(t, mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, true))
		def.MediaExecution.PriceExamples.CostConversion = prior
	}
	def.MediaExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, Rows: []model.ModelMediaPriceExample{}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), "an explicit empty wrapper is the normal clear operation")
}

func TestMediaGenerationConfiguredPriceExamplesKeepInstalledV1Grammar(t *testing.T) {
	previousRegistry, previousFX, previousUnit := jsplugin.DefaultRegistry, operation_setting.USDExchangeRate, common.QuotaPerUnit
	jsplugin.DefaultRegistry, operation_setting.USDExchangeRate, common.QuotaPerUnit = jsplugin.NewRegistry(), 7.3, 500000
	t.Cleanup(func() {
		jsplugin.DefaultRegistry, operation_setting.USDExchangeRate, common.QuotaPerUnit = previousRegistry, previousFX, previousUnit
	})
	source, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{})
	require.NoError(t, err)
	// This is independent synthetic evidence for a currently available model;
	// historical Magi Special quotes are not rebound to the refreshed source.
	contract, ok := ycapi.LookupMediaContract("ycapi-wan-3-0")
	require.True(t, ok)
	require.True(t, contract.Available)
	params := map[string]any{"mode": "text-to-video", "duration": "12", "resolution": "1080p", "aspect_ratio": "16:9", "count": float64(1)}
	facts := mediaGenerationUsage(contract, params, nil, ycapi.MediaIntentText)
	facts["vendor_credits"] = float64(2)
	facts["output_count"], facts["total_output_seconds"] = float64(1), float64(0)
	const expression = `tier("native", u("vendor_credits") * 1.2 / 7.3)`
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Source: "SYNTHETIC_CURRENT_SOURCE_GRAMMAR_TEST_NOT_PRODUCTION_OR_PAID_EVIDENCE", MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic-compat:only", Intents: []string{"text", "reference"}, QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: MediaGenerationDigest(contract), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract"}}
	schema, _ := plugin.Meta.UsageForModels(contract.ID)
	def.MediaExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, LaneID: def.MediaExecution.LaneID, ContractSHA256: def.MediaExecution.ContractSHA256, QualificationSHA256: def.MediaExecution.QualificationSHA256, ExpressionSHA256: billingexpr.ExprHashString(expression), MetadataSHA256: MediaGenerationPriceExampleMetadataSHA(def, schema), CheckedAt: "2026-11-29", Rows: []model.ModelMediaPriceExample{{ID: "synthetic-current-v1-grammar", Parameters: params, UsageFacts: facts, BillingUnit: "per_video", Quantity: 1, QuoteRequestSHA256: strings.Repeat("b", 64), QuoteResponseSHA256: strings.Repeat("c", 64), MaterialQuantities: map[string]float64{"image_count": 0, "video_count": 0, "audio_count": 0, "video_seconds": 0, "audio_seconds": 0}}}}
	def.MediaExecution.PriceExamples.CostConversion = &model.ModelMediaPriceCostConversion{SchemaVersion: 1, Unit: "CREDIT", PerUSD: "7.2", CNYPerUSD: "7.3", BalanceEvidenceSHA256: strings.Repeat("e", 64)}
	privateBefore := MediaGenerationDigest(def.MediaExecution.PriceExamples)
	v1 := mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, false)
	// Cross a real quote-builder second without adding a product clock override.
	time.Sleep(1010 * time.Millisecond)
	v2 := mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, true)
	require.NotNil(t, v1)
	require.NotNil(t, v2)
	assert.Equal(t, v1["policy_revision"], v2["policy_revision"], "static revisions stay stable across wall-clock seconds and negotiated versions")
	old := v1["specification_rows"].([]map[string]any)[0]
	newRow := v2["specification_rows"].([]map[string]any)[0]
	assert.True(t, validMediaReviewDigest(old["id"].(string)))
	assert.Equal(t, old["id"], newRow["id"], "public identity is stable across negotiated pricing versions")
	assert.Equal(t, []string{"billing_unit", "id", "parameters", "policy_revision", "quantity", "quote_required", "total_cny", "unit_price_cny"}, slices.Sorted(maps.Keys(old)), "installed3a6 accepts only these eight row keys")
	assert.Equal(t, float64(1), old["quantity"])
	assert.Equal(t, v1["policy_revision"], old["policy_revision"])
	assert.Equal(t, "per_video", old["billing_unit"])
	assert.Equal(t, true, old["quote_required"])
	assert.NotContains(t, old, "material_quantities", "even an all-zero wrapper is unknown to the installed reader")
	assert.Contains(t, newRow, "material_quantities")
	assert.Equal(t, privateBefore, MediaGenerationDigest(def.MediaExecution.PriceExamples), "public normalization never rewrites the stored evidence")
	const changedExpression = `tier("new-retail", u("vendor_credits") * 2 / 7.3)`
	def.MediaExecution.PriceExamples.ExpressionSHA256 = billingexpr.ExprHashString(changedExpression)
	changed := mediaGenerationConfiguredPriceExamples(def, contract, changedExpression, 1, true)
	require.NotNil(t, changed)
	assert.NotEqual(t, v2["policy_revision"], changed["policy_revision"], "a real price change still changes the static revision")
	assert.NotEqual(t, newRow["total_cny"], changed["specification_rows"].([]map[string]any)[0]["total_cny"])
	def.MediaExecution.PriceExamples.ExpressionSHA256 = billingexpr.ExprHashString(expression)
	fixture, err := common.Marshal(v1)
	require.NoError(t, err)
	t.Logf("YCAPI_INSTALLED_V1_PRICE_FIXTURE %s", fixture)
	row := &def.MediaExecution.PriceExamples.Rows[0]
	row.Quantity, params["count"], facts["output_count"] = 2, float64(2), float64(2)
	assert.Nil(t, mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, false), "V1 per_video quantity must remain one; an empty projection is absent, not zero")
	require.NotNil(t, mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, true))
	row.Quantity, params["count"], facts["output_count"] = 1, float64(1), float64(1)
	params["mode"], facts["mode"], facts["intent"] = "reference", "reference", "reference"
	facts["input_audio_seconds"] = float64(2)
	row.MaterialQuantities["audio_count"], row.MaterialQuantities["audio_seconds"] = 1, 2
	assert.Nil(t, mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, false), "nonzero measured references cannot be expressed by the installed V1 reader")
	require.NotNil(t, mediaGenerationConfiguredPriceExamples(def, contract, expression, 1, true), "V2 keeps the full typed material example")
}

func TestMediaGenerationSpecificationPriceUnitsAreVersionedAndTotalsAreAuthoritative(t *testing.T) {
	for _, tc := range []struct {
		kind, unit string
		quantity   int64
		v1         bool
	}{
		{"image", "per_image", 3, false}, {"image", "per_call", 1, false},
		{"video", "per_call", 1, false}, {"video", "per_video", 2, true}, {"video", "per_second", 30, true},
	} {
		v1, err := MediaGenerationSpecificationPriceRow(tc.kind, "synthetic-price-row", map[string]any{"count": tc.quantity}, tc.unit, tc.quantity, "9", false)
		require.NoError(t, err)
		assert.Equal(t, tc.v1, v1 != nil, "old clients omit only the new image/operation unit rows")
		v2, err := MediaGenerationSpecificationPriceRow(tc.kind, "synthetic-price-row", nil, tc.unit, tc.quantity, "9", true)
		require.NoError(t, err)
		require.NotNil(t, v2)
		assert.Equal(t, "9", v2["total_cny"], "quantity must not multiply an authoritative total a second time")
		assert.Equal(t, tc.unit, v2["billing_unit"])
	}
	for _, tc := range []struct {
		kind, unit string
		quantity   int64
	}{{"image", "per_video", 1}, {"video", "per_image", 1}, {"image", "per_second", 30}, {"video", "per_call", 2}} {
		_, err := MediaGenerationSpecificationPriceRow(tc.kind, "synthetic-price-row", nil, tc.unit, tc.quantity, "9", true)
		require.Error(t, err, "no kind coercion or per-call quantity expansion")
	}
	capabilities := MediaGenerationCatalogCapabilities(50 << 20)
	assert.Equal(t, true, capabilities["specification_pricing_v2"])
	assert.Equal(t, []string{"per_image", "per_call", "per_video", "per_second"}, capabilities["pricing_units_v2"])
}

func TestMediaGenerationFullReviewedContractSourcePreview(t *testing.T) {
	contracts, err := ycapi.MediaContracts()
	require.NoError(t, err)
	require.Len(t, contracts, 75)
	entries, bindings := []any{}, []any{}
	unavailableContracts := []any{}
	kinds := map[string]int{}
	for _, contract := range contracts {
		before := MediaGenerationDigest(contract)
		declaredIntents := ycapi.MediaContractIntents(contract)
		if !contract.Available {
			require.Equal(t, "ycapi-magi-2-special", contract.ID)
			require.Empty(t, declaredIntents, "all unavailable mode options must not acquire an executable intent")
			require.NotEmpty(t, contract.Parameters["mode"].Options)
			for _, option := range contract.Parameters["mode"].Options {
				require.NotNil(t, option.Available)
				require.False(t, *option.Available)
			}
			_, err := ycapi.ValidateMediaContractParams(contract.ID, map[string]any{"mode": "text-to-video", "prompt": "Local unavailable-source preview check"}, nil)
			require.ErrorContains(t, err, "available supplier contract")
			unavailableContracts = append(unavailableContracts, map[string]any{"model": contract.ID, "available": false, "intents": declaredIntents, "contract_sha256": before, "native_contract": contract, "execution_binding_created": false})
			assert.Equal(t, before, MediaGenerationDigest(contract))
			continue
		}
		def := model.ModelConfiguration{ModelName: contract.ID, DisplayName: contract.Name, Kind: contract.Kind,
			Source:         "SYNTHETIC_CONFIG_NOT_PUBLISHED_NOT_ACTIVATION_OR_BATCH_EVIDENCE",
			MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic-shape:only", Intents: declaredIntents, ContractSHA256: before, QualificationSHA256: MediaGenerationDigest([]string{"synthetic source shape, never execution evidence", contract.ID}), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract"}}
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), contract.ID)
		maximum := 1
		if count, exists := contract.Parameters["count"]; exists && count.Maximum != nil {
			maximum = int(*count.Maximum)
		}
		// This explicit native maximum is a schema preview only. A real
		// configured video still needs its separate batch review before the
		// normal execution catalog supplies a maximum greater than one.
		schema, err := mediaGenerationConfiguredSchema(contract, mediaGenerationNativeControls(def), maximum)
		require.NoError(t, err, contract.ID)
		unsupported := ycapi.MediaTransportUnsupportedFields(contract)
		for name, parameter := range contract.Parameters {
			if reason, pending := unsupported[name]; pending {
				require.NotContains(t, schema["properties"], name, "pending native structures cannot be advertised as executable controls: %s", contract.ID)
				unavailable, ok := schema["x-media-unavailable-fields"].(map[string]any)
				require.True(t, ok, contract.ID)
				require.Contains(t, unavailable, name, "the source declaration must remain visible with its precise transport limitation")
				declaration, ok := unavailable[name].(map[string]any)
				require.True(t, ok, contract.ID)
				assert.Equal(t, reason, declaration["reason"])
				assert.Equal(t, MediaGenerationDigest(parameter.Native), MediaGenerationDigest(declaration["native_contract"]))
				continue
			}
			require.Contains(t, schema["properties"], name, contract.ID)
		}
		fields, err := mediaGenerationCatalogAssetFields(contract, schema)
		require.NoError(t, err, contract.ID)
		intents := mediaGenerationCatalogIntents(contract.Kind, def.MediaExecution.Intents, fields)
		entry := mediaGenerationCatalogEntry(def, contract, MediaGenerationDigest(def), schema, fields, intents, nil)
		require.NotNil(t, entry, contract.ID)
		assert.False(t, mediaSelectionHasCombinator(entry["parameters_schema"]), contract.ID)
		assert.NotContains(t, entry["pricing"], "unit_price_cny", "no amount is invented for this source preview")
		assert.Equal(t, before, MediaGenerationDigest(contract))
		entries = append(entries, entry)
		bindings = append(bindings, map[string]any{"model": contract.ID, "parameter_policy": def.MediaExecution.ParameterPolicy, "contract_sha256": before, "native_count_maximum_shape_only": maximum, "real_review_evidence": false})
		kinds[contract.Kind]++
	}
	require.Len(t, entries, 74, "every currently available source contract retains the complete positive preview checks")
	require.Len(t, unavailableContracts, 1)
	require.Equal(t, len(contracts), len(entries)+len(unavailableContracts), "the unavailable declaration remains covered and visible separately")
	require.Equal(t, map[string]int{"image": 31, "video": 43}, kinds)
	output := os.Getenv("YC_FULL_NATIVE_SOURCE_PREVIEW_OUTPUT")
	if output == "" {
		return
	}
	require.True(t, filepath.IsAbs(output))
	maxUploadBytes, err := MediaGenerationMaxUploadBytes()
	require.NoError(t, err)
	sourceFiles := []any{}
	for _, name := range []string{"pkg/ycapi/media-contracts.json", "pkg/ycapi/media_contract.go", "pkg/ycapi/media_contract_conditions.go", "pkg/ycapi/media_parameter_conditions.go", "model/media_generation_configuration.go", "model/model_configuration_parameters.go", "service/media_generation_review_catalog.go", "service/media_generation_review_catalog_test.go", "service/media_generation_v2.go"} {
		raw, err := os.ReadFile(filepath.Join("..", name))
		require.NoError(t, err)
		sourceFiles = append(sourceFiles, map[string]any{"path": name, "sha256": fmt.Sprintf("%x", sha256.Sum256(raw)), "bytes": len(raw)})
	}
	preview := map[string]any{
		"success": true, "schema_version": 1, "request_id": "0a8d7977-1006-43b2-b6fe-fe8e625533b2",
		"classification": "SYNTHETIC_CONFIG_NOT_PUBLISHED_NOT_ACTIVATION_OR_BATCH_EVIDENCE", "synthetic_config": true, "published": false, "activation_evidence": false, "batch_evidence": false,
		"model_count": len(entries), "kind_counts": kinds, "source_model_count": len(contracts), "unavailable_source_contracts": unavailableContracts, "source_files": sourceFiles, "private_review_binding_shapes": bindings,
		"pricing_note":        "No price amount or unit rows are supplied. quote_required remains true. Missing prices do not mean free.",
		"count_note":          "Native count bounds are source shape only; this preview does not grant video batch execution. Real count>1 requires the existing explicit protocol/output/accounting/capacity review.",
		"source_runtime_note": "Current Go helpers and embedded contracts; no HTTP server, credential, database, provider or published model configuration was used.",
		"source_hash_note":    "File hashes are local readbacks at fixture production in the shared editing tree; this source preview is not a frozen binary-to-runtime attestation. The final candidate definition projection requires the integrator's frozen source binding.",
		"producing_command":   "GOMAXPROCS=2 GOPROXY=off GOSUMDB=off YC_FULL_NATIVE_SOURCE_PREVIEW_OUTPUT=<absolute-new-output> go test ./service -run '^TestMediaGenerationFullReviewedContractSourcePreview$' -count=1 -v",
		"data":                map[string]any{"models": entries, "capabilities": MediaGenerationCatalogCapabilities(maxUploadBytes)},
	}
	raw, err := common.Marshal(preview)
	require.NoError(t, err)
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	_, err = file.Write(raw)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	t.Logf("actual-Go source preview models=%d image=%d video=%d published=false batch_evidence=false path=%s", len(entries), kinds["image"], kinds["video"], output)
}

func TestMediaGenerationSpecificationPricingVersionPreview(t *testing.T) {
	versions := map[string]any{}
	for _, version := range []int{1, 2} {
		entries := []any{}
		for _, tc := range []struct {
			model, unit, total string
			quantity           int64
		}{{"ycapi-muse-image", "per_image", "0.3", 3}, {"mj_imagine", "per_call", "0.2", 1}} {
			contract, ok := ycapi.LookupMediaContract(tc.model)
			require.True(t, ok)
			params := map[string]any{"count": float64(tc.quantity)}
			row, err := MediaGenerationSpecificationPriceRow(contract.Kind, "synthetic-"+tc.unit, params, tc.unit, tc.quantity, tc.total, version == 2)
			require.NoError(t, err)
			pricing := map[string]any{"currency": "CNY", "quote_required": true, "display": "Synthetic display fixture only"}
			if version == 1 {
				require.Nil(t, row, "unsupported units omit only rows, never the model")
			} else {
				require.NotNil(t, row)
				assert.Equal(t, tc.total, row["total_cny"], "total is the complete specification, not another quantity multiplication")
				assert.Equal(t, float64(tc.quantity), row["quantity"])
				assert.Equal(t, tc.unit, row["billing_unit"])
				assert.True(t, decimal.RequireFromString(row["unit_price_cny"].(string)).IsPositive())
				pricing["specification_rows"] = []any{row}
			}
			schema, err := mediaGenerationConfiguredSchema(contract, nil)
			require.NoError(t, err)
			fields, err := mediaGenerationCatalogAssetFields(contract, schema)
			require.NoError(t, err)
			intents := mediaGenerationCatalogIntents(contract.Kind, ycapi.MediaContractIntents(contract), fields)
			entry := mediaGenerationCatalogEntry(model.ModelConfiguration{ModelName: contract.ID}, contract, "synthetic-shape-only", schema, fields, intents, pricing)
			require.NotNil(t, entry)
			entries = append(entries, entry)
		}
		require.Len(t, entries, 2)
		versions[fmt.Sprintf("v%d", version)] = map[string]any{"success": true, "data": map[string]any{"models": entries, "capabilities": MediaGenerationCatalogCapabilities(50 << 20)}}
	}
	for _, invalid := range []struct{ unit, total string }{{"per_image", "0"}, {"per_call", "-1"}, {"unknown", "0.2"}} {
		_, err := MediaGenerationSpecificationPriceRow("image", "synthetic-invalid", nil, invalid.unit, 1, invalid.total, true)
		require.Error(t, err)
	}
	_, err := MediaGenerationSpecificationPriceRow("image", "synthetic-invalid-call-quantity", nil, "per_call", 2, "0.2", true)
	require.Error(t, err, "per_call quantity is exactly one whole operation")
	output := os.Getenv("YC_NATIVE_PRICING_PREVIEW_OUTPUT")
	if output == "" {
		return
	}
	require.True(t, filepath.IsAbs(output))
	preview := map[string]any{"schema_version": 1, "request_id": "0a8d7977-1006-43b2-b6fe-fe8e625533b2", "classification": "SYNTHETIC_TYPED_PRICING_FIXTURE_NOT_ACTUAL_PRICES_OR_ACTIVATION", "actual_prices": false, "provider_requests": 0, "database_writes": 0, "header": "X-Yunshu-Media-Pricing-Version", "v1_header": "absent or not 2", "v2_header": "2", "fixture_prices_only": true, "projections": versions}
	raw, err := common.Marshal(preview)
	require.NoError(t, err)
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	_, err = file.Write(raw)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	t.Logf("actual-Go typed helper fixture v1 models=2 rows=0 v2 models=2 rows=2 path=%s", output)
}

func TestLegacyVideoQuoteRejectsUnverifiedCredits(t *testing.T) {
	schema := map[string]jsplugin.UsageFieldSchema{"vendor_credits": {Type: "number", Unit: "credit"}}
	const approved = `tier("legacy", u("seconds") * 0.1)`
	for _, tc := range []struct {
		legacy bool
		value  any
		expr   string
	}{
		{false, 0, approved}, {true, 3, approved}, {true, -1, approved}, {true, nil, approved},
		{true, 0, `tier("credit", u("vendor_credits") * 0.1)`},
		{true, 0, `tier("credit", u(header("usage-key")) * 0.1)`},
	} {
		require.Error(t, validateVideoQuoteFacts(map[string]any{"vendor_credits": tc.value}, schema, tc.legacy, tc.expr))
	}
	facts := map[string]any{"vendor_credits": 0}
	require.NoError(t, validateVideoQuoteFacts(facts, schema, true, approved))
	require.NotContains(t, facts, "vendor_credits")
}

func TestMediaGenerationFreeQuotePlanNormalization(t *testing.T) {
	input, output := os.Getenv("YC_NATIVE_FREE_QUOTE_PLAN_INPUT"), os.Getenv("YC_NATIVE_FREE_QUOTE_NORMALIZATION_OUTPUT")
	if input == "" && output == "" {
		t.Skip("an explicit new-scope input and output are required for this offline producer")
	}
	require.True(t, filepath.IsAbs(input))
	require.True(t, filepath.IsAbs(output))
	inputRaw, err := os.ReadFile(input)
	require.NoError(t, err)
	var plan map[string]any
	require.NoError(t, common.Unmarshal(inputRaw, &plan))
	require.Equal(t, "0a8d7977-1006-43b2-b6fe-fe8e625533b2", plan["request_id"])
	items, ok := plan["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 75)
	results := []any{}
	attempted, skipped, valid, invalid := 0, 0, 0, 0
	for _, rawItem := range items {
		item := rawItem.(map[string]any)
		id := item["id"].(string)
		contract, ok := ycapi.LookupMediaContract(id)
		require.True(t, ok, id)
		parameters := item["parameters"].(map[string]any)
		template := item["request_template"].(map[string]any)
		require.Equal(t, MediaGenerationDigest(parameters), MediaGenerationDigest(template["params"]), id)
		before := MediaGenerationDigest(item)
		record := map[string]any{"id": id, "native_id": contract.NativeID, "kind": contract.Kind, "contract_sha256": MediaGenerationDigest(contract), "original_parameters": parameters, "original_parameters_sha256": MediaGenerationDigest(parameters), "asset_requirements": item["asset_requirements"], "upstream_requests": 0}
		if len(item["asset_requirements"].([]any)) > 0 {
			skipped++
			record["status"] = "SKIPPED_NEEDS_REAL_OWNED_MATERIALS_AND_MEASUREMENTS"
			record["actual_Go_normalization_attempted"] = false
		} else {
			attempted++
			params := maps.Clone(parameters)
			schema, ok := ycapi.MediaContractSchema(id)
			require.True(t, ok, id)
			_, promptAllowed := schema["properties"].(map[string]any)["prompt"]
			_, explicitPrompt := params["prompt"]
			if promptAllowed && !explicitPrompt {
				params["prompt"] = "A peaceful mountain landscape in daylight"
			}
			record["benign_prompt_added_for_validation_only"] = promptAllowed && !explicitPrompt
			record["validation_input"] = params
			record["validation_input_sha256"] = MediaGenerationDigest(params)
			record["actual_Go_normalization_attempted"] = true
			normalized, err := ycapi.ValidateMediaContractParams(id, params, nil)
			if err != nil {
				invalid++
				record["status"] = "EXPLICIT_SELECTION_OR_SOURCE_REVIEW_REQUIRED"
				record["error"] = err.Error()
				record["normalized_parameters"] = nil
			} else {
				valid++
				for name, value := range parameters {
					require.Equal(t, MediaGenerationDigest(value), MediaGenerationDigest(normalized[name]), id+"."+name+": explicit selection cannot be silently changed")
				}
				normalizedRequest := maps.Clone(template)
				normalizedRequest["params"] = normalized
				record["status"] = "NATIVE_NORMALIZED_READY_FOR_ROOT_FREE_QUOTE_REVIEW"
				record["normalized_parameters"] = normalized
				record["normalized_parameters_sha256"] = MediaGenerationDigest(normalized)
				record["normalized_request_template"] = normalizedRequest
				record["normalized_request_template_sha256"] = MediaGenerationDigest(normalizedRequest)
			}
		}
		assert.Equal(t, before, MediaGenerationDigest(item), "the input plan and every original selection remain unchanged")
		record["record_sha256"] = MediaGenerationDigest(record)
		results = append(results, record)
	}
	require.Equal(t, 63, attempted)
	require.Equal(t, 12, skipped)
	fixture := map[string]any{"schema_version": 1, "request_id": plan["request_id"], "classification": "ACTUAL_GO_LOCAL_NORMALIZATION_NO_QUOTE_OR_GENERATION_SENT", "input_plan": input, "input_plan_sha256": fmt.Sprintf("%x", sha256.Sum256(inputRaw)), "summary": map[string]any{"total": len(items), "no_asset_attempted": attempted, "normalized_ready": valid, "explicit_selection_or_source_review_required": invalid, "skipped_requires_real_materials": skipped}, "items": results, "upstream_requests": 0, "paid_generation_sent": false, "published": false, "policy_note": "Native defaults and current exact negative condition factories apply. Explicit selections are preserved. No compatible duration/mode/format is invented; an unavailable default or selection is an explicit error for the owner to review.", "producing_command": "GOMAXPROCS=2 GOPROXY=off GOSUMDB=off YC_NATIVE_FREE_QUOTE_PLAN_INPUT=<absolute-R02-plan> YC_NATIVE_FREE_QUOTE_NORMALIZATION_OUTPUT=<absolute-new-output> go test ./service -run '^TestMediaGenerationFreeQuotePlanNormalization$' -count=1 -v"}
	raw, err := common.Marshal(fixture)
	require.NoError(t, err)
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, err)
	_, err = file.Write(raw)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	t.Logf("actual-Go normalization attempted=%d ready=%d explicit_review=%d skipped_materials=%d path=%s", attempted, valid, invalid, skipped, output)
}

func TestMediaGenerationReviewedContractPolicy(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-muse-video")
	require.True(t, ok)
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: contract.Kind,
		MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: "synthetic-reviewed-lane", Intents: ycapi.MediaContractIntents(contract), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract"}}
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"duration":{"type":"integer","enum":[5,10]},"mute_voice":{"type":"boolean","const":false},"style_preset":{"type":"string","const":"none"}}}`, &def.Parameters))
	params := map[string]any{"prompt": "Local parameter validation only", "mode": "director", "duration": "30", "count": float64(1), "resolution": "720p", "aspect_ratio": "16:9", "mute_voice": true, "style_preset": "cyberpunk_neon"}
	before := MediaGenerationDigest(params)
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	require.NoError(t, validateMediaGenerationReviewedSpecification(def, contract, params, nil))
	normalized, _, err := prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, params, def, nil, ycapi.MediaIntentText, `tier("synthetic", 0.1)`, false)
	require.NoError(t, err, "reviewed nondefault controls still pass native validation before any provider I/O")
	assert.Equal(t, true, normalized["mute_voice"])
	assert.Equal(t, "cyberpunk_neon", normalized["style_preset"])
	assert.Equal(t, before, MediaGenerationDigest(params), "a review never rewrites caller intent")
	defaults := maps.Clone(params)
	delete(defaults, "mute_voice")
	delete(defaults, "style_preset")
	normalized, _, err = prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, defaults, def, nil, ycapi.MediaIntentText, `tier("synthetic", 0.1)`, false)
	require.NoError(t, err)
	assert.Equal(t, false, normalized["mute_voice"])
	assert.Equal(t, "none", normalized["style_preset"])
	for name, mutate := range map[string]func(map[string]any){
		"unknown-control":  func(p map[string]any) { p["api_key"] = "never-a-generation-control" },
		"undeclared-style": func(p map[string]any) { p["style_preset"] = "unavailable-style" },
		"undeclared-mode":  func(p map[string]any) { p["mode"] = "unavailable-mode" },
		"unreviewed-batch": func(p map[string]any) { p["count"] = float64(2) },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := maps.Clone(params)
			mutate(invalid)
			_, _, err := prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, invalid, def, nil, ycapi.MediaIntentText, `tier("synthetic", 0.1)`, false)
			require.Error(t, err, "contract review cannot bypass native, material or batch admission")
		})
	}
	legacy := def
	legacy.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: def.MediaExecution.LaneID, Intents: def.MediaExecution.Intents, ContractSHA256: def.MediaExecution.ContractSHA256, QualificationSHA256: def.MediaExecution.QualificationSHA256, CheckedAt: def.MediaExecution.CheckedAt}
	legacySelection := maps.Clone(params)
	legacySelection["mode"], legacySelection["style_preset"] = "text-to-video", "none"
	_, err = ycapi.ValidateMediaContractParamsFor(contract, legacySelection, nil)
	require.NoError(t, err, "the fixed-review negative control must itself be a valid current text/30s selection")
	require.NoError(t, validateMediaGenerationReviewedSpecification(def, contract, legacySelection, nil))
	require.Error(t, validateMediaGenerationReviewedSpecification(legacy, contract, legacySelection, nil), "omitting the policy retains the fixed text/30s review gate")
	for _, policy := range []string{"unknown-policy", "reviewed_contract"} {
		invalid := def
		binding := *def.MediaExecution
		invalid.MediaExecution = &binding
		binding.ParameterPolicy = policy
		if policy == "reviewed_contract" {
			binding.ContractSHA256 = strings.Repeat("d", 64)
		}
		require.Error(t, model.ValidateModelMediaExecutionConfiguration(invalid))
		require.Error(t, validateMediaGenerationReviewedSpecification(invalid, contract, legacySelection, nil))
	}
}

func TestMediaGenerationPrivateNativeControlsPreserveLegacyOverlap(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-v4")
	require.True(t, ok)
	var legacy map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"seconds":{"type":"integer","enum":[5,10],"default":5},"mode":{"type":"string","const":"text-to-video"},"count":{"type":"integer","const":1},"reference_images":{"type":"array","items":{"type":"string"},"maxItems":0}},"oneOf":[{"properties":{"seconds":{"type":"integer","const":5}}},{"properties":{"seconds":{"type":"integer","const":10}}}]}`, &legacy))
	require.NoError(t, model.ValidateModelParameterSchema("video", legacy))
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Parameters: legacy,
		Pricing:        model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("original-legacy", u("seconds") * 0.01)`},
		MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: "synthetic-reviewed-lane", Intents: ycapi.MediaContractIntents(contract), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-29", ParameterPolicy: "reviewed_contract", GoNativeParameters: map[string]any{}}}
	legacyBefore, priceBefore := MediaGenerationDigest(def.Parameters), MediaGenerationDigest(def.Pricing)
	legacyProjectionBefore := MediaGenerationDigest(model.ProjectModelConfigurationParameters(map[string]any{}, def.Parameters))
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	assert.Nil(t, mediaGenerationNativeControls(def), "empty reviewed native controls retain the complete canonical declaration")
	for _, seconds := range []float64{5, 10} {
		require.NoError(t, model.ModelParameterValues(def.Parameters, map[string]any{"seconds": seconds, "mode": "text-to-video", "count": float64(1)}))
	}
	require.Error(t, model.ModelParameterValues(def.Parameters, map[string]any{"seconds": float64(30), "mode": "text-to-video", "count": float64(1)}))
	params := map[string]any{"prompt": "Local overlap validation only", "mode": "text-to-video", "duration": "30", "count": float64(1), "resolution": "720p", "aspect_ratio": "16:9", "dynamic_range": "sdr"}
	normalized, _, err := prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, params, def, nil, ycapi.MediaIntentText, `tier("synthetic-native", 0.1)`, false)
	require.NoError(t, err, "native30 is independent of the same model's preserved legacy5/10 controls")
	assert.Equal(t, "30", normalized["duration"])
	assert.Equal(t, "sdr", normalized["dynamic_range"])
	reference := maps.Clone(params)
	reference["mode"], reference["images"], reference["keep_original_audio"] = "reference", []string{"https://media.invalid/owned"}, true
	reference["videos"] = []string{"https://media.invalid/owned-video"}
	metadata := map[string]ycapi.MediaAssetMetadata{
		"https://media.invalid/owned":       {Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"},
		"https://media.invalid/owned-video": {Kind: "video", Bytes: 1024, Width: 1280, Height: 720, DurationSeconds: 4, FPS: 24, MIMEType: "video/mp4", Format: "mp4"},
	}
	validated, err := ycapi.ValidateMediaContractParams(contract.ID, reference, metadata)
	require.NoError(t, err)
	assert.Equal(t, true, validated["keep_original_audio"])
	require.NoError(t, validateMediaGenerationControls(contract, mediaGenerationNativeControls(def), validated), "the old legacy reference ceiling cannot hide a reviewed native role")
	require.Error(t, validateMediaGenerationControls(contract, def.Parameters, validated), "the original legacy reference ceiling remains enforced on its own path")
	schema, err := mediaGenerationConfiguredSchema(contract, mediaGenerationNativeControls(def))
	require.NoError(t, err)
	assert.Contains(t, schema["properties"].(map[string]any)["duration"].(map[string]any)["enum"], "30")
	fields, err := mediaGenerationCatalogAssetFields(contract, schema)
	require.NoError(t, err)
	require.NotEmpty(t, fields)
	assert.Equal(t, legacyBefore, MediaGenerationDigest(def.Parameters))
	assert.Equal(t, priceBefore, MediaGenerationDigest(def.Pricing))
	assert.Equal(t, legacyProjectionBefore, MediaGenerationDigest(model.ProjectModelConfigurationParameters(map[string]any{}, def.Parameters)))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	capture := modelConfigurationCapture{Name: contract.ID, Version: "synthetic-captured-version", Record: &model.PublishedModelConfiguration{Definition: def}}
	requestControls, nativeQuote := modelConfigurationRequestControls(c, capture)
	assert.Equal(t, legacy, requestControls, "normal task admission still selects the original legacy schema")
	assert.False(t, nativeQuote)
	c.Set(mediaGenerationPrivateContextKey, map[string]any{"model": contract.ID})
	requestControls, nativeQuote = modelConfigurationRequestControls(c, capture)
	assert.Equal(t, legacy, requestControls, "an untyped forged marker cannot select native controls")
	assert.False(t, nativeQuote)
	c.Set(mediaGenerationPrivateContextKey, mediaGenerationContext{Quote: model.MediaGenerationQuote{Model: contract.ID, ModelConfigVersion: "different-version"}})
	requestControls, nativeQuote = modelConfigurationRequestControls(c, capture)
	assert.Equal(t, legacy, requestControls)
	assert.False(t, nativeQuote)
	c.Set(mediaGenerationPrivateContextKey, mediaGenerationContext{Quote: model.MediaGenerationQuote{Model: contract.ID, ModelConfigVersion: capture.Version}})
	requestControls, nativeQuote = modelConfigurationRequestControls(c, capture)
	assert.Nil(t, requestControls, "the verified native quote avoids the separate legacy cap before reservation")
	assert.True(t, nativeQuote, "native frozen controls retain canonical parameter types rather than legacy usage aliases")

	var native map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"duration":{"type":"string","enum":["30"]},"mode":{"type":"string","enum":["text-to-video","reference"]},"images":{"type":"array","items":{"type":"string"},"maxItems":2}}}`, &native))
	def.MediaExecution.GoNativeParameters = native
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), "private native duration uses its canonical string type")
	_, _, err = prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, params, def, nil, ycapi.MediaIntentText, `tier("synthetic-native", 0.1)`, false)
	require.NoError(t, err)
	require.NoError(t, validateMediaGenerationControls(contract, mediaGenerationNativeControls(def), validated))
	short := maps.Clone(params)
	short["duration"] = "5"
	_, _, err = prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, contract.ID, short, def, nil, ycapi.MediaIntentText, `tier("synthetic-native", 0.1)`, false)
	require.Error(t, err, "an explicit private native narrowing is enforced")
	for _, invalid := range []string{`{"properties":{"duration":{"type":"integer","const":30}}}`, `{"properties":{"seconds":{"type":"integer","const":30}}}`, `{"properties":{"api_key":{"type":"string"}}}`} {
		def.MediaExecution.GoNativeParameters = nil
		require.NoError(t, common.UnmarshalJsonStr(invalid, &def.MediaExecution.GoNativeParameters))
		require.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
	}
	def.MediaExecution.GoNativeParameters = native
	def.MediaExecution.ParameterPolicy = "legacy_fixed_specifications"
	require.Error(t, model.ValidateModelMediaExecutionConfiguration(def), "private native controls cannot attach to the old policy")
	def.MediaExecution.GoNativeParameters = nil
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
	assert.Equal(t, legacy, mediaGenerationNativeControls(def), "the explicit old policy still selects the legacy controls")
	def.MediaExecution.ParameterPolicy = ""
	assert.Equal(t, legacy, mediaGenerationNativeControls(def), "omitted old policy remains compatible")
}

func TestMediaGenerationNativeControlVocabulary(t *testing.T) {
	var controls map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"mute_voice":{"type":"boolean","const":false},"style_preset":{"type":"string","enum":["none","cyberpunk_neon"]},"keep_original_audio":{"type":"boolean"},"bot_type":{"type":"string"}}}`, &controls))
	require.NoError(t, model.ValidateModelParameterSchema("video", controls), "canonical enum and boolean names require no model-specific allowlist")
	for _, field := range []string{"api_key", "lane_id", "callback_url", "prompt"} {
		require.Error(t, model.ValidateModelParameterSchema("video", map[string]any{"properties": map[string]any{field: map[string]any{"type": "string"}}}), field)
	}
	assert.Equal(t, false, controls["properties"].(map[string]any)["mute_voice"].(map[string]any)["const"], "false remains an explicit constraint")
}

func TestMediaGenerationKnownDeliveryConditions(t *testing.T) {
	for _, tc := range []struct{ id, ratio, explicitDuration string }{{"ycapi-kling-v4", "16:9", "4"}, {"ycapi-pixverse-c1", "9:16", "5"}} {
		t.Run(tc.id+"-current-scheduler-drift-hold", func(t *testing.T) {
			c, ok := ycapi.LookupMediaContract(tc.id)
			require.True(t, ok)
			params := map[string]any{"prompt": "Local validation only", "mode": "text-to-video", "resolution": "720p", "aspect_ratio": tc.ratio, "count": float64(1), "duration": "3"}
			if c.NativeID == "kling-v4" {
				params["quality"], params["dynamic_range"] = "standard", "sdr"
			}
			_, err := ycapi.ValidateMediaContractParams(c.ID, params, nil)
			require.ErrorContains(t, err, "current scheduler changes its duration")
			assert.Equal(t, "3", params["duration"], "a rejected original3s is never silently rewritten")
			allowed := maps.Clone(params)
			allowed["duration"] = tc.explicitDuration
			_, err = ycapi.ValidateMediaContractParams(c.ID, allowed, nil)
			require.NoError(t, err, "the separately chosen explicit4/5s remains admissible")
			neighbor := maps.Clone(params)
			neighbor["count"] = float64(2)
			require.NoError(t, ycapi.ValidateMediaParameterConditions(c, neighbor), "the hold cannot extrapolate to other counts")
			neighbor = maps.Clone(params)
			neighbor["mode"] = "reference"
			require.NoError(t, ycapi.ValidateMediaParameterConditions(c, neighbor), "other modes retain their own native/material validation")
		})
	}
	grok, ok := ycapi.LookupMediaContract("ycapi-grok-imagine-video")
	require.True(t, ok)
	grokHash := MediaGenerationDigest(grok)
	base := map[string]any{"prompt": "Local validation only", "mode": "text-to-video", "resolution": "480p", "duration": "30", "aspect_ratio": "16:9", "count": float64(1)}
	_, err := ycapi.ValidateMediaContractParams(grok.ID, base, nil)
	require.ErrorContains(t, err, "delivery specification is unavailable")
	_, err = ycapi.BuildMediaRuntimeRequest(grok.ID, base, "synthetic-reviewed-lane", "synthetic-existing-quote", ycapi.MediaIntentText)
	require.ErrorContains(t, err, "delivery specification is unavailable", "a cached but unaccepted quote is checked again by the pure native builder")
	for _, change := range []map[string]any{{"duration": "10"}, {"resolution": "720p"}, {"aspect_ratio": "9:16"}, {"count": float64(2)}} {
		params := maps.Clone(base)
		maps.Copy(params, change)
		_, err := ycapi.ValidateMediaContractParams(grok.ID, params, nil)
		require.NoError(t, err, "the exact delivery exclusion cannot imply failure of an unobserved adjacent tuple")
	}
	special, ok := ycapi.LookupMediaContract("ycapi-grok-imagine-video-special")
	require.True(t, ok)
	assert.Nil(t, ycapi.MediaContractParameterConditions(special))
	conditions := ycapi.MediaContractParameterConditions(grok)
	require.NotNil(t, conditions)
	assert.Equal(t, 2, conditions.SchemaVersion)
	conditions.Rules[0].DisallowedValues[0] = "changed"
	assert.Equal(t, "30", ycapi.MediaContractParameterConditions(grok).Rules[0].DisallowedValues[0])
	assert.Equal(t, grokHash, MediaGenerationDigest(grok), "host delivery policy stays outside the native contract hash")

	muse, ok := ycapi.LookupMediaContract("ycapi-muse-image")
	require.True(t, ok)
	museHash := MediaGenerationDigest(muse)
	metadata := map[string]ycapi.MediaAssetMetadata{}
	for _, ref := range []string{"https://media.invalid/one", "https://media.invalid/two"} {
		metadata[ref] = ycapi.MediaAssetMetadata{Kind: "image", Bytes: 1024, Width: 1024, Height: 1024, MIMEType: "image/png", Format: "png"}
	}
	imageBase := map[string]any{"prompt": "Local validation only", "mode": "multi-reference", "resolution": "2K", "size": "1:1", "count": float64(1), "output_format": "jpeg", "images": []string{"https://media.invalid/one", "https://media.invalid/two"}}
	_, err = ycapi.ValidateMediaContractParams(muse.ID, imageBase, metadata)
	require.ErrorContains(t, err, "two-reference 2K JPEG delivery specification is unavailable")
	_, err = ycapi.BuildMediaRuntimeRequest(muse.ID, imageBase, "synthetic-reviewed-lane", "synthetic-existing-quote", ycapi.MediaIntentReference)
	require.ErrorContains(t, err, "two-reference 2K JPEG delivery specification is unavailable")
	for _, change := range []map[string]any{{"images": []string{"https://media.invalid/one"}}, {"output_format": "png"}, {"size": "16:9"}, {"count": float64(2)}, {"mode": "image-edit", "images": []string{"https://media.invalid/one"}}} {
		params := maps.Clone(imageBase)
		maps.Copy(params, change)
		_, err := ycapi.ValidateMediaContractParams(muse.ID, params, metadata)
		require.NoError(t, err, "adjacent declarations remain subject to ordinary native validation")
	}
	for _, contract := range []ycapi.MediaContract{grok, muse} {
		schema, err := mediaGenerationConfiguredSchema(contract, nil)
		require.NoError(t, err)
		entry := mediaGenerationCatalogEntry(model.ModelConfiguration{ModelName: contract.ID}, contract, "synthetic-version", schema, nil, nil, nil)
		require.NotNil(t, entry)
		assert.False(t, mediaSelectionHasCombinator(entry["parameters_schema"]))
		if contract.ID == grok.ID {
			assert.Equal(t, ycapi.MediaContractParameterConditions(contract), entry["parameter_conditions"])
		} else {
			assert.Equal(t, ycapi.MediaContractMaterialConditions(contract), entry["conditions"])
		}
	}
	assert.Equal(t, museHash, MediaGenerationDigest(muse))
}

func TestMediaGenerationThirtyGatePreservesConditionalLegacyDefaults(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-kling-v4")
	require.True(t, ok)
	var controls map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"duration":{"type":"integer","enum":[15,30]},"mode":{"type":"string","enum":["text-to-video","extend"]},"aspect_ratio":false,"count":{"type":"integer","const":1}},"oneOf":[{"properties":{"mode":{"type":"string","const":"extend"},"duration":{"type":"integer","const":15},"aspect_ratio":false}}]}`, &controls))
	params := map[string]any{"mode": "extend", "duration": "15", "count": float64(1)}
	require.NoError(t, validateMediaGenerationControls(contract, controls, params), "the existing administrator control accepts the original missing aspect ratio")
	before, err := common.Marshal(params)
	require.NoError(t, err)
	def := model.ModelConfiguration{ModelName: contract.ID, Kind: "video", Parameters: controls}
	require.NoError(t, validateMediaGenerationReviewedSpecification(def, contract, params, nil), "the new text30 review cannot inject a default unavailable in extend mode")
	after, err := common.Marshal(params)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestMediaGenerationReviewedThirtyConfigProjection(t *testing.T) {
	historicalRaw := append([]byte(nil), mediaGenerationThirtyReviewData...)
	previousQuota, previousFX := common.QuotaPerUnit, operation_setting.USDExchangeRate
	common.QuotaPerUnit, operation_setting.USDExchangeRate = 500000, 7.3
	t.Cleanup(func() { common.QuotaPerUnit, operation_setting.USDExchangeRate = previousQuota, previousFX })
	rows, err := mediaGenerationThirtySourceRows()
	require.NoError(t, err)
	models := []string{}
	for _, row := range rows {
		if len(models) == 0 || models[len(models)-1] != row.Model {
			models = append(models, row.Model)
		}
	}
	require.Len(t, models, 11)
	baselineCatalog, alternateCatalogs, plans := []any{}, []any{}, []any{}
	definitions := map[string]model.ModelConfiguration{}
	positive, stale, excluded := 0, 0, 0
	for _, id := range models {
		contract, ok := ycapi.LookupMediaContract(id)
		require.True(t, ok)
		reviewRows, err := MediaGenerationThirtyReviewRows(id)
		if err != nil {
			// The historical review is immutable. A refreshed source contract
			// must invalidate its old binding rather than inherit its evidence.
			require.ErrorContains(t, err, "reviewed media contract changed")
			for _, row := range rows {
				if row.Model == id {
					assert.NotEqual(t, row.ContractSHA256, MediaGenerationDigest(contract))
					stale++
				}
			}
			continue
		}
		currentRows := []MediaGenerationReviewRow{}
		for _, row := range reviewRows {
			if _, err := mediaGenerationReviewedSelection(contract, row.Parameters); err != nil {
				require.Equal(t, "ycapi-grok-imagine-video", id)
				require.Equal(t, "480p", row.Parameters["resolution"])
				require.ErrorContains(t, err, "delivery specification is unavailable")
				excluded++
				continue
			}
			currentRows = append(currentRows, row)
		}
		if len(currentRows) == 0 {
			continue
		}
		existing := model.ModelConfiguration{ModelName: id, DisplayName: contract.Name, Kind: "video", Source: "synthetic review fixture, never production qualification", Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("original-synthetic-non30", u("seconds") * 0.01)`}}
		input := MediaGenerationReviewInput{Existing: existing, ExpectedRevision: strings.Repeat("a", 64), BaseVersion: strings.Repeat("b", 64), FXCNYPerUSD: "7.3", Rows: currentRows}
		before, err := common.Marshal(input)
		require.NoError(t, err)
		plan, err := PrepareMediaGenerationReviewPlan(input)
		require.NoError(t, err, id)
		assert.False(t, plan.CanApply)
		assert.True(t, plan.ReviewOnly)
		plans = append(plans, plan)
		for candidateIndex, candidate := range plan.Candidates {
			def := existing
			def.Parameters, def.Pricing = candidate.Parameters, candidate.Pricing
			def.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: candidate.LaneID, Intents: ycapi.MediaContractIntents(contract), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("c", 64), CheckedAt: "2026-11-28"}
			// This binding exists only in this pure Go test; it is never saved or
			// exported as an executable production configuration.
			definitions[id+"|"+candidate.LaneID] = def
			schema, err := mediaGenerationConfiguredSchema(contract, def.Parameters)
			require.NoError(t, err, id)
			pricing, err := mediaGenerationSpecificationPricing(def, contract, def.Pricing["billing_setting.billing_expr"].(string), 1)
			require.NoError(t, err)
			require.NotNil(t, pricing)
			pricing["display"] = "按所选规格显示费用"
			pricing["quote_required"] = true
			priceRows := pricing["specification_rows"].([]map[string]any)
			require.Len(t, priceRows, len(candidate.Rows))
			for _, row := range candidate.Rows {
				positive++
				params := maps.Clone(row.Parameters)
				params["prompt"] = "A local review, not a generation"
				require.NoError(t, validateMediaGenerationReviewedSpecification(def, contract, params, nil), row.ID)
				assert.Contains(t, def.Pricing["billing_setting.billing_expr"], existing.Pricing["billing_setting.billing_expr"])
				quantity := 1
				if row.BillingUnit == "per_second" {
					quantity = 30
				}
				for _, projected := range priceRows {
					if projected["parameters"].(map[string]any)["resolution"] != row.Parameters["resolution"] {
						continue
					}
					assert.EqualValues(t, quantity, projected["quantity"])
					actual, err := decimal.NewFromString(projected["total_cny"].(string))
					require.NoError(t, err)
					nominal := decimal.RequireFromString(row.RetailTotalCNY)
					assert.True(t, actual.Sub(nominal).Abs().LessThan(decimal.RequireFromString("0.00002")), "normal existing quota quantization, never a second count/duration multiplier")
				}
			}
			encoded, err := common.Marshal(pricing)
			require.NoError(t, err)
			for _, private := range []string{"cost_total_cny", "lane_id", "quote_request_sha256", "qualification_sha256", "credential"} {
				assert.NotContains(t, string(encoded), private)
			}
			fields, err := mediaGenerationCatalogAssetFields(contract, schema)
			require.NoError(t, err)
			intents := mediaGenerationCatalogIntents(contract.Kind, def.MediaExecution.Intents, fields)
			entry := mediaGenerationCatalogEntry(def, contract, MediaGenerationDigest(def), schema, fields, intents, pricing)
			require.NotNil(t, entry, id)
			assert.False(t, mediaSelectionHasCombinator(entry["parameters_schema"]), "native public schema is flat at every depth")
			require.Contains(t, entry, "selection_constraints")
			for _, row := range candidate.Rows {
				assert.True(t, mediaSelectionFixtureMatches(entry["selection_constraints"].(map[string]any), row.Parameters), row.ID)
			}
			if candidateIndex == 0 {
				baselineCatalog = append(baselineCatalog, entry)
			} else {
				alternateCatalogs = append(alternateCatalogs, map[string]any{"scenario": "separately-qualified-lane-required", "models": []any{entry}})
			}
		}
		after, err := common.Marshal(input)
		require.NoError(t, err)
		assert.Equal(t, before, after)
	}
	require.Equal(t, 22, positive+stale+excluded, "every historical row remains either valid, contract-stale or explicitly excluded")
	require.Zero(t, positive, "the refreshed source cannot inherit any of the 22 frozen historical quote bindings")
	require.Equal(t, 22, stale, "all original historical rows remain readable with their original contract hashes")
	require.Zero(t, excluded, "contract-stale evidence is classified before current specification eligibility")
	assert.Empty(t, baselineCatalog)
	assert.Empty(t, definitions)
	assert.Equal(t, historicalRaw, mediaGenerationThirtyReviewData, "history is viewed without rewriting original raw bytes, quote hashes or qualifications")
	negative := []map[string]any{}
	for _, tc := range []struct{ id, resolution string }{{"ycapi-seedance-2-5-special", "480p"}, {"ycapi-kling-v4", "4k"}, {"ycapi-minimax-h3", "480p"}, {"ycapi-minimax-h3", "1080p"}, {"ycapi-minimax-h3", "2k"}} {
		contract, ok := ycapi.LookupMediaContract(tc.id)
		require.True(t, ok)
		for key, def := range definitions {
			if def.ModelName != tc.id {
				continue
			}
			params := map[string]any{"mode": "text-to-video", "duration": "30", "count": 1, "aspect_ratio": "16:9", "resolution": tc.resolution, "prompt": "Keep the original 30-second intent"}
			if _, exists := contract.Parameters["quality"]; exists {
				params["quality"] = "标准"
				if tc.id == "ycapi-kling-v4" {
					params["quality"] = "standard"
				}
			}
			before, err := common.Marshal(params)
			require.NoError(t, err)
			require.Error(t, validateMediaGenerationReviewedSpecification(def, contract, params, nil), key)
			schema, err := mediaGenerationConfiguredSchema(contract, def.Parameters)
			require.NoError(t, err)
			entry := mediaGenerationCatalogEntry(def, contract, MediaGenerationDigest(def), schema, nil, nil, nil)
			require.NotNil(t, entry)
			assert.False(t, mediaSelectionFixtureMatches(entry["selection_constraints"].(map[string]any), params), "the public finite selection rejects the same blocked specification")
			after, err := common.Marshal(params)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			negative = append(negative, map[string]any{"model": tc.id, "parameters": params, "allowed": false, "vendor_IO": 0, "billing": 0})
		}
	}
	if output := os.Getenv("YC30_CONFIG_CATALOG_OUTPUT"); output != "" {
		require.Equal(t, 22, positive, "the historical R04 export requires its original unchanged contracts and conditions")
		require.True(t, filepath.IsAbs(output))
		maxUploadBytes, err := MediaGenerationMaxUploadBytes()
		require.NoError(t, err)
		fixture := map[string]any{"success": true, "schema": 1, "request_id": "4d206f8d-3cb6-40ff-95a8-bcab65801e30", "synthetic": true, "execution_qualified": false, "source_worktree": "uncommitted-R04-selection-constraints-until-owner-final-source-binding", "fixture_kind": "actual-Go-review-plan-and-projection-helpers-not-continuous-service", "conversion": map[string]any{"synthetic_FX_CNY_per_USD": "7.3", "synthetic_quota_per_USD": 500000, "not_production_FX_or_credit_rate": true}, "data": map[string]any{"models": baselineCatalog, "capabilities": MediaGenerationCatalogCapabilities(maxUploadBytes)}, "alternate_catalogs": alternateCatalogs, "review_only_plans": plans, "negative_cases": negative, "model_count": 11, "allowed_specifications": positive, "blocked_specifications": 5, "selection_projection_checks": map[string]any{"flat_schema_no_combinators": true, "positive_selection_matches": positive, "negative_selection_rejections": len(negative), "legacy_case_test": "TestMediaGenerationSelectionConstraintsFiniteProjection/old15-reference", "conditional_legacy_test": "TestMediaGenerationThirtyGatePreservesConditionalLegacyDefaults"}, "provider_requests": 0, "database_writes": 0}
		raw, err := common.Marshal(fixture)
		require.NoError(t, err)
		file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require.NoError(t, err)
		_, err = file.Write(raw)
		require.NoError(t, err)
		require.NoError(t, file.Close())
		for name, data := range map[string]any{
			"ACTUAL-GO-HTTP-CATALOG-BASELINE-R04.json": fixture["data"],
			"ACTUAL-GO-HTTP-CATALOG-PROMO4K-R04.json":  map[string]any{"models": alternateCatalogs[0].(map[string]any)["models"], "capabilities": MediaGenerationCatalogCapabilities(maxUploadBytes)},
		} {
			encoded, err := common.Marshal(map[string]any{"success": true, "data": data})
			require.NoError(t, err)
			publicFile, err := os.OpenFile(filepath.Join(filepath.Dir(output), name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			require.NoError(t, err)
			_, err = publicFile.Write(encoded)
			require.NoError(t, err)
			require.NoError(t, publicFile.Close())
		}
		t.Logf("review catalog fixture exported models=11 allowed=22 blocked=5 path=%s", output)
	}
}

func TestMediaGenerationCurrentSyntheticThirtyReviewProjection(t *testing.T) {
	contract, ok := ycapi.LookupMediaContract("ycapi-wan-3-0")
	require.True(t, ok)
	require.True(t, contract.Available)
	historicalRaw := append([]byte(nil), mediaGenerationThirtyReviewData...)
	existing := model.ModelConfiguration{ModelName: contract.ID, DisplayName: contract.Name, Kind: contract.Kind,
		Source:  "INDEPENDENT_SYNTHETIC_CURRENT_REVIEW_NOT_HISTORICAL_QUOTE_OR_PAID_QUALIFICATION",
		Pricing: model.PricingValues{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": `tier("synthetic_previous_tariff", u("seconds") * 0.01)`}}
	selection := map[string]any{"mode": "text-to-video", "duration": "30", "resolution": "480p", "aspect_ratio": "16:9", "count": float64(1)}
	row := MediaGenerationReviewRow{ID: "synthetic-current-thirty", Parameters: selection,
		LaneID: contract.NativeID + "@synthetic-current-review:only", ContractSHA256: MediaGenerationDigest(contract),
		QuoteRequestSHA256:  MediaGenerationDigest("independent synthetic current request; no provider call"),
		QuoteResponseSHA256: MediaGenerationDigest("independent synthetic current response; not old quote evidence"), CostTotalCNY: "1", BillingUnit: "per_second"}
	input := MediaGenerationReviewInput{Existing: existing, ExpectedRevision: strings.Repeat("a", 64), BaseVersion: strings.Repeat("b", 64), FXCNYPerUSD: "7.3", Rows: []MediaGenerationReviewRow{row}}
	before := MediaGenerationDigest(input)
	plan, err := PrepareMediaGenerationReviewPlan(input)
	require.NoError(t, err)
	assert.True(t, plan.ReviewOnly)
	assert.False(t, plan.CanApply)
	require.Len(t, plan.Candidates, 1)
	candidate := plan.Candidates[0]
	assert.True(t, candidate.PendingQualification)
	assert.False(t, candidate.CanApply)
	require.Len(t, candidate.Rows, 1)
	assert.Equal(t, "1.2", candidate.Rows[0].RetailTotalCNY)
	assert.Equal(t, 30, candidate.Rows[0].Quantity)
	assert.Equal(t, "0.04", candidate.Rows[0].UnitPriceCNY)
	assert.Contains(t, candidate.Pricing["billing_setting.billing_expr"], existing.Pricing["billing_setting.billing_expr"])
	schema, err := mediaGenerationConfiguredSchema(contract, candidate.Parameters)
	require.NoError(t, err)
	require.NoError(t, validateMediaGenerationControls(contract, candidate.Parameters, selection))
	def := existing
	def.Parameters, def.Pricing = candidate.Parameters, candidate.Pricing
	entry := mediaGenerationCatalogEntry(def, contract, MediaGenerationDigest(def), schema, nil, nil, nil)
	require.NotNil(t, entry)
	require.Contains(t, entry, "selection_constraints")
	assert.True(t, mediaSelectionFixtureMatches(entry["selection_constraints"].(map[string]any), selection))
	assert.Equal(t, true, entry["pricing"].(map[string]any)["quote_required"])
	assert.NotContains(t, entry["pricing"], "specification_rows", "the independent review plan does not renew the frozen historical price table")
	assert.Equal(t, before, MediaGenerationDigest(input))
	assert.Equal(t, historicalRaw, mediaGenerationThirtyReviewData)
}

func TestMediaGenerationSelectionConstraintsFiniteProjection(t *testing.T) {
	var schema map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"type":"object","properties":{"mode":{"type":"string","enum":["text-to-video","reference"]},"duration":{"type":"string","enum":["15","30"],"default":"15"},"count":{"type":"integer","minimum":1,"maximum":2},"images":{"type":"array","items":{"type":"string"},"maxItems":2}},"x-media-assets":[{"name":"images"}],"oneOf":[{"properties":{"mode":{"type":"string","const":"reference"},"duration":{"type":"string","const":"15"},"count":{"type":"integer","minimum":1,"maximum":2},"images":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":2}},"required":["mode","duration","images"]},{"properties":{"mode":{"type":"string","const":"text-to-video"},"duration":{"type":"string","enum":["30"],"const":"30","default":"30"},"count":{"type":"integer","const":1},"images":false},"required":["mode","duration","count"]}]}`, &schema))
	before, err := common.Marshal(schema)
	require.NoError(t, err)
	flat, selection, err := mediaGenerationCatalogSelection(schema)
	require.NoError(t, err)
	assert.False(t, mediaSelectionHasCombinator(flat))
	require.Len(t, selection["combinations"], 2)
	for _, tc := range []struct {
		name    string
		params  map[string]any
		allowed bool
	}{
		{"old15-reference", map[string]any{"mode": "reference", "duration": "15", "count": float64(2), "images": []any{"local-owned-image"}}, true},
		{"old15-reference-lower-count", map[string]any{"mode": "reference", "duration": "15", "count": float64(1), "images": []any{"a", "b"}}, true},
		{"missing-reference", map[string]any{"mode": "reference", "duration": "15", "count": float64(1)}, false},
		{"too-many-references", map[string]any{"mode": "reference", "duration": "15", "count": float64(1), "images": []any{"a", "b", "c"}}, false},
		{"new30-text", map[string]any{"mode": "text-to-video", "duration": "30", "count": float64(1)}, true},
		{"new30-empty-reference", map[string]any{"mode": "text-to-video", "duration": "30", "count": float64(1), "images": []any{}}, true},
		{"new30-never-discard-reference", map[string]any{"mode": "text-to-video", "duration": "30", "count": float64(1), "images": []any{"owned"}}, false},
		{"new30-count2", map[string]any{"mode": "text-to-video", "duration": "30", "count": float64(2)}, false},
		{"native-scalar-type", map[string]any{"mode": "text-to-video", "duration": "30", "count": "1"}, false},
		{"no-branch-default-injection", map[string]any{"mode": "text-to-video", "count": float64(1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.allowed, mediaSelectionFixtureMatches(selection, tc.params)) })
	}
	encoded, err := common.Marshal(selection)
	require.NoError(t, err)
	for _, excluded := range []string{"default", "x-ycapi-contract", "\"items\":", "oneOf", "allOf", "anyOf", "local-owned-image"} {
		assert.NotContains(t, string(encoded), excluded)
	}
	after, err := common.Marshal(schema)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	flat["properties"].(map[string]any)["duration"].(map[string]any)["default"] = "30"
	assert.Equal(t, "15", schema["properties"].(map[string]any)["duration"].(map[string]any)["default"], "public projection is detached")
}

func TestMediaGenerationSelectionConstraintsFailClosed(t *testing.T) {
	for name, fragment := range map[string]string{
		"unknown-field":               `{"properties":{"not_declared":{"type":"integer","const":1}}}`,
		"nested-combinator":           `{"properties":{"count":{"type":"integer","anyOf":[{}]}}}`,
		"wrong-scalar-type":           `{"properties":{"count":{"type":"integer","const":"1"}}}`,
		"duplicate-choice":            `{"properties":{"count":{"type":"integer","enum":[1,1]}}}`,
		"contradictory-enum-constant": `{"properties":{"count":{"type":"integer","enum":[1],"const":2}}}`,
		"fractional-count":            `{"properties":{"count":{"type":"integer","const":1.5}}}`,
		"array-value-privacy":         `{"properties":{"images":{"type":"array","items":{"type":"string"},"const":["https://private.invalid/image"]}}}`,
		"negative-asset-bound":        `{"properties":{"images":{"type":"array","items":{"type":"string"},"minItems":-1}}}`,
		"fractional-asset-bound":      `{"properties":{"images":{"type":"array","items":{"type":"string"},"maxItems":1.5}}}`,
		"wrong-bound-type":            `{"properties":{"count":{"type":"integer","maxItems":1}}}`,
		"reversed-bound":              `{"properties":{"count":{"type":"integer","minimum":2,"maximum":1}}}`,
		"unsupported-constraint":      `{"properties":{"count":{"type":"integer","multipleOf":2}}}`,
		"required-disabled":           `{"properties":{"images":false},"required":["images"]}`,
		"required-unknown":            `{"properties":{},"required":["not_declared"]}`,
		"required-duplicate":          `{"properties":{"count":{"type":"integer"}},"required":["count","count"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var schema map[string]any
			require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"count":{"type":"integer"},"images":{"type":"array","items":{"type":"string"}}},"x-media-assets":[{"name":"images"}],"oneOf":[{"properties":{"count":{"type":"integer","const":1}}},`+fragment+`]}`, &schema))
			flat, selection, err := mediaGenerationCatalogSelection(schema)
			require.Error(t, err, "a malformed second branch cannot be discarded in favor of the first")
			assert.Nil(t, flat)
			assert.Nil(t, selection)
			assert.Nil(t, mediaGenerationCatalogEntry(model.ModelConfiguration{}, ycapi.MediaContract{}, "", schema, nil, nil, nil))
		})
	}
	var nested map[string]any
	require.NoError(t, common.UnmarshalJsonStr(`{"properties":{"count":{"type":"integer","x-native":{"allOf":[]}}}}`, &nested))
	_, _, err := mediaGenerationCatalogSelection(nested)
	require.Error(t, err)
	_, _, err = mediaGenerationCatalogSelection(map[string]any{"properties": map[string]any{"count": map[string]any{"type": "integer", "minimum": math.NaN()}}})
	require.Error(t, err)
	assert.Equal(t, true, MediaGenerationCatalogCapabilities(50 << 20)["selection_constraints_v1"])
}

// This independent finite-wire consumer deliberately reads no server-private
// controls; fixture cases verify both halves without granting execution.
func mediaSelectionFixtureMatches(selection, params map[string]any) bool {
	for _, raw := range selection["combinations"].([]any) {
		combination := raw.(map[string]any)
		matches := true
		for _, name := range anySlice(combination["required_parameters"]) {
			if _, present := params[name.(string)]; !present {
				matches = false
			}
		}
		for name, rawPredicate := range combination["parameters"].(map[string]any) {
			value, present := params[name]
			if !present {
				continue
			}
			predicate := rawPredicate.(map[string]any)
			if predicate["disabled"] == true {
				if array, ok := value.([]any); value != nil && value != false && (!ok || len(array) != 0) {
					matches = false
				}
				continue
			}
			if allowed, present := predicate["allowed_values"].([]any); present && !slices.ContainsFunc(allowed, func(candidate any) bool { return reflect.DeepEqual(candidate, value) }) {
				matches = false
			}
			for _, bound := range []struct {
				name         string
				lower, count bool
			}{{"minimum", true, false}, {"maximum", false, false}, {"min_items", true, true}, {"max_items", false, true}} {
				limit, bounded := predicate[bound.name].(float64)
				if !bounded {
					continue
				}
				number, valid := value.(float64)
				if bound.count {
					var array []any
					array, valid = value.([]any)
					number = float64(len(array))
				}
				if !valid || bound.lower && number < limit || !bound.lower && number > limit {
					matches = false
				}
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// This opt-in producer projects the real review inputs through the current Go
// validation/catalog code. It performs no HTTP, generation or production write.
func TestMediaGenerationFullActivationReviewedConfigProducer(t *testing.T) {
	input, output := os.Getenv("YC_FULL_ACTIVATION_REVIEW_INPUT"), os.Getenv("YC_FULL_ACTIVATION_REVIEW_OUTPUT")
	if input == "" && output == "" {
		t.Skip("explicit new-scope review paths required")
	}
	require.True(t, filepath.IsAbs(input))
	require.True(t, filepath.IsAbs(output))
	var in struct {
		RequestID             string                               `json:"request_id"`
		SnapshotPath          string                               `json:"snapshot_path"`
		LegacyPricingPath     string                               `json:"legacy_pricing_path"`
		RequestPath           string                               `json:"request_path"`
		ResponsePath          string                               `json:"response_path"`
		MaterialPath          string                               `json:"material_path"`
		OfficialSHA           string                               `json:"official_sha256"`
		PerUSD                string                               `json:"credits_per_usd"`
		CheckedAt             string                               `json:"checked_at,omitempty"`
		CostConversion        *model.ModelMediaPriceCostConversion `json:"cost_conversion,omitempty"`
		PerModelQuoteEvidence map[string]struct {
			RequestSHA256  string `json:"request_sha256"`
			ResponseSHA256 string `json:"response_sha256"`
		} `json:"per_model_quote_evidence,omitempty"`
		CurrentBlockers map[string]string `json:"current_blockers,omitempty"`
	}
	inputRaw, err := os.ReadFile(input)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(inputRaw, &in))
	currentScope := in.RequestID == "06fc4894-1bfa-4f99-94ad-0dcf2d11f1ee"
	require.True(t, currentScope || in.RequestID == "0a8d7977-1006-43b2-b6fe-fe8e625533b2")
	reviewDate := "2026-11-29"
	if currentScope {
		require.NotNil(t, in.CostConversion, "new CNY review output requires actual retained conversion evidence")
		require.NoError(t, model.ValidateModelMediaPriceCostConversion(in.CostConversion))
		require.Equal(t, in.PerUSD, in.CostConversion.PerUSD)
		date, err := time.Parse(time.DateOnly, in.CheckedAt)
		require.NoError(t, err)
		require.Equal(t, date.Format(time.DateOnly), in.CheckedAt)
		reviewDate = in.CheckedAt
	}
	read := func(path string, target any) []byte {
		require.True(t, filepath.IsAbs(path))
		raw, e := os.ReadFile(path)
		require.NoError(t, e)
		require.NoError(t, common.Unmarshal(raw, target))
		return raw
	}
	var snapshot struct {
		Data model.ModelConfigurationSnapshot `json:"data"`
	}
	read(in.SnapshotPath, &snapshot)
	var requests struct {
		Items []struct {
			Model  string         `json:"model"`
			Params map[string]any `json:"params"`
			Lane   string         `json:"pinned_lane_id"`
		} `json:"items"`
	}
	requestRaw := read(in.RequestPath, &requests)
	var responses struct {
		Results []struct {
			Index    int            `json:"index"`
			Model    string         `json:"model"`
			Estimate map[string]any `json:"estimate"`
		} `json:"results"`
	}
	responseRaw := read(in.ResponsePath, &responses)
	var materials struct {
		Rows []struct {
			Assets map[string]ycapi.MediaAssetMetadata `json:"asset_metadata"`
		} `json:"rows"`
	}
	read(in.MaterialPath, &materials)
	metadata := map[string]ycapi.MediaAssetMetadata{}
	for _, r := range materials.Rows {
		maps.Copy(metadata, r.Assets)
	}
	var legacyPricing struct {
		Data []struct {
			Model string `json:"model_name"`
		} `json:"data"`
	}
	read(in.LegacyPricingPath, &legacyPricing)
	legacyNames := map[string]bool{}
	for _, r := range legacyPricing.Data {
		legacyNames[r.Model] = true
	}
	require.Len(t, legacyNames, 84)
	old := map[string]model.ModelConfiguration{}
	for _, e := range snapshot.Data.Entries {
		old[e.ModelName] = e.Definition
	}
	quotes := map[string]int{}
	estimates := map[string]map[string]any{}
	for _, r := range responses.Results {
		require.True(t, r.Index >= 0 && r.Index < len(requests.Items))
		require.Equal(t, requests.Items[r.Index].Model, r.Model)
		require.NotNil(t, r.Estimate)
		require.NotContains(t, quotes, r.Model)
		quotes[r.Model] = r.Index
		estimates[r.Model] = r.Estimate
	}
	if currentScope {
		require.True(t, len(quotes) == 74 || len(quotes) == 75, "new scope requires75 priced rows or74 with one precise current blocker")
		if len(quotes) == 75 || in.PerModelQuoteEvidence != nil {
			require.Len(t, in.PerModelQuoteEvidence, len(quotes), "derived aggregates require actual per-model HTTP evidence")
		}
	} else {
		require.Len(t, quotes, 74)
	}
	originalRegistry := jsplugin.DefaultRegistry
	jsplugin.DefaultRegistry = jsplugin.NewRegistry()
	t.Cleanup(func() { jsplugin.DefaultRegistry = originalRegistry })
	source, err := builtinplugins.Source("ycapi")
	require.NoError(t, err)
	plugin, err := jsplugin.DefaultRegistry.RegisterFactory(source, jsplugin.Options{Key: "ycapi"})
	require.NoError(t, err)
	fx, unit := operation_setting.USDExchangeRate, common.QuotaPerUnit
	operation_setting.USDExchangeRate = 7.3
	if currentScope {
		conversion, err := decimal.NewFromString(in.CostConversion.CNYPerUSD)
		require.NoError(t, err)
		operation_setting.USDExchangeRate = conversion.InexactFloat64()
	}
	common.QuotaPerUnit = 500000
	t.Cleanup(func() { operation_setting.USDExchangeRate = fx; common.QuotaPerUnit = unit })
	contracts, err := ycapi.MediaContracts()
	require.NoError(t, err)
	require.Len(t, contracts, 75)
	defs := []model.ModelConfiguration{}
	publicV1, publicV2 := []map[string]any{}, []map[string]any{}
	decisions := []map[string]any{}
	reviews := []map[string]any{}
	legacyBindings := []map[string]any{}
	currentBindings := []map[string]any{}
	newExpr := `tier("yc_native_cost_plus20", u("vendor_credits") * 1.2 / 7.3)`
	requestSHA := fmt.Sprintf("%x", sha256.Sum256(requestRaw))
	responseSHA := fmt.Sprintf("%x", sha256.Sum256(responseRaw))
	for _, contract := range contracts {
		rowRequestSHA, rowResponseSHA := requestSHA, responseSHA
		if currentScope && in.PerModelQuoteEvidence != nil {
			if _, priced := quotes[contract.NativeID]; priced {
				proof, found := in.PerModelQuoteEvidence[contract.NativeID]
				require.True(t, found, contract.NativeID)
				require.True(t, validMediaReviewDigest(proof.RequestSHA256) && validMediaReviewDigest(proof.ResponseSHA256), contract.NativeID)
				rowRequestSHA, rowResponseSHA = proof.RequestSHA256, proof.ResponseSHA256
			}
		}
		def := model.ModelConfiguration{ModelName: contract.ID, Kind: contract.Kind, DisplayName: contract.Name, Enabled: true, Routes: []model.ModelConfigurationRoute{{ChannelID: 46, Group: "default", UpstreamModel: contract.ID, Enabled: true}, {ChannelID: 46, Group: "product", UpstreamModel: contract.ID, Enabled: true}}, Pricing: model.PricingValues{}}
		legacy, hasLegacyAdapter := ycapi.Lookup(contract.ID)
		legacyExists := legacyNames[contract.ID]
		if legacyExists {
			require.True(t, hasLegacyAdapter, contract.ID)
		}
		previous, exists := old[contract.ID]
		if currentScope {
			require.True(t, exists, "current scope must preserve every existing native definition: %s", contract.ID)
		}
		if exists && (legacyExists || currentScope) {
			raw, e := common.Marshal(previous)
			require.NoError(t, e)
			require.NoError(t, common.Unmarshal(raw, &def))
			if legacyExists {
				require.Equal(t, contract.Kind, legacy.Kind)
				legacyBindings = append(legacyBindings, map[string]any{"model": contract.ID, "parameters_sha256": MediaGenerationDigest(previous.Parameters), "old_pricing": previous.Pricing, "original_routes": previous.Routes})
			}
			if currentScope {
				currentBindings = append(currentBindings, map[string]any{"model": contract.ID, "parameters_sha256": MediaGenerationDigest(previous.Parameters), "pricing_sha256": MediaGenerationDigest(previous.Pricing), "routes_sha256": MediaGenerationDigest(previous.Routes)})
			}
		}
		def.Enabled = true
		def.DisplayName = contract.Name
		def.Source = "2026-11-29 原生合同与免费估价审核；按后台报价执行，未逐型号收费实测。"
		expr := newExpr
		if currentScope {
			def.DisplayName = previous.DisplayName
			def.Source = previous.Source + "\n" + reviewDate + " 当前原生合同、免费整单上限及冻结换算复核；仅本地配置候选，实际收费仍须通过运行时毛差规则。"
			var ok bool
			expr, ok = previous.Pricing["billing_setting.billing_expr"].(string)
			require.True(t, ok, contract.ID)
			require.NotEmpty(t, expr, contract.ID)
			if variants, ok := previous.Pricing["billing_setting.plugin_billing_expr"].(map[string]any); ok {
				if override, ok := variants["ycapi"].(string); ok {
					expr = override
				}
			}
		}
		if !currentScope && contract.NativeID == "wan-3-0" {
			expr = `u("input_image_count") == 0 && u("input_video_seconds") == 0 && u("input_audio_seconds") == 0 ? (u("resolution") == "480p" ? tier("wan3_official480", u("total_output_seconds") * 0.3 / 7.3) : (u("resolution") == "720p" ? tier("wan3_official720", u("total_output_seconds") * 0.6 / 7.3) : tier("wan3_official1080", u("total_output_seconds") * 1.2 / 7.3))) : (` + newExpr + `)`
		}
		if legacyExists && !currentScope {
			oldExpr, ok := def.Pricing["billing_setting.billing_expr"].(string)
			require.True(t, ok, contract.ID)
			require.NotEmpty(t, oldExpr)
			expr = `u("spec") == "media-v2" ? (` + expr + `) : (` + oldExpr + `)`
			if variants, ok := def.Pricing["billing_setting.plugin_billing_expr"].(map[string]any); ok {
				require.NotContains(t, variants, "ycapi", "handle an existing explicit plugin override before changing this model")
			}
		}
		if !currentScope {
			def.Pricing["billing_setting.billing_mode"] = "tiered_expr"
			def.Pricing["billing_setting.billing_expr"] = expr
		}
		review := map[string]any{"request_id": in.RequestID, "model": contract.ID, "native_id": contract.NativeID, "contract_sha256": MediaGenerationDigest(contract), "upstream_openapi_sha256": "6405eba9b29f2227a55218021805392f323f03d13511af6c654acedc80a54a31", "parameter_policy": "reviewed_contract", "lane_policy": "reviewed_model_scheduler", "qualification_basis": "Current source contract, primary protocol, legitimate free estimates; NOT model-by-model paid qualification", "paid_generation_submissions": 0, "ordinary_groups": []string{"default", "product"}, "yunshu_managed_zero_ratio_not_changed": true}
		if currentScope {
			review["prior_protocol_reference_sha256"] = review["upstream_openapi_sha256"]
			delete(review, "upstream_openapi_sha256")
			review["prior_protocol_reference_note"] = "Historical protocol reference only; not fresh OpenAPI or official-price evidence obtained in this scope"
		}
		if index, ok := quotes[contract.NativeID]; ok {
			review["free_batch_index"] = index
			review["free_request_sha256"] = rowRequestSHA
			review["free_response_sha256"] = rowResponseSHA
			if currentScope && in.PerModelQuoteEvidence != nil {
				review["derived_request_manifest_sha256"], review["derived_response_manifest_sha256"] = requestSHA, responseSHA
			}
			review["actual_selected_lane"] = requests.Items[index].Lane
		} else {
			if currentScope {
				require.NotEmpty(t, in.CurrentBlockers[contract.NativeID], "unpriced current models require precise current evidence: %s", contract.ID)
				review["current_quote_blocker"] = in.CurrentBlockers[contract.NativeID]
			} else {
				require.Equal(t, "grok-imagine-1-5-7tu-special", contract.NativeID)
				review["current_quote_blocker"] = "Upstream graylisted both tested text3s and reference6s; no invented baseline cost, runtime free quote must succeed before any funding"
			}
		}
		qualification := MediaGenerationDigest(review)
		legacyPolicy := "native_only"
		if legacyExists {
			legacyPolicy = "preserve"
		}
		if currentScope {
			require.NotNil(t, def.MediaExecution, contract.ID)
			def.MediaExecution.QualificationSHA256, def.MediaExecution.ContractSHA256, def.MediaExecution.CheckedAt = qualification, MediaGenerationDigest(contract), reviewDate
			if policy := def.MediaExecution.RetailPolicy; policy != nil && policy.Policy != "disabled" {
				// This new review cannot renew a superseded official-loss grant.
				// The prospective strict quote policy is the only margin authority.
				def.MediaExecution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "disabled"}
			}
			if policy := def.MediaExecution.BatchPolicy; policy != nil && policy.Policy != "disabled" {
				policy.QualificationSHA256, policy.ContractSHA256, policy.ExpressionSHA256 = qualification, MediaGenerationDigest(contract), billingexpr.ExprHashString(expr)
			}
		} else {
			def.MediaExecution = &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LegacyPolicy: legacyPolicy, LanePolicy: "reviewed_model_scheduler", Intents: ycapi.MediaContractIntents(contract), QualificationSHA256: qualification, ContractSHA256: MediaGenerationDigest(contract), CheckedAt: reviewDate, ParameterPolicy: "reviewed_contract", RetailPolicy: &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "disabled"}, BatchPolicy: &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "disabled"}}
		}
		if !currentScope && contract.NativeID == "wan-3-0" {
			rules := []model.ModelMediaOfficialRateRule{}
			for i, res := range []string{"480p", "720p", "1080p"} {
				rules = append(rules, model.ModelMediaOfficialRateRule{OfficialModel: contract.NativeID, OfficialSKU: "wan3.0-video", OfficialRegion: "cn-beijing", Currency: "CNY", SourceURL: "https://help.aliyun.com/zh/model-studio/wan3-0-video", Resolution: res, CNYPerSecond: []string{"0.3", "0.6", "1.2"}[i], Meter: "total_output_seconds", AssetPolicy: "none"})
			}
			def.MediaExecution.RetailPolicy = &model.ModelMediaRetailPolicy{SchemaVersion: 1, Policy: "reviewed_official_rate", ExpressionSHA256: billingexpr.ExprHashString(expr), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: qualification, EvidenceSHA256: in.OfficialSHA, CheckedAt: "2026-11-29", RateRules: rules}
		}
		if count, ok := contract.Parameters["count"]; ok && !currentScope {
			require.NotNil(t, count.Maximum)
			modes := []string{}
			for _, v := range contract.Parameters["mode"].Enum {
				allowed := true
				for _, o := range contract.Parameters["mode"].Options {
					if MediaGenerationDigest(o.Value) == MediaGenerationDigest(v) && o.Available != nil && !*o.Available {
						allowed = false
					}
				}
				if allowed {
					modes = append(modes, v.(string))
				}
			}
			def.MediaExecution.BatchPolicy = &model.ModelMediaBatchPolicy{SchemaVersion: 1, Policy: "reviewed_native_whole_order", MaxCount: int(*count.Maximum), Meter: "output_count", Modes: modes, AdmissionUnit: "native_operation", DurationBasis: "unmetered", OutputContract: "ordered_unique_media_payloads_v1", ExpressionSHA256: billingexpr.ExprHashString(expr), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: qualification, EvidenceSHA256: MediaGenerationDigest([]any{review, "documented native whole order billing and ordered typed main outputs; ambiguous layered grouping remains unknown"}), CheckedAt: "2026-11-29"}
		}
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), contract.ID)
		decision := map[string]any{"model": contract.ID, "kind": contract.Kind, "formula": "actual original operation supplier CREDIT cost times1.2; private frozen account conversion, bounded by accepted quote", "paid_qualified_this_scope": false, "declared_intents": def.MediaExecution.Intents, "contract_sha256": MediaGenerationDigest(contract), "review_sha256": qualification}
		if currentScope {
			decision["formula"] = "Preserve proven profitable raw tariff; otherwise frozen cost-plus20 with required positive quota margin; see exact per-row policy/expression"
		}
		if index, ok := quotes[contract.NativeID]; ok {
			req, estimate := requests.Items[index], estimates[contract.NativeID]
			params := maps.Clone(req.Params)
			if _, declared := contract.Parameters["video_total_duration_sec"]; !declared {
				delete(params, "video_total_duration_sec")
			}
			normalized, e := ycapi.ValidateMediaContractParams(contract.ID, params, metadata)
			require.NoError(t, e, contract.ID)
			intent := ycapi.MediaIntentText
			for _, candidate := range ycapi.MediaContractIntents(contract) {
				_, e := ycapi.BuildMediaRuntimeRequest(contract.ID, normalized, req.Lane, "quote-only-configuration-review", ycapi.MediaRuntimeIntent(candidate))
				if e == nil {
					intent = ycapi.MediaRuntimeIntent(candidate)
					break
				}
			}
			_, e = ycapi.BuildMediaRuntimeRequest(contract.ID, normalized, req.Lane, "quote-only-configuration-review", intent)
			require.NoError(t, e, contract.ID)
			require.NoError(t, validateMediaGenerationQuoteSemantics(contract, normalized, estimate, mediaGenerationUsage(contract, normalized, metadata, intent)), contract.ID)
			require.NoError(t, mediaGenerationVerifyPinnedEstimate(contract, req.Lane, estimate), contract.ID)
			vendor, e := mediaGenerationVendorQuote(estimate, req.Lane, in.PerUSD)
			require.NoError(t, e, contract.ID)
			facts := mediaGenerationUsage(contract, normalized, metadata, intent)
			facts["vendor_credits"], e = mediaGenerationSemanticNumber(estimate["effective_total_rmb"])
			require.NoError(t, e)
			facts["vendor_credits"] = facts["vendor_credits"].(decimal.Decimal).InexactFloat64()
			if currentScope {
				maximum, err := decimal.NewFromString(vendor.MaximumCredits)
				require.NoError(t, err)
				facts["vendor_credits"] = maximum.InexactFloat64()
			}
			_, e = mediaGenerationBatchUsage(def, contract, normalized, facts, expr)
			require.NoError(t, e, contract.ID)
			usageSchema, _ := plugin.Meta.UsageForModels(contract.ID)
			require.Len(t, facts, len(usageSchema), contract.ID)
			selection := map[string]any{}
			fields, e := ycapi.AssetFields(contract)
			require.NoError(t, e)
			for name, v := range normalized {
				f, declared := contract.Parameters[name]
				if declared && !slices.ContainsFunc(fields, func(a ycapi.MediaAssetField) bool { return a.Name == name }) && slices.Contains([]string{"enum", "int", "bool"}, f.Type) {
					selection[name] = v
				}
			}
			basis, _ := estimate["price_basis"].(map[string]any)
			billingUnit, _ := basis["billing_unit"].(string)
			quantity := float64(1)
			if billingUnit == "per_second" {
				quantity, _ = facts["seconds"].(float64)
				require.Positive(t, quantity, contract.ID)
			} else if contract.Kind == "video" {
				billingUnit = "per_video"
			} else {
				billingUnit = "per_call"
			}
			materialCounts := map[string]float64{"image_count": facts["input_image_count"].(float64), "video_seconds": facts["input_video_seconds"].(float64), "audio_seconds": facts["input_audio_seconds"].(float64)}
			for ref, meta := range metadata {
				for _, v := range normalized {
					if strings.Contains(fmt.Sprint(v), ref) {
						if meta.Kind == "video" {
							materialCounts["video_count"]++
						}
						if meta.Kind == "audio" {
							materialCounts["audio_count"]++
						}
						break
					}
				}
			}
			def.MediaExecution.PriceExamples = &model.ModelMediaPriceExamples{SchemaVersion: 1, LaneID: req.Lane, ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: qualification, ExpressionSHA256: billingexpr.ExprHashString(expr), MetadataSHA256: MediaGenerationPriceExampleMetadataSHA(def, usageSchema), CheckedAt: reviewDate, CostConversion: in.CostConversion, Rows: []model.ModelMediaPriceExample{{ID: "reviewed-baseline-" + strings.ReplaceAll(reviewDate, "-", ""), Parameters: selection, BillingUnit: billingUnit, Quantity: quantity, UsageFacts: facts, QuoteRequestSHA256: rowRequestSHA, QuoteResponseSHA256: rowResponseSHA, MaterialQuantities: materialCounts}}}
			_, retail, _, e := mediaGenerationRetail(expr, facts, 1)
			if currentScope {
				policy, _, total, err := buildMediaGenerationStrictMargin(expr, facts, 1, vendor)
				require.NoError(t, err, contract.ID)
				retail, e = total, nil
				decision["strict_margin_policy"] = policy.Policy
				decision["retail_raw_expression_preserved"] = MediaGenerationDigest(previous.Pricing) == MediaGenerationDigest(def.Pricing)
			}
			require.NoError(t, e)
			decision["baseline_parameters"] = selection
			decision["material_quantities"] = materialCounts
			decision["supplier_reported_estimated_CREDIT"] = estimate["effective_total_rmb"]
			decision["supplier_exact_lane_ceiling_CREDIT"] = vendor.MaximumCredits
			decision["retail_baseline_cny"] = retail.String()
			decision["quote_total_is_ceiling_not_multiplied_again"] = true
			decision["billing_unit"] = billingUnit
			decision["quantity"] = quantity
		} else {
			if currentScope {
				decision["current_blocker"] = in.CurrentBlockers[contract.NativeID]
			} else {
				decision["current_blocker"] = "upstream graylisted: no verified current baseline price"
			}
		}
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def), contract.ID)
		schema, e := mediaGenerationConfiguredSchema(contract, mediaGenerationNativeControls(def), mediaGenerationBatchMaximum(def, contract, expr))
		require.NoError(t, e)
		projectedFields, e := mediaGenerationCatalogAssetFields(contract, schema)
		require.NoError(t, e)
		intents := mediaGenerationCatalogIntents(contract.Kind, def.MediaExecution.Intents, projectedFields)
		for _, version := range []bool{false, true} {
			price, e := mediaGenerationSpecificationPricing(def, contract, expr, 1, version)
			require.NoError(t, e, contract.ID)
			if _, ok := quotes[contract.NativeID]; ok && version && in.CostConversion != nil {
				require.NotNil(t, price, contract.ID)
			}
			entry := mediaGenerationCatalogEntry(def, contract, MediaGenerationDigest(def), schema, projectedFields, intents, price)
			require.NotNil(t, entry, contract.ID)
			clientContext, _ := gin.CreateTestContext(httptest.NewRecorder())
			clientContext.Request = httptest.NewRequest(http.MethodGet, "/v1/media-v2/models", nil)
			batchVersion := "1"
			if version {
				batchVersion = "2"
			}
			clientContext.Request.Header.Set(MediaGenerationBatchClientVersionHeader, batchVersion)
			if quantity := mediaGenerationClientQuantity(clientContext, def, contract, expr); quantity != nil {
				entry["quantity"] = quantity
			}
			if version {
				publicV2 = append(publicV2, entry)
			} else {
				publicV1 = append(publicV1, entry)
			}
		}
		defs = append(defs, def)
		decisions = append(decisions, decision)
		reviews = append(reviews, review)
	}
	require.Len(t, defs, 75)
	require.Len(t, legacyBindings, 16)
	if currentScope {
		require.Len(t, currentBindings, 75)
	}
	document := map[string]any{"request_id": in.RequestID, "classification": "ACTUAL_GO_REVIEWED_CANDIDATE_CONFIG_AND_ACTUAL_FREE_BASELINE_PRICES_NOT_YET_PUBLISHED_NOT_PAID_QUALIFICATION", "input_sha256": fmt.Sprintf("%x", sha256.Sum256(inputRaw)), "definitions": defs, "decisions": decisions, "review_evidence": reviews, "preserved_legacy_bindings": legacyBindings, "v1": map[string]any{"success": true, "data": map[string]any{"models": publicV1, "capabilities": MediaGenerationCatalogCapabilities(DefaultMediaGenerationMaxUploadBytes)}}, "v2": map[string]any{"success": true, "data": map[string]any{"models": publicV2, "capabilities": MediaGenerationCatalogCapabilities(DefaultMediaGenerationMaxUploadBytes)}}, "actual_free_priced": 74, "currently_graylisted": 1, "new_paid_submissions": 0, "production_mutations": 0}
	if currentScope {
		document["review_only"], document["can_apply"], document["preserved_current_bindings"] = true, false, currentBindings
		document["actual_free_priced"], document["currently_graylisted"] = len(quotes), len(contracts)-len(quotes)
	}
	raw, e := common.Marshal(document)
	require.NoError(t, e)
	file, e := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require.NoError(t, e)
	_, e = file.Write(raw)
	require.NoError(t, e)
	require.NoError(t, file.Close())
	t.Logf("reviewed candidate%d, price%d, unavailable%d, legacy%d; output %s", len(defs), len(quotes), len(contracts)-len(quotes), len(legacyBindings), output)
}

func TestNativeOnlyCaptureRequiresVerifiedQuoteEvenAfterPreparation(t *testing.T) {
	const name = "ycapi-seedance-2-0-promo"
	capture := modelConfigurationCapture{Name: name, Version: "synthetic-current-version", Record: &model.PublishedModelConfiguration{Definition: model.ModelConfiguration{ModelName: name, Kind: "video", MediaExecution: &model.ModelMediaExecutionConfiguration{LegacyPolicy: "native_only"}}}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"mediaGenerationV2":{"kind":"video"}}`))
	c.Set(modelConfigurationCaptureKey, capture)
	for _, marker := range []any{nil, map[string]any{"Model": name}, mediaGenerationContext{Quote: model.MediaGenerationQuote{Model: name, ModelConfigVersion: "different"}}} {
		c.Set(mediaGenerationPrivateContextKey, marker)
		err := CaptureModelConfiguration(c, name)
		require.NotNil(t, err)
		assert.Equal(t, "native_tool_required", string(err.GetErrorCode()))
		assert.Equal(t, "rejected-before-billing", c.Writer.Header().Get(ModelConfigurationResultHeader))
	}
	c.Set(mediaGenerationPrivateContextKey, mediaGenerationContext{Quote: model.MediaGenerationQuote{Model: name, ModelConfigVersion: capture.Version}})
	require.Nil(t, CaptureModelConfiguration(c, name), "only the verified native model/version context authorizes the shared charging pipeline")
	_, legacy := ycapi.Lookup(name)
	require.True(t, legacy)
	previous := capture.Record.Definition
	older := model.ModelConfiguration{ModelName: name, Kind: "video", MediaExecution: &model.ModelMediaExecutionConfiguration{}}
	model.InheritMissingMediaExecutionControls(&older, previous)
	assert.Equal(t, "native_only", older.MediaExecution.LegacyPolicy, "old dashboard omissions cannot reopen legacy charging")
	older.MediaExecution.LegacyPolicy = "preserve"
	model.InheritMissingMediaExecutionControls(&older, previous)
	assert.Equal(t, "preserve", older.MediaExecution.LegacyPolicy)
	contract, ok := ycapi.LookupMediaContract(name)
	require.True(t, ok)
	definition := model.ModelConfiguration{ModelName: name, Kind: contract.Kind, MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, LaneID: contract.NativeID + "@synthetic:only", LegacyPolicy: "preserve", ParameterPolicy: "reviewed_contract", Intents: ycapi.MediaContractIntents(contract), ContractSHA256: MediaGenerationDigest(contract), QualificationSHA256: strings.Repeat("a", 64), CheckedAt: "2026-11-29"}}
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(definition))
	processing, ok := ycapi.LookupMediaContract("ycapi-aliyun-image-superres")
	require.True(t, ok)
	_, legacy = ycapi.Lookup(processing.ID)
	require.False(t, legacy)
	definition.ModelName, definition.Kind = processing.ID, processing.Kind
	definition.MediaExecution.ContractSHA256 = MediaGenerationDigest(processing)
	definition.MediaExecution.Intents = ycapi.MediaContractIntents(processing)
	require.Error(t, model.ValidateModelMediaExecutionConfiguration(definition), "preserve cannot invent a legacy adapter")
	definition.MediaExecution.LegacyPolicy = "native_only"
	require.NoError(t, model.ValidateModelMediaExecutionConfiguration(definition))

	engine := gin.New()
	engine.POST("/v1/media-v2/quotes", func(c *gin.Context) {
		c.Set(modelConfigurationCaptureKey, capture)
		require.Nil(t, CaptureMediaGenerationConfiguration(c, name), "registered native free preparation remains available")
		err := CaptureModelConfiguration(c, name)
		require.NotNil(t, err, "a prepared cache does not grant charging permission")
		assert.Equal(t, "native_tool_required", string(err.GetErrorCode()))
		c.Status(http.StatusNoContent)
	})
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/media-v2/quotes", nil))
	assert.NotNil(t, CaptureMediaGenerationConfiguration(c, name), "a legacy handler cannot call the native preparation escape hatch")
}

func TestMediaGenerationExactPublishedContractFlowsThroughParameterPreparation(t *testing.T) {
	previous, err := ycapi.PreviousMediaContracts()
	require.NoError(t, err)
	var old ycapi.MediaContract
	for _, contract := range previous {
		if contract.ID == "ycapi-gemini-3.1-flash-image" {
			old = contract
		}
	}
	require.NotEmpty(t, old.ID)
	current, ok := ycapi.LookupMediaContract(old.ID)
	require.True(t, ok)
	makeDefinition := func(contract ycapi.MediaContract) model.ModelConfiguration {
		return model.ModelConfiguration{ModelName: contract.ID, Kind: contract.Kind, Enabled: true,
			MediaExecution: &model.ModelMediaExecutionConfiguration{SchemaVersion: 1, ParameterPolicy: "reviewed_contract", LaneID: contract.NativeID + "@synthetic:only",
				QualificationSHA256: strings.Repeat("a", 64), ContractSHA256: mediaGenerationContractSHA(contract), CheckedAt: "2026-12-18", Intents: ycapi.MediaContractIntents(contract)}}
	}
	for _, tc := range []struct {
		contract ycapi.MediaContract
		size     string
	}{{old, "1K"}, {current, "2K"}} {
		def := makeDefinition(tc.contract)
		require.NoError(t, model.ValidateModelMediaExecutionConfiguration(def))
		record := model.PublishedModelConfiguration{Definition: def}
		resolved, err := validateMediaGenerationRecord(def.ModelName, record, true)
		require.NoError(t, err)
		assert.Equal(t, def.MediaExecution.ContractSHA256, mediaGenerationContractSHA(resolved))
		schema, err := mediaGenerationConfiguredSchema(resolved, nil)
		require.NoError(t, err)
		assert.Equal(t, tc.size, schema["properties"].(map[string]any)["size"].(map[string]any)["default"])
		input := map[string]any{"mode": "text-to-image", "prompt": "Synthetic rolling-parameter check"}
		before := MediaGenerationDigest(input)
		params, _, err := prepareMediaNativeParameters(context.Background(), nil, MediaNativeRoute{}, old.ID, input, def, nil, ycapi.MediaIntentText, "", false)
		require.NoError(t, err)
		assert.Equal(t, tc.size, params["size"])
		assert.Equal(t, before, MediaGenerationDigest(input))
		// Material byte admission uses the captured object, not the current ID
		// lookup; explicit mismatched/unknown contracts have no fallback.
		_, ok := mediaGenerationAssetContract(old.ID, []ycapi.MediaContract{tc.contract})
		assert.True(t, ok)
		modified := tc.contract
		modified.Name += " unregistered"
		_, ok = mediaGenerationAssetContract(old.ID, []ycapi.MediaContract{modified})
		assert.False(t, ok)
	}
	def := makeDefinition(old)
	def.MediaExecution.ContractSHA256 = strings.Repeat("0", 64)
	assert.Error(t, model.ValidateModelMediaExecutionConfiguration(def))
	_, err = validateMediaGenerationRecord(old.ID, model.PublishedModelConfiguration{Definition: def}, true)
	assert.Error(t, err)
}
