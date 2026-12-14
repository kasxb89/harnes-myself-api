package model

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const noFundsBody = `{"code":"quota_not_enough","message":"账户余额不足. 请充值后重试.","data":null}`
const noRouteBody = `{"error":{"code":"pinned_channel_unavailable","type":"pinned_channel_unavailable","message":"指定渠道已下架或不适用当前模型 foo-1, 本次未生成未扣费, 请重新选择渠道","reason":"graylisted","transient":true,"param":null}}`
const noBalanceBody = `{"error":{"code":"insufficient_funds","type":"insufficient_funds","message":"wallet balance insufficient for video seedance-2-0 (本次需预留约 ⚡1.20)"}}`

func TestProviderDeclineEvidence(t *testing.T) {
	require.False(t, isConfirmedCreateRefusal("ycapi", MediaImage, 402, noBalanceBody))
	require.True(t, isConfirmedCreateRefusal("ycapi", MediaImage, 402, strings.Replace(noBalanceBody, "for video ", "for image ", 1)))
	for _, c := range []struct {
		k      string
		status int
		body   string
		good   bool
	}{
		{"toapis-image", 403, noFundsBody, true},
		{"ycapi", 402, noBalanceBody, true},
		{"ycapi", 422, noRouteBody, true},
		{"ycapi", 422, strings.Replace(noRouteBody, `,"reason":"graylisted","transient":true,"param":null`, "", 1), true},
		{"ycapi", 422, strings.Replace(noRouteBody, "graylisted", "accepted", 1), false},
		{"ycapi", 422, strings.Replace(noRouteBody, `"param":null`, `"param":null,"result":"yes"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"error"`, `"error":{"id":"accepted"},"error"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"message"`, `"m\u0065ssage":"queued","message"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"message"`, `"status":"accepted","message"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, "1.20", "-200", 1), false},
		{"ycapi", 402, noBalanceBody + "{}", false},
		{"ycapi", 402, noBalanceBody + "\x00", false},
		{"ycapi", 500, noBalanceBody, false},
		{"ycapi", 402, noRouteBody, false},
		{"toapis-image", 403, strings.Replace(noFundsBody, "null", `{"task_id":"abc"}`, 1), false},
		{"toapis-image", 403, strings.Replace(noFundsBody, "账户余额不足", "queued", 1), false},
		{"toapis-image", 403, strings.Replace(noFundsBody, `"data"`, `"data":1,"data"`, 1), false},
		{"toapis-image", 403, noFundsBody + strings.Repeat(" ", 4096), false},
		{"toapis-image", 202, noFundsBody, false},
		{"codebloom-image", 403, noFundsBody, false},
	} {
		require.Equal(t, c.good, isConfirmedCreateRefusal(c.k, MediaVideo, c.status, c.body), c.body)
	}
}
func TestProviderDeclineTaskBound(t *testing.T) {
	p := TaskPluginSnapshot{Key: "toapis-image", Version: "1.2.2", SourceHash: ToAPIsImageRejectionSourceHash, Generation: 7, APIVersion: 1}
	task := Task{Platform: "toapis-image", TaskID: "task_original", PrivateData: TaskPrivateData{Key: "synthetic", TokenId: 9, MediaKind: MediaImage, MediaAdmissionID: "task_original", RouteDigest: "r", BillingSource: "wallet", FundingRequestId: "original", Execution: &TaskExecutionSnapshot{RequestID: "original", TaskPlugin: &p}}, Properties: Properties{UpstreamModelName: "image"}}
	h := sha256.Sum256([]byte(noFundsBody))
	evidence := MediaCreateRejection{TaskID: task.TaskID, TokenID: 9, FundingSource: "wallet", FundingRequestID: "original", RequestID: "original", RouteDigest: "r", PluginVersion: p.Version, PluginGeneration: p.Generation, PluginSourceHash: p.SourceHash, AccountIdentityDigest: mediaIdentityDigest(task.PrivateData.Key, MediaImage), UpstreamModel: "image", SchemaVersion: 2, Method: "POST", URL: "https://toapis.cn/v1/images/generations", HTTPStatus: 403, Body: noFundsBody, BodySHA256: hex.EncodeToString(h[:])}
	require.True(t, validMediaCreateRejection(&task, &evidence))
	for _, mutate := range []func(*MediaCreateRejection){
		func(m *MediaCreateRejection) { m.Method = "GET" }, func(m *MediaCreateRejection) { m.HTTPStatus = 500 }, func(m *MediaCreateRejection) { m.URL += "?q=1" }, func(m *MediaCreateRejection) { m.PluginGeneration++ }, func(m *MediaCreateRejection) { m.RequestID = "wrong" }, func(m *MediaCreateRejection) { m.PluginSourceHash = "wrong" }, func(m *MediaCreateRejection) { m.TokenID++ }, func(m *MediaCreateRejection) { m.AccountIdentityDigest = "other" }, func(m *MediaCreateRejection) { m.BodySHA256 = "" }, func(m *MediaCreateRejection) { m.SchemaVersion = 1 },
	} {
		m := evidence
		mutate(&m)
		require.False(t, validMediaCreateRejection(&task, &m))
	}
	for _, mutate := range []func(*Task){
		func(m *Task) { m.PrivateData.UpstreamTaskID = "accepted" }, func(m *Task) { m.PrivateData.ResultDiscarded = true }, func(m *Task) { m.Data = []byte(`{"image":"ok"}`) }, func(m *Task) { m.PrivateData.ResultURL = "result" }, func(m *Task) { m.PrivateData.MediaKind = MediaVideo }, func(m *Task) { m.PrivateData.Key = "swapped" },
	} {
		m := task
		mutate(&m)
		require.False(t, validMediaCreateRejection(&m, &evidence))
	}
}
