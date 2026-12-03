package channel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEffectiveDeepSeekRequestTransportBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		base     string
		actual   string
		protocol string
		shards   int
		typ      int
		wantH1   bool
	}{
		{"default", "https://api.deepseek.com", "https://api.deepseek.com/v1/chat/completions", "", 0, 43, true},
		{"auto one shard", "https://api.deepseek.com/v1", "https://api.deepseek.com:443/chat/completions", "auto", 1, 43, true},
		{"normalized auto", "https://API.DEEPSEEK.COM:443/beta", "https://API.DeepSeek.COM/responses", " AUTO ", 0, 43, true},
		{"explicit http1", "https://api.deepseek.com", "https://api.deepseek.com/v1", "http1", 0, 43, false},
		{"unknown http2", "https://api.deepseek.com", "https://api.deepseek.com/v1", "http2", 0, 43, false},
		{"unknown protocol", "https://api.deepseek.com", "https://api.deepseek.com/v1", "future", 0, 43, false},
		{"explicit shards", "https://api.deepseek.com", "https://api.deepseek.com/v1", "auto", 2, 43, false},
		{"invalid negative shards", "https://api.deepseek.com", "https://api.deepseek.com/v1", "auto", -1, 43, false},
		{"other channel", "https://api.deepseek.com", "https://api.deepseek.com/v1", "auto", 0, constant.ChannelTypeOpenAI, false},
		{"custom captured base", "https://gateway.example", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"custom actual request", "https://api.deepseek.com", "https://gateway.example/v1", "auto", 0, 43, false},
		{"base http", "http://api.deepseek.com", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual http", "https://api.deepseek.com", "http://api.deepseek.com/v1", "auto", 0, 43, false},
		{"base non443", "https://api.deepseek.com:8443", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual non443", "https://api.deepseek.com", "https://api.deepseek.com:8443/v1", "auto", 0, 43, false},
		{"base userinfo", "https://user@api.deepseek.com", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual userinfo", "https://api.deepseek.com", "https://user@api.deepseek.com/v1", "auto", 0, 43, false},
		{"base lookalike", "https://api.deepseek.com.evil.example", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual lookalike", "https://api.deepseek.com", "https://api.deepseek.com.evil.example/v1", "auto", 0, 43, false},
		{"base prefix", "https://not-api.deepseek.com", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual prefix", "https://api.deepseek.com", "https://not-api.deepseek.com/v1", "auto", 0, 43, false},
		{"base trailing dot", "https://api.deepseek.com.", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual trailing dot", "https://api.deepseek.com", "https://api.deepseek.com./v1", "auto", 0, 43, false},
		{"base empty port", "https://api.deepseek.com:", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual empty port", "https://api.deepseek.com", "https://api.deepseek.com:/v1", "auto", 0, 43, false},
		{"base malformed", "://bad", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"base absent", "", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"base opaque", "https:api.deepseek.com", "https://api.deepseek.com/v1", "auto", 0, 43, false},
		{"actual opaque", "https://api.deepseek.com", "https:api.deepseek.com", "auto", 0, 43, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, tc.actual, bytes.NewBufferString("frozen body"))
			require.NoError(t, err)
			// NewRequest normalizes an empty port before the relay sees it;
			// retain the raw parsed URL here to test the helper's strict boundary.
			req.URL, err = url.Parse(tc.actual)
			require.NoError(t, err)
			req.Header.Set("Authorization", "synthetic-private-key")
			body := req.Body
			settings := dto.ChannelSettings{
				HTTPProtocol: tc.protocol, HTTP2ConnectionShards: tc.shards,
				Proxy: "http://operator-proxy.example:8080", TLSInsecureSkipVerify: true,
				SystemPrompt: "unchanged", TaskExtendPluginKeys: []string{"unchanged"},
			}
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType: tc.typ, ChannelBaseUrl: tc.base, ChannelSetting: settings,
			}}
			before, err := json.Marshal(info.ChannelMeta)
			require.NoError(t, err)
			want := settings
			if tc.wantH1 {
				want.HTTPProtocol, want.HTTP2ConnectionShards = dto.HTTPProtocolHTTP1, 1
			}
			assert.Equal(t, want, effectiveRequestTransportSettings(req, info))
			after, err := json.Marshal(info.ChannelMeta)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.False(t, info.TextCostProviderAttempted)
			assert.False(t, info.SupplierLiabilityProviderAttempted)
			assert.Equal(t, body, req.Body)
			assert.Equal(t, tc.actual, req.URL.String())
			assert.Equal(t, "synthetic-private-key", req.Header.Get("Authorization"))
		})
	}
}

func TestEffectiveDeepSeekRequestTransportMissingInput(t *testing.T) {
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
		ChannelType: constant.ChannelTypeDeepSeek, ChannelBaseUrl: "https://api.deepseek.com",
	}}
	assert.Equal(t, dto.ChannelSettings{}, effectiveRequestTransportSettings(nil, info))
	assert.Equal(t, dto.ChannelSettings{}, effectiveRequestTransportSettings(&http.Request{}, info))
	assert.Equal(t, dto.ChannelSettings{}, effectiveRequestTransportSettings(&http.Request{}, nil))
	assert.Equal(t, dto.ChannelSettings{}, effectiveRequestTransportSettings(&http.Request{}, &relaycommon.RelayInfo{}))
	assert.False(t, isOfficialDeepSeekHTTPSOrigin(&url.URL{Scheme: "https", Host: "[api.deepseek.com]"}))
}
