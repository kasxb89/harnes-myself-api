package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/alicebob/miniredis/v2"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const fixtureOperationID = "123e4567-e89b-42d3-a456-426614174000"

func baseArguments(mode string) []string {
	return []string{"--mode", mode, "--dialect", "postgres", "--log-dialect", "same", "--user-id", "7", "--task-ids", "11", "--operation-id", fixtureOperationID}
}

func TestMutatingModeRequiresFrozenExplicitSelection(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{"apply flag absent", append(baseArguments("apply"), "--manifest", "/synthetic/frozen.json", "--authorization-sha256", strings.Repeat("a", 64), "--manifest-sha256", strings.Repeat("b", 64))},
		{"apply flag on inspect", append(baseArguments("inspect"), "--apply-exact-platform-manifest")},
		{"cache flag absent", append(baseArguments("invalidate-cache"), "--manifest", "/synthetic/frozen.json", "--authorization-sha256", strings.Repeat("a", 64), "--manifest-sha256", strings.Repeat("b", 64))},
		{"cache must not apply funding", append(baseArguments("invalidate-cache"), "--invalidate-exact-platform-cache", "--apply-exact-platform-manifest")},
		{"apply must not invalidate cache", append(baseArguments("apply"), "--apply-exact-platform-manifest", "--invalidate-exact-platform-cache")},
		{"cache flag on status", append(baseArguments("status"), "--invalidate-exact-platform-cache")},
		{"status cannot consume manifest", append(baseArguments("status"), "--manifest", "/synthetic/frozen.json")},
		{"status cannot broaden funding sources", append(baseArguments("status"), "--original-funding-sources")},
		{"inspection needs authorization", append(baseArguments("inspect"), "--manifest", "/synthetic/frozen.json")},
		{"unsorted selection", append(baseArguments("status"), "--task-ids", "12,11")},
		{"duplicate selection", append(baseArguments("status"), "--task-ids", "11,11")},
		{"noncanonical selection", append(baseArguments("status"), "--task-ids", "011")},
		{"operation cannot be implicit", append(baseArguments("status"), "--operation-id", "")},
		{"unbounded timeout", append(baseArguments("status"), "--timeout", "4m")},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(test.args, &out); err == nil {
				t.Fatal("invalid selection reached executable mode")
			}
			if out.Len() != 0 {
				t.Fatal("invalid selection produced an operation result")
			}
		})
	}
}

func syntheticReceipt(input model.MediaPlatformRefundInput) model.MediaPlatformRefund {
	raw, _ := common.Marshal(input)
	sum := sha256.Sum256(raw)
	return model.MediaPlatformRefund{
		ID: 23, TaskDBID: input.TaskDBID, TaskID: input.TaskID, UserID: input.UserID, TokenID: input.TokenID, ChannelID: input.ChannelID,
		FundingRequestRowID: 29, FundingRequestID: input.FundingRequestID, Purpose: input.Purpose,
		Resolution: model.MediaPlatformUndeliveredRefunded, OperationID: input.OperationID,
		AuthorizationSHA256: input.AuthorizationSHA256, ManifestSHA256: input.ManifestSHA256, InputSHA256: hex.EncodeToString(sum[:]),
		OriginalTaskIdentitySHA256: input.ExpectedTaskIdentitySHA256, OriginalTokenKeySHA256: input.ExpectedTokenKeySHA256,
		OriginalAllocationsSHA256: input.ExpectedAllocationsSHA256, OriginalLogEvidenceSHA256: input.ExpectedLogEvidenceSHA256,
		OriginalQuota: int64(input.ExpectedQuota), OriginalPaidQuota: input.ExpectedPaidQuota, OriginalGiftQuota: input.ExpectedGiftQuota,
		OriginalUnknownQuota: input.ExpectedUnknownQuota, OriginalCashCNY: input.ExpectedCashCNY,
		OriginalFundingEventID: input.ExpectedOriginalFundingEventID, RefundEventID: 31,
		TokenRemainQuotaRefund: *input.Accounting.TokenRemainQuotaRefund, TokenUsedQuotaReversal: *input.Accounting.TokenUsedQuotaReversal,
		UserUsedQuotaReversal: *input.Accounting.UserUsedQuotaReversal, ChannelUsedQuotaReversal: *input.Accounting.ChannelUsedQuotaReversal,
		ProviderStatusAtRefund: model.TaskStatusUnknown,
	}
}

func TestCachePhaseRequiresCompleteExactFrozenReceipts(t *testing.T) {
	m, _ := syntheticManifest()
	input := m.Inspection.Inputs[0]
	input.ManifestSHA256 = strings.Repeat("f", 64)
	receipt := syntheticReceipt(input)
	if err := qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, []model.MediaPlatformRefund{receipt}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*model.MediaPlatformRefund)
	}{
		{"wrong operation", func(r *model.MediaPlatformRefund) { r.OperationID = "wrong" }},
		{"wrong user", func(r *model.MediaPlatformRefund) { r.UserID++ }},
		{"wrong original task", func(r *model.MediaPlatformRefund) { r.TaskDBID++ }},
		{"wrong manifest", func(r *model.MediaPlatformRefund) { r.ManifestSHA256 = strings.Repeat("e", 64) }},
		{"wrong authorization", func(r *model.MediaPlatformRefund) { r.AuthorizationSHA256 = strings.Repeat("e", 64) }},
		{"wrong input digest", func(r *model.MediaPlatformRefund) { r.InputSHA256 = strings.Repeat("e", 64) }},
		{"no closing refund event", func(r *model.MediaPlatformRefund) { r.RefundEventID = 0 }},
		{"wrong funding", func(r *model.MediaPlatformRefund) { r.FundingRequestID = "other" }},
		{"wrong cash", func(r *model.MediaPlatformRefund) { r.OriginalCashCNY = "2" }},
		{"not platform resolution", func(r *model.MediaPlatformRefund) { r.Resolution = "provider_failure" }},
		{"provider unknown retained", func(r *model.MediaPlatformRefund) { r.ProviderStatusAtRefund = "FAILURE" }},
		{"wrong token reversal", func(r *model.MediaPlatformRefund) { r.TokenUsedQuotaReversal++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := receipt
			test.change(&changed)
			if err := qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, []model.MediaPlatformRefund{changed}); err == nil {
				t.Fatal("mismatched cache qualification accepted")
			}
		})
	}
	if err := qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, nil); err == nil {
		t.Fatal("partial receipts accepted")
	}
	if err := qualifyCacheReceipts([]model.MediaPlatformRefundInput{input, input}, []model.MediaPlatformRefund{receipt, receipt}); err == nil {
		t.Fatal("duplicate receipts accepted")
	}
	input.Accounting.UserUsedQuotaReversal = nil
	if err := qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, []model.MediaPlatformRefund{receipt}); err == nil {
		t.Fatal("missing accounting accepted")
	}
}

func TestCacheConfigurationRequiresExplicitOriginalSecretWithoutLeakingURL(t *testing.T) {
	for _, pair := range [][3]string{
		{"", "original", ""},
		{"redis://synthetic.invalid:6379/0", "", ""},
		{"redis://synthetic.invalid:6379/0", "", "random_string"},
		{"http://private-user:private-password@private-host/0", "original", ""},
	} {
		_, _, err := cacheConnectionOptions(pair[0], pair[1], pair[2], textSHA256("original"))
		if err == nil || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "synthetic.invalid") {
			t.Fatal("invalid or private Redis configuration was accepted or disclosed")
		}
	}
	opt, secret, err := cacheConnectionOptions("redis://synthetic.invalid:6379/0", "original-crypto", "original-session", textSHA256("original-crypto"))
	if err != nil || secret != "original-crypto" || opt.MaxRetries != -1 || opt.PoolSize != 1 || opt.ReadTimeout <= 0 || opt.ReadTimeout > 3e9 {
		t.Fatal("original crypto secret or finite Redis options not retained")
	}
	_, secret, err = cacheConnectionOptions("redis://synthetic.invalid:6379/0", "", "original-session", textSHA256("original-session"))
	if err != nil || secret != "original-session" {
		t.Fatal("original runtime session-secret fallback not retained")
	}
	for _, expected := range []string{"", strings.Repeat("A", 64), textSHA256("different-secret")} {
		if _, _, err := cacheConnectionOptions("redis://synthetic.invalid:6379/0", "original-crypto", "original-session", expected); err == nil {
			t.Fatal("missing, noncanonical or mismatching independently frozen secret digest accepted")
		}
	}
	args := append(baseArguments("invalidate-cache"), "--invalidate-exact-platform-cache", "--manifest", "/synthetic/frozen.json", "--authorization-sha256", strings.Repeat("a", 64), "--manifest-sha256", strings.Repeat("b", 64))
	if _, err := parseOptions(args); err != nil {
		t.Fatal(err)
	}
}

func textSHA256(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func syntheticManifest() (*refundManifest, options) {
	q, zero := int64(100), int64(0)
	o := options{mode: "apply", userID: 7, operationID: fixtureOperationID, authorizationSHA: strings.Repeat("a", 64), taskIDs: []int64{11}}
	input := model.MediaPlatformRefundInput{
		TaskDBID: 11, TaskID: "synthetic-original-task", UserID: 7, TokenID: 9, ChannelID: 13,
		FundingRequestID: "synthetic-original-funding", Purpose: "relay", OperationID: fixtureOperationID,
		AuthorizationSHA256: o.authorizationSHA, ExpectedTaskIdentitySHA256: strings.Repeat("b", 64),
		ExpectedTokenKeySHA256: strings.Repeat("c", 64), ExpectedAllocationsSHA256: strings.Repeat("d", 64),
		ExpectedQuota: 100, ExpectedPaidQuota: 100, ExpectedCashCNY: "1.25", ExpectedOriginalFundingEventID: 17,
		Accounting: model.MediaPlatformRefundAccounting{TokenRemainQuotaRefund: &q, TokenUsedQuotaReversal: &q, UserUsedQuotaReversal: &zero, ChannelUsedQuotaReversal: &zero},
	}
	evidence := model.MediaPlatformRefundAccountingEvidence{TaskDBID: input.TaskDBID, TaskID: input.TaskID, FundingRequestID: input.FundingRequestID, ExecutionRequestID: "synthetic-original-execution", OriginalErrorLogID: 19, OriginalErrorCode: "fail_to_fetch_task", OriginalHTTPStatus: 400}
	raw, _ := common.Marshal(evidence)
	sum := sha256.Sum256(raw)
	input.ExpectedLogEvidenceSHA256 = hex.EncodeToString(sum[:])
	return &refundManifest{SchemaVersion: 1, OperationID: o.operationID, AuthorizationSHA256: o.authorizationSHA, UserID: o.userID, TaskDBIDs: o.taskIDs, Inspection: &model.MediaPlatformRefundInspection{Inputs: []model.MediaPlatformRefundInput{input}, Evidence: []model.MediaPlatformRefundAccountingEvidence{evidence}}}, o
}

func exactBytes(t *testing.T, m *refundManifest, o options) ([]byte, options) {
	t.Helper()
	data, err := common.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	o.manifestSHA = hex.EncodeToString(sum[:])
	return data, o
}

func TestFrozenManifestPreservesAuthorizationAndAccounting(t *testing.T) {
	m, o := syntheticManifest()
	data, o := exactBytes(t, m, o)
	decoded, err := decodeManifest(data, o)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Inspection.Inputs[0].ManifestSHA256 != "" {
		t.Fatal("file hash became self-referential")
	}
	require.NotContains(t, string(data), "original_create_observation_sha256", "existing 400 manifest bytes must omit the additive 402 evidence field")
	require.NotContains(t, string(data), "original_funding_sources", "existing paid-only manifest bytes must remain unchanged")
	for _, test := range []struct {
		name   string
		change func(*refundManifest)
	}{
		{"different authorization", func(m *refundManifest) { m.Inspection.Inputs[0].AuthorizationSHA256 = strings.Repeat("e", 64) }},
		{"different original task", func(m *refundManifest) { m.Inspection.Inputs[0].TaskDBID = 12 }},
		{"different original owner", func(m *refundManifest) { m.Inspection.Inputs[0].UserID = 8 }},
		{"gift must not masquerade as paid refund", func(m *refundManifest) {
			m.Inspection.Inputs[0].ExpectedPaidQuota = 0
			m.Inspection.Inputs[0].ExpectedGiftQuota = 100
		}},
		{"missing usage evidence cannot imply zero", func(m *refundManifest) { m.Inspection.Inputs[0].Accounting.UserUsedQuotaReversal = nil }},
		{"new usage reversal outside this command", func(m *refundManifest) {
			value := int64(100)
			m.Inspection.Inputs[0].Accounting.UserUsedQuotaReversal = &value
		}},
		{"cash must not become unknown", func(m *refundManifest) { m.Inspection.Inputs[0].ExpectedCashCNY = "" }},
		{"changed error evidence", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalErrorLogID++ }},
		{"actual consume cannot be ignored", func(m *refundManifest) { m.Inspection.Evidence[0].ConsumeLogCount = 1 }},
		{"missing evidence cannot imply zero", func(m *refundManifest) { m.Inspection.Evidence = nil }},
		{"file hash must be assigned only in memory", func(m *refundManifest) { m.Inspection.Inputs[0].ManifestSHA256 = strings.Repeat("f", 64) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed, opt := syntheticManifest()
			test.change(changed)
			encoded, opt := exactBytes(t, changed, opt)
			if _, err := decodeManifest(encoded, opt); err == nil {
				t.Fatal("changed original evidence was accepted")
			}
		})
	}
	for _, changed := range [][]byte{append(bytes.Clone(data), '\n'), bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1), bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":1,"unsupported":true`), 1)} {
		sum := sha256.Sum256(changed)
		opt := o
		opt.manifestSHA = hex.EncodeToString(sum[:])
		if _, err := decodeManifest(changed, opt); err == nil {
			t.Fatal("noncanonical or unsupported frozen bytes were accepted")
		}
	}
}

func TestOriginalFundingSourcesRequireExplicitFrozenSelection(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paid, gift int64
		cash       string
	}{
		{"original gift", 0, 100, "0"},
		{"original mixed", 60, 40, "0.75"},
		{"original paid", 100, 0, "1.25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, o := syntheticManifest()
			m.OriginalFundingSources, o.originalFundingSources = true, true
			input := &m.Inspection.Inputs[0]
			input.ExpectedPaidQuota, input.ExpectedGiftQuota, input.ExpectedCashCNY = tc.paid, tc.gift, tc.cash
			data, o := exactBytes(t, m, o)
			decoded, err := decodeManifest(data, o)
			require.NoError(t, err)
			require.True(t, decoded.OriginalFundingSources)
			require.Equal(t, tc.paid, decoded.Inspection.Inputs[0].ExpectedPaidQuota)
			require.Equal(t, tc.gift, decoded.Inspection.Inputs[0].ExpectedGiftQuota)
			require.Equal(t, tc.cash, decoded.Inspection.Inputs[0].ExpectedCashCNY)

			withoutFlag := o
			withoutFlag.originalFundingSources = false
			_, err = decodeManifest(data, withoutFlag)
			require.Error(t, err, "apply/cache must explicitly retain the same funding-source permission")

			m.OriginalFundingSources = false
			data, o = exactBytes(t, m, o)
			_, err = decodeManifest(data, o)
			require.Error(t, err, "a new flag cannot broaden an already frozen legacy manifest")
		})
	}
	args := append(baseArguments("inspect"), "--manifest", "/synthetic/new.json", "--authorization-sha256", strings.Repeat("a", 64), "--original-funding-sources")
	o, err := parseOptions(args)
	require.NoError(t, err)
	require.True(t, o.originalFundingSources)
}

func TestOriginalFundingSourcesRejectUnknownOrConvertedAmounts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*model.MediaPlatformRefundInput)
	}{
		{"source sum missing", func(i *model.MediaPlatformRefundInput) { i.ExpectedPaidQuota, i.ExpectedGiftQuota = 0, 99 }},
		{"source sum exceeds original", func(i *model.MediaPlatformRefundInput) { i.ExpectedPaidQuota, i.ExpectedGiftQuota = 1, 100 }},
		{"negative gift", func(i *model.MediaPlatformRefundInput) { i.ExpectedPaidQuota, i.ExpectedGiftQuota = 101, -1 }},
		{"unknown source", func(i *model.MediaPlatformRefundInput) { i.ExpectedUnknownQuota = 1 }},
		{"unknown cash", func(i *model.MediaPlatformRefundInput) { i.ExpectedCashCNY = "" }},
		{"negative cash", func(i *model.MediaPlatformRefundInput) { i.ExpectedCashCNY = "-1" }},
		{"noncanonical zero cash", func(i *model.MediaPlatformRefundInput) { i.ExpectedCashCNY = "0.00" }},
		{"gift cannot become paid cash", func(i *model.MediaPlatformRefundInput) {
			i.ExpectedPaidQuota, i.ExpectedGiftQuota, i.ExpectedCashCNY = 0, 100, "1"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, o := syntheticManifest()
			m.OriginalFundingSources, o.originalFundingSources = true, true
			tc.change(&m.Inspection.Inputs[0])
			data, o := exactBytes(t, m, o)
			_, err := decodeManifest(data, o)
			require.Error(t, err)
		})
	}
}

func TestOriginalSourceCacheRetainsGiftAndMixedAmounts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paid, gift int64
		cash       string
	}{
		{"gift", 0, 100, "0"},
		{"mixed", 60, 40, "0.75"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := syntheticManifest()
			input := m.Inspection.Inputs[0]
			input.ExpectedPaidQuota, input.ExpectedGiftQuota, input.ExpectedCashCNY = tc.paid, tc.gift, tc.cash
			input.ManifestSHA256 = strings.Repeat("f", 64)
			receipt := syntheticReceipt(input)
			require.NoError(t, qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, []model.MediaPlatformRefund{receipt}))
			receipt.OriginalPaidQuota, receipt.OriginalGiftQuota = 100, 0
			require.Error(t, qualifyCacheReceipts([]model.MediaPlatformRefundInput{input}, []model.MediaPlatformRefund{receipt}), "cache verification must not reinterpret the original source")
		})
	}
}

func reviewedSupplierManifest() (*refundManifest, options) {
	m, o := syntheticManifest()
	m.OriginalFundingSources, o.originalFundingSources = true, true
	input := &m.Inspection.Inputs[0]
	input.ExpectedPaidQuota, input.ExpectedGiftQuota, input.ExpectedCashCNY = 0, 100, "0"
	input.SupplierHistoryProof = &model.MediaPlatformRefundSupplierHistoryProof{
		SchemaVersion: 1, TaskDBID: input.TaskDBID, TaskID: input.TaskID,
		Method: "GET", URL: "https://codebloom.club/api/log/token", HTTPStatus: 200, Success: true,
		CredentialSHA256: strings.Repeat("1", 64), FrozenPluginSourceSHA256: strings.Repeat("2", 64),
		SourceArtifactSHA256: strings.Repeat("3", 64), SourceRecordSHA256: strings.Repeat("4", 64), SourceResponseSHA256: strings.Repeat("5", 64),
		Record: model.MediaPlatformRefundSupplierHistoryRecord{ID: 101, UserID: 103, RequestID: "synthetic-original-provider-request", CreatedAt: 1700000001, ModelName: "synthetic-image-model", Type: 5, Quota: 0, StatusCode: 500, ErrorCode: "get_channel_failed"},
	}
	evidence := &m.Inspection.Evidence[0]
	evidence.OriginalErrorCode, evidence.OriginalHTTPStatus = "image_submission_unconfirmed", 502
	return m, o
}

func reviewedNondeliveryManifest() (*refundManifest, options) {
	m, o := syntheticManifest()
	m.OriginalFundingSources, o.originalFundingSources = true, true
	input := &m.Inspection.Inputs[0]
	input.OperatorNondeliveryReview = &model.MediaPlatformRefundOperatorNondeliveryReview{
		SchemaVersion: 1, TaskDBID: input.TaskDBID, TaskID: input.TaskID,
		OriginalEvidenceSHA256: strings.Repeat("1", 64), SupplierLookupSHA256: strings.Repeat("2", 64), CompensationReviewSHA256: strings.Repeat("3", 64),
		ReviewedAt: 1700000000, ExpiresAt: 1700000900, Reason: "platform_nondelivery_advance",
	}
	evidence := &m.Inspection.Evidence[0]
	evidence.OriginalErrorLogID, evidence.OriginalErrorCode, evidence.OriginalHTTPStatus = 0, "platform_nondelivery_advance", 0
	return m, o
}

func freezeReviewedManifest(t *testing.T, m *refundManifest, o options, bindProof bool) ([]byte, options) {
	t.Helper()
	input := &m.Inspection.Inputs[0]
	evidence := &m.Inspection.Evidence[0]
	if bindProof {
		if input.SupplierHistoryProof != nil {
			encoded, err := common.Marshal(input.SupplierHistoryProof)
			require.NoError(t, err)
			evidence.SupplierHistoryProofSHA256 = textSHA256(string(encoded))
		}
		if input.OperatorNondeliveryReview != nil {
			encoded, err := common.Marshal(input.OperatorNondeliveryReview)
			require.NoError(t, err)
			evidence.OperatorNondeliveryReviewSHA256 = textSHA256(string(encoded))
		}
	}
	encoded, err := common.Marshal(evidence)
	require.NoError(t, err)
	input.ExpectedLogEvidenceSHA256 = textSHA256(string(encoded))
	return exactBytes(t, m, o)
}

func TestReviewedEvidenceFlagsAreInspectOnlyExplicitAndExclusive(t *testing.T) {
	proofFlags := []string{"--supplier-history-proof", "/synthetic/proof.json", "--supplier-history-proof-sha256", strings.Repeat("b", 64)}
	reviewFlags := []string{"--operator-nondelivery-review", "/synthetic/review.json", "--operator-nondelivery-review-sha256", strings.Repeat("c", 64)}
	inspectBase := append(baseArguments("inspect"), "--manifest", "/synthetic/new.json", "--authorization-sha256", strings.Repeat("a", 64), "--original-funding-sources")
	for _, selected := range [][]string{proofFlags, reviewFlags} {
		_, err := parseOptions(append(slices.Clone(inspectBase), selected...))
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"proof requires source flag", append(append(baseArguments("inspect"), "--manifest", "/synthetic/new.json", "--authorization-sha256", strings.Repeat("a", 64)), proofFlags...)},
		{"proof path without hash", append(slices.Clone(inspectBase), "--supplier-history-proof", "/synthetic/proof.json")},
		{"proof hash without path", append(slices.Clone(inspectBase), "--supplier-history-proof-sha256", strings.Repeat("b", 64))},
		{"relative proof path", append(slices.Clone(inspectBase), "--supplier-history-proof", "relative.json", "--supplier-history-proof-sha256", strings.Repeat("b", 64))},
		{"noncanonical proof hash", append(slices.Clone(inspectBase), "--supplier-history-proof", "/synthetic/proof.json", "--supplier-history-proof-sha256", strings.Repeat("B", 64))},
		{"review path without hash", append(slices.Clone(inspectBase), "--operator-nondelivery-review", "/synthetic/review.json")},
		{"review hash without path", append(slices.Clone(inspectBase), "--operator-nondelivery-review-sha256", strings.Repeat("c", 64))},
		{"relative review path", append(slices.Clone(inspectBase), "--operator-nondelivery-review", "relative.json", "--operator-nondelivery-review-sha256", strings.Repeat("c", 64))},
		{"both source assessments", append(append(slices.Clone(inspectBase), proofFlags...), reviewFlags...)},
		{"multiple tasks", append(append(slices.Clone(inspectBase), proofFlags...), "--task-ids", "11,12")},
		{"apply cannot reread proof", append(append(baseArguments("apply"), "--manifest", "/synthetic/frozen.json", "--authorization-sha256", strings.Repeat("a", 64), "--manifest-sha256", strings.Repeat("d", 64), "--apply-exact-platform-manifest", "--original-funding-sources"), proofFlags...)},
		{"cache cannot reread review", append(append(baseArguments("invalidate-cache"), "--manifest", "/synthetic/frozen.json", "--authorization-sha256", strings.Repeat("a", 64), "--manifest-sha256", strings.Repeat("d", 64), "--invalidate-exact-platform-cache", "--original-funding-sources"), reviewFlags...)},
		{"status cannot reread proof", append(baseArguments("status"), proofFlags...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			require.Error(t, run(tc.args, &out))
			require.Empty(t, out.String())
		})
	}
}

func TestFrozenSupplierHistoryProofPreservesLocalAndSupplierErrorBoundaries(t *testing.T) {
	m, o := reviewedSupplierManifest()
	data, o := freezeReviewedManifest(t, m, o, true)
	decoded, err := decodeManifest(data, o)
	require.NoError(t, err)
	require.Equal(t, 502, decoded.Inspection.Evidence[0].OriginalHTTPStatus)
	require.Equal(t, 500, decoded.Inspection.Inputs[0].SupplierHistoryProof.Record.StatusCode)
	require.EqualValues(t, 0, decoded.Inspection.Inputs[0].ExpectedPaidQuota)
	require.EqualValues(t, 100, decoded.Inspection.Inputs[0].ExpectedGiftQuota)
	for _, tc := range []struct {
		name   string
		change func(*refundManifest)
	}{
		{"wrong task", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.TaskDBID++ }},
		{"not a readonly lookup", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Method = "POST" }},
		{"wrong destination", func(m *refundManifest) {
			m.Inspection.Inputs[0].SupplierHistoryProof.URL = "https://codebloom.club/api/user"
		}},
		{"unconfirmed lookup", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.HTTPStatus = 503 }},
		{"unsuccessful lookup", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Success = false }},
		{"no credential identity", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.CredentialSHA256 = "" }},
		{"no frozen source", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.FrozenPluginSourceSHA256 = "" }},
		{"no source artifact", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.SourceArtifactSHA256 = "" }},
		{"no source record", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.SourceRecordSHA256 = "" }},
		{"no response digest", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.SourceResponseSHA256 = "" }},
		{"no original supplier request", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Record.RequestID = "" }},
		{"missing supplier owner", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Record.UserID = 0 }},
		{"supplier charge cannot be called free", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Record.Quota = 1 }},
		{"consume record cannot be called refusal", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Record.Type = 2 }},
		{"generic provider status", func(m *refundManifest) { m.Inspection.Inputs[0].SupplierHistoryProof.Record.StatusCode = 503 }},
		{"generic provider error", func(m *refundManifest) {
			m.Inspection.Inputs[0].SupplierHistoryProof.Record.ErrorCode = "upstream_unknown"
		}},
		{"supplier status cannot replace local error", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalHTTPStatus = 500 }},
		{"wrong original error", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalErrorCode = "fail_to_fetch_task" }},
		{"no original local log", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalErrorLogID = 0 }},
		{"cannot manufacture create observation", func(m *refundManifest) {
			m.Inspection.Evidence[0].OriginalCreateObservationSHA256 = strings.Repeat("a", 64)
		}},
		{"cannot combine financial paths", func(m *refundManifest) {
			m.Inspection.Evidence[0].OperatorNondeliveryReviewSHA256 = strings.Repeat("b", 64)
		}},
		{"consume cannot be ignored", func(m *refundManifest) { m.Inspection.Evidence[0].ConsumeLogCount = 1 }},
		{"refund cannot be ignored", func(m *refundManifest) { m.Inspection.Evidence[0].RefundLogCount = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, o := reviewedSupplierManifest()
			tc.change(m)
			data, o := freezeReviewedManifest(t, m, o, true)
			_, err := decodeManifest(data, o)
			require.Error(t, err)
		})
	}
	m, o = reviewedSupplierManifest()
	data, o = freezeReviewedManifest(t, m, o, true)
	m.Inspection.Evidence[0].SupplierHistoryProofSHA256 = strings.Repeat("a", 64)
	data, o = freezeReviewedManifest(t, m, o, false)
	_, err = decodeManifest(data, o)
	require.Error(t, err, "rehashed manifest cannot replace its supplier proof digest")
}

func TestFrozenNondeliveryReviewDoesNotInventProviderRejection(t *testing.T) {
	m, o := reviewedNondeliveryManifest()
	data, o := freezeReviewedManifest(t, m, o, true)
	decoded, err := decodeManifest(data, o)
	require.NoError(t, err)
	require.Zero(t, decoded.Inspection.Evidence[0].OriginalErrorLogID)
	require.Zero(t, decoded.Inspection.Evidence[0].OriginalHTTPStatus)
	require.Equal(t, "platform_nondelivery_advance", decoded.Inspection.Evidence[0].OriginalErrorCode)
	for _, tc := range []struct {
		name   string
		change func(*refundManifest)
	}{
		{"wrong task", func(m *refundManifest) { m.Inspection.Inputs[0].OperatorNondeliveryReview.TaskID = "other" }},
		{"missing original review", func(m *refundManifest) { m.Inspection.Inputs[0].OperatorNondeliveryReview.OriginalEvidenceSHA256 = "" }},
		{"missing supplier lookup", func(m *refundManifest) { m.Inspection.Inputs[0].OperatorNondeliveryReview.SupplierLookupSHA256 = "" }},
		{"missing compensation review", func(m *refundManifest) {
			m.Inspection.Inputs[0].OperatorNondeliveryReview.CompensationReviewSHA256 = ""
		}},
		{"not a platform advance", func(m *refundManifest) { m.Inspection.Inputs[0].OperatorNondeliveryReview.Reason = "supplier_failed" }},
		{"missing review time", func(m *refundManifest) { m.Inspection.Inputs[0].OperatorNondeliveryReview.ReviewedAt = 0 }},
		{"invalid review window", func(m *refundManifest) {
			m.Inspection.Inputs[0].OperatorNondeliveryReview.ExpiresAt = m.Inspection.Inputs[0].OperatorNondeliveryReview.ReviewedAt
		}},
		{"no invented local error row", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalErrorLogID = 1 }},
		{"no invented provider status", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalHTTPStatus = 400 }},
		{"no invented provider error", func(m *refundManifest) { m.Inspection.Evidence[0].OriginalErrorCode = "fail_to_fetch_task" }},
		{"no invented original body", func(m *refundManifest) {
			m.Inspection.Evidence[0].OriginalCreateObservationSHA256 = strings.Repeat("a", 64)
		}},
		{"no combined proof path", func(m *refundManifest) { m.Inspection.Evidence[0].SupplierHistoryProofSHA256 = strings.Repeat("b", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, o := reviewedNondeliveryManifest()
			tc.change(m)
			data, o := freezeReviewedManifest(t, m, o, true)
			_, err := decodeManifest(data, o)
			require.Error(t, err)
		})
	}
}

func TestInspectEmbedsExactReviewedProofBytesWithoutApplyBackfill(t *testing.T) {
	for _, kind := range []string{"supplier", "nondelivery"} {
		t.Run(kind, func(t *testing.T) {
			m, o := reviewedSupplierManifest()
			if kind == "nondelivery" {
				m, o = reviewedNondeliveryManifest()
			}
			o.mode = "inspect"
			proofBytes, err := common.Marshal(m.Inspection.Inputs[0].SupplierHistoryProof)
			if kind == "nondelivery" {
				proofBytes, err = common.Marshal(m.Inspection.Inputs[0].OperatorNondeliveryReview)
				o.operatorReviewPath, o.operatorReviewSHA = "/synthetic/review.json", textSHA256(string(proofBytes))
			} else {
				o.supplierHistoryProofPath, o.supplierHistoryProofSHA = "/synthetic/proof.json", textSHA256(string(proofBytes))
			}
			require.NoError(t, err)
			_, o = freezeReviewedManifest(t, m, o, true)
			require.NoError(t, validateManifest(m, o))
			if kind == "nondelivery" {
				o.operatorReviewSHA = strings.Repeat("a", 64)
			} else {
				o.supplierHistoryProofSHA = strings.Repeat("a", 64)
			}
			require.Error(t, validateManifest(m, o))
		})
	}
}

func TestFrozenInspectionEvidenceFileRetainsExactPrivateCanonicalBytes(t *testing.T) {
	m, _ := reviewedSupplierManifest()
	proof := m.Inspection.Inputs[0].SupplierHistoryProof
	data, err := common.Marshal(proof)
	require.NoError(t, err)
	root := t.TempDir()
	path := filepath.Join(root, "supplier-proof.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	decoded, err := readFrozenInspectionEvidence[model.MediaPlatformRefundSupplierHistoryProof](path, textSHA256(string(data)))
	require.NoError(t, err)
	require.Equal(t, proof, decoded)
	_, err = readFrozenInspectionEvidence[model.MediaPlatformRefundSupplierHistoryProof](path, strings.Repeat("a", 64))
	require.Error(t, err)
	for _, changed := range [][]byte{
		append(bytes.Clone(data), '\n'),
		bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1),
		bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":1,"unknown":true`), 1),
		append(bytes.Clone(data), []byte(`{}`)...),
	} {
		require.NoError(t, os.WriteFile(path, changed, 0600))
		_, err := readFrozenInspectionEvidence[model.MediaPlatformRefundSupplierHistoryProof](path, textSHA256(string(changed)))
		require.Error(t, err)
	}
	require.NoError(t, os.WriteFile(path, data, 0600))
	require.NoError(t, os.Chmod(path, 0644))
	_, err = readFrozenInspectionEvidence[model.MediaPlatformRefundSupplierHistoryProof](path, textSHA256(string(data)))
	require.Error(t, err)
	require.NoError(t, os.Chmod(path, 0600))
	link := filepath.Join(root, "proof-link.json")
	require.NoError(t, os.Symlink(path, link))
	_, err = readFrozenInspectionEvidence[model.MediaPlatformRefundSupplierHistoryProof](link, textSHA256(string(data)))
	require.Error(t, err)
}

func TestFrozen402ManifestRequiresOriginalObservationDigest(t *testing.T) {
	base := func() (*refundManifest, options) {
		m, o := syntheticManifest()
		evidence := &m.Inspection.Evidence[0]
		evidence.OriginalHTTPStatus = 402
		evidence.ExecutionRequestID = evidence.FundingRequestID
		evidence.OriginalCreateObservationSHA256 = strings.Repeat("d", 64)
		return m, o
	}
	freeze := func(m *refundManifest, o options) ([]byte, options) {
		raw, err := common.Marshal(m.Inspection.Evidence[0])
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		m.Inspection.Inputs[0].ExpectedLogEvidenceSHA256 = hex.EncodeToString(sum[:])
		return exactBytes(t, m, o)
	}
	m, o := base()
	data, o := freeze(m, o)
	decoded, err := decodeManifest(data, o)
	require.NoError(t, err)
	require.Equal(t, 402, decoded.Inspection.Evidence[0].OriginalHTTPStatus)
	require.Equal(t, strings.Repeat("d", 64), decoded.Inspection.Evidence[0].OriginalCreateObservationSHA256)
	for _, tc := range []struct {
		name   string
		change func(*model.MediaPlatformRefundAccountingEvidence)
	}{
		{"403 is not platform return eligibility", func(e *model.MediaPlatformRefundAccountingEvidence) { e.OriginalHTTPStatus = 403 }},
		{"missing original observation", func(e *model.MediaPlatformRefundAccountingEvidence) { e.OriginalCreateObservationSHA256 = "" }},
		{"noncanonical observation digest", func(e *model.MediaPlatformRefundAccountingEvidence) {
			e.OriginalCreateObservationSHA256 = strings.Repeat("D", 64)
		}},
		{"different funded request", func(e *model.MediaPlatformRefundAccountingEvidence) {
			e.ExecutionRequestID = "different-original-request"
		}},
		{"consume cannot be ignored", func(e *model.MediaPlatformRefundAccountingEvidence) { e.ConsumeLogCount = 1 }},
		{"refund cannot be ignored", func(e *model.MediaPlatformRefundAccountingEvidence) { e.RefundLogCount = 1 }},
		{"new digest cannot change 400 grammar", func(e *model.MediaPlatformRefundAccountingEvidence) { e.OriginalHTTPStatus = 400 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, o := base()
			tc.change(&m.Inspection.Evidence[0])
			data, o := freeze(m, o)
			_, err := decodeManifest(data, o)
			require.Error(t, err)
		})
	}
}

func TestPrivateManifestIsWriteOnceAndRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "manifest.json")
	data := []byte(`{"synthetic":true}`)
	if err := writePrivateManifest(path, data); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateManifest(path, []byte(`{"replacement":true}`)); err == nil {
		t.Fatal("existing manifest was replaced")
	}
	actual, err := readPrivateManifest(path)
	if err != nil || !bytes.Equal(data, actual) {
		t.Fatal("original private bytes changed")
	}
	link := filepath.Join(root, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateManifest(link); err == nil {
		t.Fatal("symlink was accepted as a frozen manifest")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateManifest(path); err == nil {
		t.Fatal("non-private manifest was accepted")
	}
}

// This opt-in integration never opens a supplied production DSN. Its complete
// database is initialized from the public models below in one fresh t.TempDir.
// The runner supplies a registered task scratch root; t.TempDir removes all
// synthetic DB/manifest files even after a failed assertion. Miniredis is local.
func TestCLIPlatformRefundSyntheticFinancialAndCacheLifecycle(t *testing.T) {
	for _, originalHTTPStatus := range []int{400, 402} {
		t.Run(strconv.Itoa(originalHTTPStatus), func(t *testing.T) {
			testCLIPlatformRefundSyntheticFinancialAndCacheLifecycle(t, originalHTTPStatus, model.WalletFundingPaid)
		})
	}
	for _, source := range []string{model.WalletFundingGift, "mixed"} {
		t.Run(source, func(t *testing.T) {
			testCLIPlatformRefundSyntheticFinancialAndCacheLifecycle(t, 400, source)
		})
	}
}

func testCLIPlatformRefundSyntheticFinancialAndCacheLifecycle(t *testing.T, originalHTTPStatus int, fundingSource string) {
	scratch := os.Getenv("MEDIA_PLATFORM_REFUND_TEST_SCRATCH")
	if scratch == "" {
		t.Skip("requires an explicitly registered MEDIA_PLATFORM_REFUND_TEST_SCRATCH")
	}
	require.True(t, filepath.IsAbs(scratch))
	info, err := os.Lstat(scratch)
	require.NoError(t, err)
	require.True(t, info.IsDir() && info.Mode()&os.ModeSymlink == 0)
	t.Setenv("TMPDIR", scratch)
	root := t.TempDir()
	relative, err := filepath.Rel(scratch, root)
	require.NoError(t, err)
	require.False(t, relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
	origin, err := json.Marshal(map[string]any{
		"origin":               "TestCLIPlatformRefundSyntheticFinancialAndCacheLifecycle: fresh public-model synthetic schema and exact paid/gift/mixed lots only",
		"status":               "active; all generated descendants removed by t.TempDir cleanup",
		"ephemeral_disposable": true, "path": root,
		"generated_leaves": []string{"synthetic-cli.db", "synthetic-cli.db-journal", "synthetic-cli.db-wal", "synthetic-cli.db-shm", "frozen-manifest.json", "unselected-source.json", "task.json"},
		"production_data":  false, "production_connections": false,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "task.json"), origin, 0600))

	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldRedis, oldRDB, oldBatch, oldDebug := common.RedisEnabled, common.RDB, common.BatchUpdateEnabled, common.DebugEnabled
	oldCrypto, oldSession := common.CryptoSecret, common.SessionSecret
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RedisEnabled, common.RDB, common.BatchUpdateEnabled, common.DebugEnabled = oldRedis, oldRDB, oldBatch, oldDebug
		common.CryptoSecret, common.SessionSecret = oldCrypto, oldSession
	})
	common.RedisEnabled, common.BatchUpdateEnabled, common.DebugEnabled = false, false, false
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	dbPath := filepath.Join(root, "synthetic-cli.db")
	db, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=busy_timeout(30000)&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	model.DB, model.LOG_DB = db, db
	models := append([]any{&model.User{}, &model.Token{}, &model.Channel{}, &model.Task{}, &model.H3Account{}, &model.H3Admission{}, &model.Log{}, &model.UserSession{}}, model.WalletFundingModels()...)
	require.NoError(t, db.AutoMigrate(models...)) // brand-new synthetic file only

	user := model.User{Username: "synthetic-cli-owner", Password: "synthetic-password-hash", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 7, Group: "default", UsedQuota: 50}
	require.NoError(t, db.Create(&user).Error)
	const originalQuota = 300
	cash := decimal.RequireFromString("80.5")
	expectedReservationCash := "24.15"
	expectedPaidQuota, expectedGiftQuota := int64(originalQuota), int64(0)
	primarySource, primarySourceKey, primaryOriginalQuota := model.WalletFundingPaid, "synthetic-cli-paid-lot", int64(1000)
	if fundingSource == model.WalletFundingGift {
		cash, expectedReservationCash = decimal.Zero, "0"
		expectedPaidQuota, expectedGiftQuota = 0, originalQuota
		primarySource, primarySourceKey = model.WalletFundingGift, "synthetic-cli-gift-lot"
	} else if fundingSource == "mixed" {
		expectedReservationCash = "10.0625"
		expectedPaidQuota, expectedGiftQuota, primaryOriginalQuota = 100, 200, 800
	} else {
		require.Equal(t, model.WalletFundingPaid, fundingSource)
	}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if fundingSource == "mixed" {
			zero := decimal.Zero
			if err := model.CreditWalletFundingWithTx(tx, user.Id, 200, model.WalletFundingGift, "synthetic-cli-earlier-gift-lot", &zero); err != nil {
				return err
			}
		}
		return model.CreditWalletFundingWithTx(tx, user.Id, int(primaryOriginalQuota), primarySource, primarySourceKey, &cash)
	}))
	var lotsBefore []model.WalletFundingLot
	require.NoError(t, db.Where("user_id = ?", user.Id).Order("id ASC").Find(&lotsBefore).Error)
	var primaryLotBefore model.WalletFundingLot
	require.NoError(t, db.Where("user_id = ? AND source = ? AND source_key = ?", user.Id, primarySource, primarySourceKey).First(&primaryLotBefore).Error)
	token := model.Token{UserId: user.Id, Key: "synthetic-cli-owned-token", Name: "synthetic-cli", Status: common.TokenStatusEnabled, RemainQuota: 5000, ExpiredTime: -1}
	require.NoError(t, db.Create(&token).Error)
	channel := model.Channel{Name: "synthetic-cli-H3", UsedQuota: 70}
	require.NoError(t, db.Create(&channel).Error)
	requestID := "synthetic-cli-original-request"
	require.NoError(t, model.PrepareWalletFundingRequest(user.Id, requestID, "relay", "MiniMax-H3", channel.Id))
	funding, err := model.ApplyWalletFundingTarget(user.Id, requestID, "relay", originalQuota, true)
	require.NoError(t, err)
	require.Equal(t, expectedReservationCash, funding.Total.CashRevenueCNY.String())
	require.Equal(t, expectedPaidQuota, funding.Total.PaidQuota)
	require.Equal(t, expectedGiftQuota, funding.Total.GiftQuota)
	require.NoError(t, model.DecreaseTokenQuota(token.Id, token.Key, originalQuota))
	task := model.Task{TaskID: "task_synthetic_cli_platform_unknown", UserId: user.Id, Platform: "35", ChannelId: channel.Id,
		Status: model.TaskStatusUnknown, Quota: originalQuota,
		Properties:  model.Properties{OriginModelName: "MiniMax-H3", UpstreamModelName: "MiniMax-H3", Input: "synthetic-original-material-unchanged"},
		PrivateData: model.TaskPrivateData{BillingSource: "wallet", FundingRequestId: requestID, TokenId: token.Id, H3AdmissionID: "task_synthetic_cli_platform_unknown", Key: "synthetic-cli-provider-key", Execution: &model.TaskExecutionSnapshot{RequestID: requestID}},
		Data:        common.RawMessage(`{}`)}
	upstreamRequestID := ""
	if originalHTTPStatus == 402 {
		upstreamRequestID = "1c53408a-adc1-4974-9a8f-ef62d0aa2927"
		task.PrivateData.RouteDigest = strings.Repeat("d", 64)
		task.PrivateData.H3IdentityDigest = textSHA256(task.PrivateData.Key)
		task.PrivateData.Execution.TaskPlugin = &model.TaskPluginSnapshot{Key: "hailuo", Version: "synthetic-original", SourceHash: strings.Repeat("e", 64), APIVersion: 1, Generation: 21}
		task.PrivateData.H3CreateObservation = &model.H3CreateObservation{
			SchemaVersion: 1, TaskID: task.TaskID, RequestID: requestID, ChannelID: task.ChannelId,
			RouteDigest: task.PrivateData.RouteDigest, CredentialDigest: task.PrivateData.H3IdentityDigest,
			PluginVersion: "synthetic-original", PluginSourceHash: strings.Repeat("e", 64), PluginGeneration: 21,
			URL: "https://metaso.cn/api/minimax/v2/video_generation", Method: "POST", HTTPStatus: 402, ReceivedAt: 2,
			BodyBytes: 173, BodySHA256: strings.Repeat("f", 64), BodyComplete: true, ProviderRequestID: upstreamRequestID,
		}
	}
	require.NoError(t, db.Create(&task).Error)
	require.NoError(t, db.Create(&model.H3Account{ID: "synthetic-cli-provider", ChannelID: channel.Id, Limit: 4, Occupied: 1}).Error)
	require.NoError(t, db.Create(&model.H3Admission{ID: task.TaskID, TaskDBID: task.ID, ChannelID: channel.Id, AccountID: "synthetic-cli-provider", State: model.H3Unknown, BillingState: "reserved", SendingAt: 1}).Error)
	require.NoError(t, db.Create(&model.Log{UserId: user.Id, ChannelId: channel.Id, TokenId: token.Id, RequestId: requestID, UpstreamRequestId: upstreamRequestID, ModelName: "MiniMax-H3", Type: model.LogTypeError,
		Other: fmt.Sprintf(`{"task_id":%q,"error_code":"fail_to_fetch_task","status_code":%d}`, task.TaskID, originalHTTPStatus)}).Error)
	session := model.UserSession{SID: "synthetic-existing-sid", UserID: user.Id, Version: 3, UserAuthVersion: user.AuthVersion,
		Status: "active", RefreshHash: strings.Repeat("c", 64), PreviousRefreshHash: strings.Repeat("d", 64), PreviousValidUntil: 123,
		LoginMethod: "synthetic-password", IP: "127.0.0.1", UserAgent: "synthetic-existing-agent", CreatedAt: 100, LastActiveAt: 110, ExpiresAt: 9999999999}
	require.NoError(t, db.Create(&session).Error)
	var sessionBefore model.UserSession
	require.NoError(t, db.First(&sessionBefore, "sid = ?", session.SID).Error)
	var originalDebit model.WalletFundingEvent
	require.NoError(t, db.Where("request_id = ? AND purpose = ?", requestID, "relay").First(&originalDebit).Error)
	beforePrivate, err := common.Marshal(task.PrivateData)
	require.NoError(t, err)

	t.Setenv("MEDIA_PLATFORM_REFUND_DSN", dbPath)
	t.Setenv("MEDIA_PLATFORM_REFUND_LOG_DSN", "")
	t.Setenv("MEDIA_PLATFORM_REFUND_REDIS_URL", "")
	t.Setenv("CRYPTO_SECRET", "")
	t.Setenv("SESSION_SECRET", "")
	t.Setenv("MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256", "")
	base := func(mode string) []string {
		args := []string{"--mode", mode, "--dialect", "sqlite", "--log-dialect", "same", "--user-id", strconv.Itoa(user.Id), "--task-ids", strconv.FormatInt(task.ID, 10), "--operation-id", fixtureOperationID, "--timeout", "20s"}
		if fundingSource != model.WalletFundingPaid && mode != "status" {
			args = append(args, "--original-funding-sources")
		}
		return args
	}
	invoke := func(args []string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := run(args, &out)
		model.DB, model.LOG_DB = db, db // the finite command closed its own handles
		for _, private := range []string{token.Key, task.PrivateData.Key, session.RefreshHash, session.PreviousRefreshHash} {
			require.NotContains(t, out.String(), private)
		}
		return out.String(), err
	}
	manifestPath := filepath.Join(root, "frozen-manifest.json")
	authorizationSHA := textSHA256("synthetic-explicit-platform-nondelivery-authorization")
	if fundingSource != model.WalletFundingPaid {
		unselected := slices.Clone(base("inspect"))
		unselected = slices.DeleteFunc(unselected, func(s string) bool { return s == "--original-funding-sources" })
		deniedPath := filepath.Join(root, "unselected-source.json")
		deniedOutput, err := invoke(append(unselected, "--authorization-sha256", authorizationSHA, "--manifest", deniedPath))
		require.Error(t, err)
		require.Empty(t, deniedOutput)
		_, err = os.Lstat(deniedPath)
		require.ErrorIs(t, err, os.ErrNotExist, "source permission failure must not create a frozen executable manifest")
	}
	inspectionOutput, err := invoke(append(base("inspect"), "--authorization-sha256", authorizationSHA, "--manifest", manifestPath))
	require.NoError(t, err)
	var inspected struct {
		ManifestSHA256 string `json:"manifest_sha256"`
	}
	require.NoError(t, json.Unmarshal([]byte(inspectionOutput), &inspected))
	require.True(t, validSHA256(inspected.ManifestSHA256))
	manifestInfo, err := os.Stat(manifestPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), manifestInfo.Mode().Perm())
	manifestBytes, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	var frozen refundManifest
	require.NoError(t, json.Unmarshal(manifestBytes, &frozen))
	require.Equal(t, originalHTTPStatus, frozen.Inspection.Evidence[0].OriginalHTTPStatus)
	if originalHTTPStatus == 402 {
		require.True(t, validSHA256(frozen.Inspection.Evidence[0].OriginalCreateObservationSHA256))
	}
	var count int64
	require.NoError(t, db.Model(&model.MediaPlatformRefund{}).Count(&count).Error)
	require.Zero(t, count, "inspection must be read-only")
	frozenFlags := []string{"--authorization-sha256", authorizationSHA, "--manifest", manifestPath, "--manifest-sha256", inspected.ManifestSHA256}
	applyArgs := append(append(base("apply"), frozenFlags...), "--apply-exact-platform-manifest")
	applyOutput, err := invoke(applyArgs)
	require.NoError(t, err)
	var applied struct {
		Complete     bool `json:"complete"`
		CachePending bool `json:"cache_invalidation_pending"`
		Results      []struct {
			Applied bool                      `json:"applied"`
			Receipt model.MediaPlatformRefund `json:"receipt"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(applyOutput), &applied))
	require.True(t, applied.Complete)
	require.True(t, applied.CachePending)
	require.Len(t, applied.Results, 1)
	require.True(t, applied.Results[0].Applied)
	receipt := applied.Results[0].Receipt
	require.Equal(t, expectedReservationCash, receipt.OriginalCashCNY)
	require.Equal(t, expectedPaidQuota, receipt.OriginalPaidQuota)
	require.Equal(t, expectedGiftQuota, receipt.OriginalGiftQuota)
	statusOutput, err := invoke(base("status"))
	require.NoError(t, err)
	var status struct {
		Receipts []model.MediaPlatformRefund `json:"receipts"`
	}
	require.NoError(t, json.Unmarshal([]byte(statusOutput), &status))
	require.Len(t, status.Receipts, 1)
	require.Equal(t, receipt.ID, status.Receipts[0].ID)

	// Lost-response recovery must return the original receipt, never credit twice.
	replayOutput, err := invoke(applyArgs)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(replayOutput), &applied))
	require.Len(t, applied.Results, 1)
	require.False(t, applied.Results[0].Applied)
	require.Equal(t, receipt.ID, applied.Results[0].Receipt.ID)
	server := miniredis.RunT(t)
	const runtimeSecret = "synthetic-trusted-original-runtime-crypto"
	userKey := fmt.Sprintf("user:%d", user.Id)
	tokenKey := "token:" + common.GenerateHMACWithKey([]byte(runtimeSecret), token.Key)
	fenceKey := "token:fence:{" + tokenKey + "}"
	server.HSet(userKey, "Quota", "700", "AuthVersion", "7")
	server.HSet(tokenKey, "RemainQuota", "4700", "UsedQuota", "300")
	require.NoError(t, server.Set("synthetic-unrelated-key", "keep"))
	t.Setenv("MEDIA_PLATFORM_REFUND_REDIS_URL", "redis://"+server.Addr()+"/0")
	t.Setenv("MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256", textSHA256(runtimeSecret))
	cacheArgs := append(append(base("invalidate-cache"), frozenFlags...), "--invalidate-exact-platform-cache")
	keysBefore, commandsBefore := server.Keys(), server.CommandCount()
	slices.Sort(keysBefore)
	t.Setenv("CRYPTO_SECRET", "synthetic-wrong-runtime-crypto")
	wrongOutput, err := invoke(cacheArgs)
	require.Error(t, err)
	require.Empty(t, wrongOutput)
	require.Equal(t, commandsBefore, server.CommandCount(), "wrong secret must make zero Redis commands")
	keysAfter := server.Keys()
	slices.Sort(keysAfter)
	require.Equal(t, keysBefore, keysAfter)
	require.True(t, server.Exists(userKey) && server.Exists(tokenKey))
	t.Setenv("CRYPTO_SECRET", runtimeSecret)
	t.Setenv("MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256", "")
	missingOutput, err := invoke(cacheArgs)
	require.Error(t, err)
	require.Empty(t, missingOutput)
	require.Equal(t, commandsBefore, server.CommandCount(), "missing trusted digest must make zero Redis commands")
	t.Setenv("MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256", textSHA256(runtimeSecret))
	cacheOutput, err := invoke(cacheArgs)
	require.NoError(t, err)
	var cached struct {
		Pending  bool `json:"cache_invalidation_pending"`
		Verified bool `json:"original_user_and_token_cache_absence_verified"`
	}
	require.NoError(t, json.Unmarshal([]byte(cacheOutput), &cached))
	require.False(t, cached.Pending)
	require.True(t, cached.Verified)
	require.False(t, server.Exists(userKey))
	require.False(t, server.Exists(tokenKey))
	require.True(t, server.Exists(fenceKey))
	require.Equal(t, 10*time.Second, server.TTL(fenceKey))
	require.True(t, server.Exists("synthetic-unrelated-key"))

	// Financial and provider state stay independent through the entire CLI path.
	var userAfter model.User
	require.NoError(t, db.First(&userAfter, user.Id).Error)
	require.Equal(t, 1000, userAfter.Quota)
	require.Equal(t, 50, userAfter.UsedQuota)
	require.Equal(t, user.AuthVersion, userAfter.AuthVersion)
	require.Equal(t, user.Status, userAfter.Status)
	var tokenAfter model.Token
	require.NoError(t, db.First(&tokenAfter, token.Id).Error)
	require.Equal(t, 5000, tokenAfter.RemainQuota)
	require.Zero(t, tokenAfter.UsedQuota)
	var channelAfter model.Channel
	require.NoError(t, db.First(&channelAfter, channel.Id).Error)
	require.Equal(t, channel.UsedQuota, channelAfter.UsedQuota)
	var lot model.WalletFundingLot
	require.NoError(t, db.Where("id = ? AND user_id = ? AND source = ? AND source_key = ?", primaryLotBefore.ID, user.Id, primarySource, primarySourceKey).First(&lot).Error)
	require.Equal(t, primarySource, lot.Source)
	require.True(t, lot.CashKnown)
	require.EqualValues(t, primaryOriginalQuota, lot.RemainingQuota)
	require.Equal(t, cash.String(), lot.RemainingCashCNY)
	var lotsAfter []model.WalletFundingLot
	require.NoError(t, db.Where("user_id = ?", user.Id).Order("id ASC").Find(&lotsAfter).Error)
	require.Equal(t, lotsBefore, lotsAfter, "all original lot identities, sources, quota and cash must be restored; zero opening lot remains unchanged")
	var fr model.WalletFundingRequest
	require.NoError(t, db.Where("user_id = ? AND request_id = ? AND purpose = ?", user.Id, requestID, "relay").First(&fr).Error)
	require.Zero(t, fr.Quota)
	require.Equal(t, receipt.ID, fr.PlatformRefundReceiptID)
	require.Equal(t, receipt.RefundEventID, fr.LastEventID)
	var events []model.WalletFundingEvent
	require.NoError(t, db.Where("funding_request_id = ?", fr.ID).Order("id ASC").Find(&events).Error)
	require.Len(t, events, 2)
	require.Equal(t, originalDebit, events[0], "original debit event must remain immutable")
	require.EqualValues(t, -originalQuota, events[1].DeltaQuota)
	require.EqualValues(t, -expectedPaidQuota, events[1].PaidQuota)
	require.EqualValues(t, -expectedGiftQuota, events[1].GiftQuota)
	require.Equal(t, decimal.RequireFromString(expectedReservationCash).Neg().String(), events[1].KnownCashRevenueCNY)
	require.NoError(t, db.Model(&model.WalletFundingAllocation{}).Where("funding_request_id = ? AND quota <> 0", fr.ID).Count(&count).Error)
	require.Zero(t, count)
	var taskAfter model.Task
	require.NoError(t, db.First(&taskAfter, task.ID).Error)
	require.EqualValues(t, model.TaskStatusUnknown, taskAfter.Status)
	require.Zero(t, taskAfter.Quota)
	require.Equal(t, task.Data, taskAfter.Data)
	require.Equal(t, task.Properties, taskAfter.Properties)
	afterPrivate, err := common.Marshal(taskAfter.PrivateData)
	require.NoError(t, err)
	require.Equal(t, beforePrivate, afterPrivate)
	var admission model.H3Admission
	require.NoError(t, db.First(&admission, "id = ?", task.TaskID).Error)
	require.Equal(t, model.H3Unknown, admission.State)
	require.Equal(t, "reserved", admission.BillingState)
	var sessionAfter model.UserSession
	require.NoError(t, db.First(&sessionAfter, "sid = ?", session.SID).Error)
	require.Equal(t, sessionBefore, sessionAfter, "all original SID/refresh/auth fields must remain unchanged")
	_, err = model.ApplyWalletFundingTarget(user.Id, requestID, "relay", 1, true)
	require.ErrorIs(t, err, model.ErrMediaPlatformRefundClosed)
	require.NoError(t, db.Model(&model.WalletFundingEvent{}).Where("funding_request_id = ?", fr.ID).Count(&count).Error)
	require.EqualValues(t, 2, count, "a closed original task cannot obtain another positive funding invoke")
	require.NoError(t, db.Model(&model.Task{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
	require.NoError(t, db.Model(&model.Log{}).Where("type IN ?", []int{model.LogTypeConsume, model.LogTypeRefund}).Count(&count).Error)
	require.Zero(t, count)
}
