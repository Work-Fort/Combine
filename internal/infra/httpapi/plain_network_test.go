package web

import (
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The body of api_network.go before it had a Proto type.
type networkSettings struct {
	HTTPProxy          string `json:"http_proxy"`
	HTTPProxyHasCreds  bool   `json:"http_proxy_has_credentials"`
	HTTPSProxy         string `json:"https_proxy"`
	HTTPSProxyHasCreds bool   `json:"https_proxy_has_credentials"`
	NoProxy            string `json:"no_proxy"`
	CABundle           string `json:"ca_bundle"`
}

func TestNetworkStaysPlain(t *testing.T) {
	samePlain(t, networkSettings{}, networkToProto(domain.NetworkSettings{}))
	samePlain(t, networkSettings{
		HTTPProxy: "http://a:1", HTTPProxyHasCreds: true, HTTPSProxy: "http://b:2", HTTPSProxyHasCreds: true, NoProxy: "n", CABundle: "c",
	}, networkToProto(domain.NetworkSettings{HTTPProxy: "http://u:p@a:1", HTTPSProxy: "http://u:p@b:2", NoProxy: "n", CABundle: "c"}))
	samePlainFor(t, same, func(n networkSettings) *combinev1.UpstreamNetworkSettings {
		return &combinev1.UpstreamNetworkSettings{
			HttpProxy: n.HTTPProxy, HttpProxyHasCredentials: n.HTTPProxyHasCreds, HttpsProxy: n.HTTPSProxy,
			HttpsProxyHasCredentials: n.HTTPSProxyHasCreds, NoProxy: n.NoProxy, CaBundle: n.CABundle,
		}
	}, networkSettings{})
}
