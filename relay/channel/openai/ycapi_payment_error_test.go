package openai

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ycapiPaymentTransport func(*http.Request) (*http.Response, error)

func (f ycapiPaymentTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type ycapiPaymentBody struct {
	io.Reader
	readErr error
	closed  bool
}

func (b *ycapiPaymentBody) Read(buffer []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	return b.Reader.Read(buffer)
}

func (b *ycapiPaymentBody) Close() error {
	b.closed = true
	return nil
}

func TestYCAPIPaymentResponseRetainsOriginalStatusAcrossPublicMapping(t *testing.T) {
	require.NoError(t, i18n.Init())
	client, err := service.GetHttpClientWithProxySettings("", dto.ChannelSettings{})
	require.NoError(t, err)
	previousTransport := client.Transport
	previousRetryRanges := operation_setting.AutomaticRetryStatusCodeRanges
	common.OptionMapRWMutex.Lock()
	previousCapacity, hadCapacity := common.OptionMap[model.ModelCapacityOptionKey]
	delete(common.OptionMap, model.ModelCapacityOptionKey)
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		client.Transport = previousTransport
		operation_setting.AutomaticRetryStatusCodeRanges = previousRetryRanges
		common.OptionMapRWMutex.Lock()
		if hadCapacity {
			common.OptionMap[model.ModelCapacityOptionKey] = previousCapacity
		} else {
			delete(common.OptionMap, model.ModelCapacityOptionKey)
		}
		common.OptionMapRWMutex.Unlock()
	})
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("400-599"))
	for _, test := range []struct {
		name        string
		status      int
		body        string
		contentType string
		mapping     string
		readErr     bool
		nilBody     bool
		wantStatus  int
		wantCode    types.ErrorCode
		message     string
		wantBalance bool
		wantRetry   bool
		wantSuccess bool
	}{
		{name: "runtime unknown 402", status: 402, body: `{"object":"model_runtime.invoke","status":"failed","error_code":"internal_error","error":"private-supplier secret-body"}`, wantStatus: 502, wantCode: "upstream_chat_failed"},
		{name: "runtime known balance 402", status: 402, body: `{"object":"model_runtime.invoke","status":"failed","error_code":"insufficient_funds","error":"private-supplier secret-body"}`, wantStatus: 503, wantCode: "upstream_balance_unavailable", wantBalance: true},
		{name: "plain known balance 402", status: 402, body: `{"error":{"code":"insufficient_funds","message":"private-supplier secret-body"}}`, wantStatus: 402, wantCode: "upstream_balance_unavailable", wantBalance: true},
		{name: "runtime route unavailable 402", status: 402, body: `{"object":"model_runtime.invoke","status":"failed","error_code":"upstream_outage","error":"private-supplier secret-body"}`, wantStatus: 503, wantCode: "model_route_unavailable", message: "The selected upstream route is temporarily unavailable"},
		{name: "runtime media unsupported 402", status: 402, body: `{"object":"model_runtime.invoke","status":"failed","error_code":"model_not_multimodal","error":"private-supplier secret-body"}`, wantStatus: 400, wantCode: "model_not_multimodal", message: "The selected upstream model route does not accept image input"},
		{name: "plain unknown 402", status: 402, body: `{"error":{"code":"internal_error","message":"private-supplier secret-body"},"usage":{"cost_rmb":99}}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "top level message 402", status: 402, body: `{"message":"private-supplier secret-body"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "string error 402", status: 402, body: `{"error":"private-supplier secret-body"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "legacy err 402", status: 402, body: `{"err":"private-supplier secret-body"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "legacy msg 402", status: 402, body: `{"msg":"private-supplier secret-body"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "legacy detail 402", status: 402, body: `{"detail":"private-supplier secret-body"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "nested response error 402", status: 402, body: `{"response":{"error":{"message":"private-supplier secret-body"}}}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "empty JSON object 402", status: 402, body: `{}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "runtime success untrusted error 402", status: 402, body: `{"object":"model_runtime.invoke","status":"succeeded","result":{"error":{"code":"upstream_chat_failed","message":"private-supplier secret-body","type":"private-supplier","param":"secret-query","metadata":{"cost_rmb":99}}}}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "runtime success untrusted balance error 402", status: 402, body: `{"object":"model_runtime.invoke","status":"succeeded","result":{"error":{"code":"upstream_balance_unavailable","message":"private-supplier secret-body"}}}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "runtime success fixed error excludes extra fields", status: 402, body: `{"object":"model_runtime.invoke","status":"succeeded","result":{"error":{"code":"upstream_balance_unavailable","message":"The upstream provider account has insufficient funds","type":"private-supplier","param":"secret-query","metadata":{"cost_rmb":99},"fallback_safe":true,"billed_or_processing":false}}}`, wantStatus: 402, wantCode: "upstream_balance_unavailable", wantBalance: true},
		{name: "runtime mapping applied once", status: 402, body: `{"object":"model_runtime.invoke","status":"failed","error_code":"internal_error"}`, mapping: `{"502":503,"503":504}`, wantStatus: 503, wantCode: "upstream_chat_failed"},
		{name: "plain mapping applied once", status: 402, body: `{"error":{"code":"internal_error"}}`, mapping: `{"402":503,"503":504}`, wantStatus: 503, wantCode: "upstream_chat_failed"},
		{name: "malformed JSON 402", status: 402, body: `private-supplier secret-body https://supplier.invalid/?key=secret-query`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "missing runtime result 402", status: 402, body: `{"object":"model_runtime.invoke","status":"succeeded"}`, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "read fault 402", status: 402, readErr: true, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "empty body 402", status: 402, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "nil transport body 402", status: 402, nilBody: true, wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "parse fault mapping applied once", status: 402, body: `private-supplier secret-body`, mapping: `{"402":503,"503":504}`, wantStatus: 503, wantCode: "upstream_chat_failed"},
		{name: "SSE payment refusal", status: 402, contentType: "text/event-stream", body: "data: private-supplier secret-body\n\n", wantStatus: 402, wantCode: "upstream_chat_failed"},
		{name: "ordinary unavailable follows policy", status: 503, body: `{"error":{"code":"internal_error","message":"private-supplier secret-body"}}`, wantStatus: 503, wantCode: "upstream_chat_failed", wantRetry: true},
		{name: "successful SSE remains unchanged", status: 200, contentType: "text/event-stream", body: "data: {\"choices\":[{\"delta\":{\"content\":\"insufficient_funds\",\"tool_calls\":[{\"id\":\"call1\"}]}}]}\n\ndata: [DONE]\n\n", wantSuccess: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
			c.Set("status_code_mapping", test.mapping)
			info := &relaycommon.RelayInfo{
				OriginModelName: "ycapi-gpt-6.1-sol", RelayMode: relayconstant.RelayModeChatCompletions,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, ChannelBaseUrl: "https://supplier.invalid", ApiKey: "synthetic-test-key"},
			}
			body := &ycapiPaymentBody{Reader: strings.NewReader(test.body)}
			if test.readErr {
				body.readErr = errors.New("private-supplier https://supplier.invalid/?key=secret-query secret-body")
			}
			posts := 0
			client.Transport = ycapiPaymentTransport(func(request *http.Request) (*http.Response, error) {
				posts++
				assert.Equal(t, http.MethodPost, request.Method)
				assert.Equal(t, "/api/v1/model-runtime/invoke", request.URL.Path)
				require.NoError(t, request.Body.Close())
				response := &http.Response{StatusCode: test.status, Header: make(http.Header), Body: body, Request: request}
				response.Header.Set("Content-Type", test.contentType)
				if test.nilBody {
					response.Body = nil // net/http supplies an empty body before the adaptor sees it.
				}
				return response, nil
			})
			response, requestErr := (&Adaptor{}).DoRequest(c, info, strings.NewReader(`{"messages":[{"role":"user","content":"hello"}],"max_tokens":16}`))
			if test.wantSuccess {
				require.NoError(t, requestErr)
				require.NotNil(t, response)
				httpResponse := response.(*http.Response)
				assert.Equal(t, test.status, httpResponse.StatusCode)
				assert.False(t, body.closed, "successful streams remain owned by the response handler")
				public, readErr := io.ReadAll(httpResponse.Body)
				require.NoError(t, readErr)
				require.NoError(t, httpResponse.Body.Close())
				assert.Equal(t, test.body, string(public))
				assert.Equal(t, 1, posts)
				return
			}
			var failure *types.NewAPIError
			if requestErr != nil {
				failure = types.NewOpenAIError(requestErr, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
			} else {
				require.NotNil(t, response)
				failure = service.RelayErrorHandler(c.Request.Context(), response.(*http.Response), false)
				service.ResetStatusCode(failure, test.mapping)
			}
			require.NotNil(t, failure)
			assert.Equal(t, test.wantStatus, failure.StatusCode)
			assert.Equal(t, test.status, failure.GetOriginalStatusCode())
			assert.Equal(t, test.wantCode, failure.GetErrorCode())
			message := "The upstream provider rejected the model request"
			if test.wantBalance {
				message = "The upstream provider account has insufficient funds"
			} else if test.message != "" {
				message = test.message
			}
			assert.Equal(t, i18n.T(c, message), failure.Error())
			assert.Equal(t, types.OpenAIError{Message: i18n.T(c, message), Type: "upstream_error", Code: string(test.wantCode)}, failure.ToOpenAIError(), "only the fixed public message, type and code may be reconstructed")
			public, marshalErr := common.Marshal(failure.ToOpenAIError())
			require.NoError(t, marshalErr)
			for _, private := range []string{"private-supplier", "secret-body", "secret-query", "supplier.invalid", "cost_rmb", "fallback_safe", "billed_or_processing"} {
				assert.NotContains(t, string(public), private)
			}
			assert.Equal(t, test.wantRetry, service.ShouldRetryRelayError(c, failure, 2))
			assert.Equal(t, test.wantRetry, service.DecideModelFallback(c, failure, 1, 2))
			assert.Equal(t, 1, posts, "all checks use the one simulated provider attempt")
			if !test.nilBody {
				assert.True(t, body.closed)
			}
		})
	}
}
