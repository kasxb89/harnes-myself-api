package channel

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// effectiveRequestTransportSettings keeps the captured channel settings intact.
// The official DeepSeek default avoids the observed HTTP/2 stream failures;
// explicit transport policies and non-official endpoints keep their behavior.
func effectiveRequestTransportSettings(req *http.Request, info *common.RelayInfo) dto.ChannelSettings {
	if info == nil || info.ChannelMeta == nil {
		return dto.ChannelSettings{}
	}
	settings := info.ChannelSetting
	protocol := strings.ToLower(strings.TrimSpace(settings.HTTPProtocol))
	if info.ChannelType != constant.ChannelTypeDeepSeek ||
		(protocol != "" && protocol != dto.HTTPProtocolAuto) ||
		(settings.HTTP2ConnectionShards != 0 && settings.HTTP2ConnectionShards != 1) ||
		req == nil || !isOfficialDeepSeekHTTPSOrigin(req.URL) {
		return settings
	}
	base, err := url.Parse(info.ChannelBaseUrl)
	if err != nil || !isOfficialDeepSeekHTTPSOrigin(base) {
		return settings
	}
	settings.HTTPProtocol = dto.HTTPProtocolHTTP1
	settings.HTTP2ConnectionShards = 1
	return settings
}

func isOfficialDeepSeekHTTPSOrigin(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.Opaque == "" && u.User == nil &&
		(strings.EqualFold(u.Host, "api.deepseek.com") || strings.EqualFold(u.Host, "api.deepseek.com:443"))
}
