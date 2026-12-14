package helper

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/codebloom"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodeBloomModelMappingRejectsPendingAtEveryNode(t *testing.T) {
	const pending = "ys-kimi-k2.7-code"
	candidate, exists := codebloom.Lookup(pending)
	require.True(t, exists)
	require.False(t, candidate.ActivationReady)
	for _, tc := range []struct {
		name, origin string
		mapping      map[string]string
	}{
		{"pending origin", pending, nil},
		{"unknown origin", "codebloom-unknown", nil},
		{"retired candidate origin", "codebloom-gpt-6.1-sol", nil},
		{"mapped destination", "alias", map[string]string{"alias": "ys-gpt-6.1-sol"}},
		{"hidden intermediate", "alias", map[string]string{"alias": "ys-gpt-6.1-sol", "ys-gpt-6.1-sol": "gpt-6.1-sol"}},
		{"hidden unknown intermediate", "alias", map[string]string{"alias": "middle", "middle": "codebloom-unknown", "codebloom-unknown": "gpt-6.1-sol"}},
		{"retired candidate intermediate", "alias", map[string]string{"alias": "codebloom-gpt-6.1-sol", "codebloom-gpt-6.1-sol": "gpt-6.1-sol"}},
		{"same reserved node", pending, map[string]string{pending: pending}},
		{"pending destination", "alias", map[string]string{"alias": pending}},
		{"pending intermediate", "alias", map[string]string{"alias": pending, pending: "kimi-k2.7-code"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.mapping != nil {
				raw, err := common.Marshal(tc.mapping)
				require.NoError(t, err)
				c.Set("model_mapping", string(raw))
			}
			info := &relaycommon.RelayInfo{OriginModelName: tc.origin, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: tc.origin}}
			request := &dto.GeneralOpenAIRequest{Model: tc.origin}
			err := ModelMappedHelper(c, info, request)
			require.Error(t, err)
			var apiErr *types.NewAPIError
			require.True(t, errors.As(err, &apiErr))
			assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			assert.Equal(t, "model_not_available", string(apiErr.GetErrorCode()))
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.Equal(t, "The selected model is not available", apiErr.Error())
			assert.Equal(t, tc.origin, request.Model, "no partial outbound rewrite is released")
			assert.Equal(t, tc.origin, info.UpstreamModelName)
		})
	}
}

func TestCodeBloomMappingFencePreservesExistingMappings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		origin  string
		mapping map[string]string
		want    string
	}{
		{"ordinary chained", "alias", map[string]string{"alias": "middle", "middle": "gpt-6.1-sol"}, "gpt-6.1-sol"},
		{"ordinary direct", "alias", map[string]string{"alias": "ycapi-gpt-6.1-sol"}, "ycapi-gpt-6.1-sol"},
		{"legacy ys destination", "alias", map[string]string{"alias": "ys-1.0"}, "ys-1.0"},
		{"legacy ys origin", "ys-1.0", nil, "ys-1.0"},
		{"qualified origin", "ys-gpt-6.1-sol", nil, "ys-gpt-6.1-sol"},
		{"qualified self", "ys-gpt-6.1-sol", map[string]string{"ys-gpt-6.1-sol": "ys-gpt-6.1-sol"}, "ys-gpt-6.1-sol"},
		{"no mapping", "alias", nil, "alias"},
		{"ordinary self", "alias", map[string]string{"alias": "alias"}, "alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.mapping != nil {
				raw, err := common.Marshal(tc.mapping)
				require.NoError(t, err)
				c.Set("model_mapping", string(raw))
			}
			info := &relaycommon.RelayInfo{OriginModelName: tc.origin, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: tc.origin}}
			request := &dto.GeneralOpenAIRequest{Model: tc.origin}
			require.NoError(t, ModelMappedHelper(c, info, request))
			assert.Equal(t, tc.want, info.UpstreamModelName)
			assert.Equal(t, tc.want, request.Model)
		})
	}
}
