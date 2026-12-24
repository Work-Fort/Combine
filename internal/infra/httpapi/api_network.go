package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/network"
	"github.com/Work-Fort/Combine/internal/domain"
)

// maxNetworkBody leaves room for escaped line breaks in the certificates.
const maxNetworkBody = 2 * (network.MaxCABundle + network.MaxNoProxy + 2*network.MaxProxyURL)

// RegisterNetworkRoutes registers the API for the proxy and certificates that
// connections to upstreams use.
func RegisterNetworkRoutes(r *mux.Router) {
	r.HandleFunc("/network", handleGetNetwork).Methods("GET")
	r.HandleFunc("/network", handlePutNetwork).Methods("PUT")
}

// networkSettings is the body of requests and responses. Responses have no
// credentials, and requests may repeat the two flags, which are ignored.
type networkSettings struct {
	HTTPProxy          string `json:"http_proxy"`
	HTTPProxyHasCreds  bool   `json:"http_proxy_has_credentials"`
	HTTPSProxy         string `json:"https_proxy"`
	HTTPSProxyHasCreds bool   `json:"https_proxy_has_credentials"`
	NoProxy            string `json:"no_proxy"`
	CABundle           string `json:"ca_bundle"`
}

// managedNetwork returns the settings service, or answers 404 outside local mode.
func managedNetwork(w http.ResponseWriter, r *http.Request) (*network.Service, bool) {
	s := backend.FromContext(r.Context()).Network()
	if !s.Managed() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "network settings are only available in local mode"})
		return nil, false
	}
	return s, true
}

func writeNetworkError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, domain.ErrInvalidSetting) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	log.FromContext(r.Context()).Error("failed to access network settings", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to access settings"})
}

func writeNetwork(w http.ResponseWriter, r *http.Request, s *network.Service) {
	n, err := s.Get(r.Context())
	if err != nil {
		writeNetworkError(w, r, err)
		return
	}
	resp := networkSettings{NoProxy: n.NoProxy, CABundle: n.CABundle}
	resp.HTTPProxy, resp.HTTPProxyHasCreds = network.Redact(n.HTTPProxy)
	resp.HTTPSProxy, resp.HTTPSProxyHasCreds = network.Redact(n.HTTPSProxy)
	writeJSON(w, http.StatusOK, resp)
}

func handleGetNetwork(w http.ResponseWriter, r *http.Request) {
	s, ok := managedNetwork(w, r)
	if !ok {
		return
	}
	if _, ok := authorizePolicyAdmin(w, r); ok {
		writeNetwork(w, r, s)
	}
}

func handlePutNetwork(w http.ResponseWriter, r *http.Request) {
	s, ok := managedNetwork(w, r)
	if !ok {
		return
	}
	id, ok := authorizePolicyAdmin(w, r)
	if !ok {
		return
	}
	// A null body would clear everything, so require an object.
	var body *networkSettings
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxNetworkBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body == nil || dec.Decode(&struct{}{}) != io.EOF {
		// The decoder's error could repeat what was sent.
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "the body must be a JSON object with the strings http_proxy, https_proxy, no_proxy and ca_bundle, and not too large",
		})
		return
	}
	actor := domain.SettingActor{ID: id.Subject, Name: id.CanonicalName(), AuthMethod: id.AuthMethod}
	if err := s.Set(r.Context(), actor, domain.NetworkSettings{
		HTTPProxy: body.HTTPProxy, HTTPSProxy: body.HTTPSProxy, NoProxy: body.NoProxy, CABundle: body.CABundle,
	}); err != nil {
		writeNetworkError(w, r, err)
		return
	}
	writeNetwork(w, r, s)
}
