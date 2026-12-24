package web

import (
	"errors"
	"net/http"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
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
	writePlain(w, r, http.StatusOK, networkToProto(n))
}

// networkToProto leaves out the credentials.
func networkToProto(n domain.NetworkSettings) *combinev1.UpstreamNetworkSettings {
	out := &combinev1.UpstreamNetworkSettings{NoProxy: n.NoProxy, CaBundle: n.CABundle}
	out.HttpProxy, out.HttpProxyHasCredentials = network.Redact(n.HTTPProxy)
	out.HttpsProxy, out.HttpsProxyHasCredentials = network.Redact(n.HTTPSProxy)
	return out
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
	// Strict: a misspelled setting would be cleared, and a null body everything.
	// The two flags of the answer may be sent back. They are ignored.
	var body combinev1.UpstreamNetworkSettings
	if err := decodePlainBody(w, r, maxNetworkBody, &body, true); err != nil {
		// The decoder's error could repeat what was sent.
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "the body must be a JSON object with the strings http_proxy, https_proxy, no_proxy and ca_bundle, and not too large",
		})
		return
	}
	actor := domain.SettingActor{ID: id.Subject, Name: id.CanonicalName(), AuthMethod: id.AuthMethod}
	if err := s.Set(r.Context(), actor, domain.NetworkSettings{
		HTTPProxy: body.HttpProxy, HTTPSProxy: body.HttpsProxy, NoProxy: body.NoProxy, CABundle: body.CaBundle,
	}); err != nil {
		writeNetworkError(w, r, err)
		return
	}
	writeNetwork(w, r, s)
}
