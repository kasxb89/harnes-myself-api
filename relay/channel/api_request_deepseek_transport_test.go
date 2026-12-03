package channel

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func deepSeekLocalTLS(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"api.deepseek.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)

	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	for _, settings := range []dto.ChannelSettings{{}, {HTTPProtocol: dto.HTTPProtocolHTTP1}} {
		client, err := service.GetHttpClientWithProxySettings("", settings)
		require.NoError(t, err)
		original := client.Transport
		transport, ok := original.(*http.Transport)
		require.True(t, ok)
		local := transport.Clone()
		local.Proxy = nil
		if local.TLSClientConfig == nil {
			local.TLSClientConfig = &tls.Config{}
		}
		local.TLSClientConfig.RootCAs = pool
		require.False(t, local.TLSClientConfig.InsecureSkipVerify)
		local.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "api.deepseek.com:443" {
				t.Errorf("unexpected outbound address %q", address)
				return nil, net.InvalidAddrError(address)
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}
		client.Transport = local
		t.Cleanup(func() {
			local.CloseIdleConnections()
			client.Transport = original
		})
	}
	return server
}

func TestDeepSeekOfficialDoRequestNegotiatesHTTP1(t *testing.T) {
	service.InitHttpClient()
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		channelType int
		base        string
		wantProto   int
	}{
		{"official auto", constant.ChannelTypeDeepSeek, "https://api.deepseek.com", 1},
		{"custom captured base", constant.ChannelTypeDeepSeek, "https://gateway.example", 2},
		{"other channel type", constant.ChannelTypeOpenAI, "https://api.deepseek.com", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			deepSeekLocalTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, "original body", string(body))
				assert.Equal(t, tc.wantProto, r.ProtoMajor)
				_, _ = io.WriteString(w, "ok")
			}))
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/relay", bytes.NewBufferString("downstream"))
			req, err := http.NewRequest(http.MethodPost, "https://api.deepseek.com/v1/chat/completions", bytes.NewBufferString("original body"))
			require.NoError(t, err)
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType: tc.channelType, ChannelBaseUrl: tc.base,
				ChannelSetting: dto.ChannelSettings{HTTPProtocol: dto.HTTPProtocolAuto},
			}}
			before, err := json.Marshal(info.ChannelMeta)
			require.NoError(t, err)
			resp, err := doRequest(ctx, req, info)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, "ok", string(body))
			assert.Equal(t, tc.wantProto, resp.ProtoMajor)
			assert.EqualValues(t, 1, requests.Load(), "one explicit request must not be retried")
			after, err := json.Marshal(info.ChannelMeta)
			require.NoError(t, err)
			assert.Equal(t, before, after, "captured channel metadata/settings must remain unchanged")
		})
	}
}

func TestDeepSeekOfficialDoRequestDoesNotFollowOrRetry(t *testing.T) {
	service.InitHttpClient()
	gin.SetMode(gin.TestMode)
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "redirect", true: "accepted partial EOF"}[partial], func(t *testing.T) {
			var requests, redirectTargets atomic.Int32
			deepSeekLocalTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect-target" {
					redirectTargets.Add(1)
					return
				}
				requests.Add(1)
				if !partial {
					http.Redirect(w, r, "https://api.deepseek.com/redirect-target", http.StatusTemporaryRedirect)
					return
				}
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, "partial")
				w.(http.Flusher).Flush()
			}))
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/relay", bytes.NewBufferString("downstream"))
			req, err := http.NewRequest(http.MethodPost, "https://api.deepseek.com/v1/chat/completions", bytes.NewBufferString("original body"))
			require.NoError(t, err)
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType: constant.ChannelTypeDeepSeek, ChannelBaseUrl: "https://api.deepseek.com",
			}}
			resp, err := doRequest(ctx, req, info)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			if partial {
				assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
				assert.Equal(t, "partial", string(body))
			} else {
				require.NoError(t, err)
				assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
			}
			require.NoError(t, resp.Body.Close())
			assert.EqualValues(t, 1, requests.Load())
			assert.Zero(t, redirectTargets.Load())
		})
	}
}
