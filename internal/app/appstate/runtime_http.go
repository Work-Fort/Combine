package appstate

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
)

const (
	// grantHeader carries the grant where the body is the raw bytes of a file.
	grantHeader = "Combine-App-State-Grant"
	// maxIndexBody is ample for the longest file index allowed.
	maxIndexBody = 2 << 20
)

func (m *Module) runtimeRoutes(mux *http.ServeMux) {
	const runtime = PathPrefix + "runtime/"
	mux.HandleFunc("POST "+runtime+"load", m.asGateway(maxBody, m.handleLoad))
	mux.HandleFunc("GET "+runtime+"snapshots/{snapshot}/files/{sha256}", m.asGateway(maxBody, m.handleLoadFile))
	mux.HandleFunc("POST "+runtime+"writes", m.asGateway(maxIndexBody, m.handleBeginWrite))
	mux.HandleFunc("PUT "+runtime+"writes/{write}/files/{sha256}", m.asGateway(maxSnapshotSize+1, m.handleStoreFile))
	mux.HandleFunc("POST "+runtime+"writes/{write}/complete", m.asGateway(maxBody, m.handleCompleteWrite))
}

// asGateway runs handle for the app gateway only, never for a person. handle
// returns nil and no error if it has sent the answer itself.
func (m *Module) asGateway(limit int64, handle func(w http.ResponseWriter, r *http.Request) (proto.Message, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if m.gateway == nil || !m.gateway(r) {
			m.write(w, r, nil, &apiError{http.StatusForbidden, codeForbidden, "only the app gateway can use this"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if resp, err := handle(w, r); resp != nil || err != nil {
			m.write(w, r, resp, err)
		}
	}
}

func (m *Module) handleLoad(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.LoadAppStateRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.checkGrant(r.Context(), req.GetGrant())
	if err != nil {
		return nil, err
	}
	snap, err := m.load(r.Context(), s)
	if err != nil {
		return nil, err
	}
	return &combinev1.LoadAppStateResponse{Snapshot: snap}, nil
}

func (m *Module) handleLoadFile(w http.ResponseWriter, r *http.Request) (proto.Message, error) {
	grant, err := headerGrant(r)
	if err != nil {
		return nil, err
	}
	s, err := m.checkGrant(r.Context(), grant)
	if err != nil {
		return nil, err
	}
	f, size, err := m.openFile(r.Context(), s, r.PathValue("snapshot"), r.PathValue("sha256"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	// If this breaks off, the client sees fewer bytes than the Content-Length.
	if _, err := io.Copy(w, f); err != nil && r.Context().Err() == nil {
		m.logger.Error("failed to send an app state file", "err", err)
	}
	return nil, nil
}

func (m *Module) handleBeginWrite(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.BeginAppStateWriteRequest
	if err := readBody(r, &req); err != nil {
		var refused *apiError
		if errors.As(err, &refused) && refused.status == http.StatusRequestEntityTooLarge {
			return nil, tooLarge("the file index is too large")
		}
		return nil, err
	}
	s, err := m.checkWriter(r, req.GetGrant())
	if err != nil {
		return nil, err
	}
	resp, err := m.beginWrite(r.Context(), s, &req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (m *Module) handleStoreFile(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	grant, err := headerGrant(r)
	if err != nil {
		return nil, err
	}
	s, err := m.checkWriter(r, grant)
	if err != nil {
		return nil, err
	}
	resp, err := m.storeFile(r.Context(), s, r.PathValue("write"), r.PathValue("sha256"), r.ContentLength, r.Body)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (m *Module) handleCompleteWrite(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.CompleteAppStateWriteRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	s, err := m.checkWriter(r, req.GetGrant())
	if err != nil {
		return nil, err
	}
	snap, err := m.completeWrite(r.Context(), s, r.PathValue("write"))
	if err != nil {
		return nil, err
	}
	return &combinev1.CompleteAppStateWriteResponse{Snapshot: snap}, nil
}

// checkWriter is checkGrant for writes. If the gateway passes on the Origin of
// the app's request, it must be the host of the grant.
func (m *Module) checkWriter(r *http.Request, g *combinev1.AppStateGrant) (*slot, error) {
	s, err := m.checkGrant(r.Context(), g)
	if err != nil {
		return nil, err
	}
	for _, origin := range r.Header.Values("Origin") {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || !strings.EqualFold(u.Hostname(), g.GetHost()) {
			return nil, &apiError{http.StatusForbidden, codeForbidden, "writes must come from the host of the grant"}
		}
	}
	return s, nil
}

func headerGrant(r *http.Request) (*combinev1.AppStateGrant, error) {
	values := r.Header.Values(grantHeader)
	if len(values) != 1 {
		return nil, invalid("%s must be sent once", grantHeader)
	}
	var g combinev1.AppStateGrant
	raw, err := base64.RawURLEncoding.DecodeString(values[0])
	if err == nil {
		err = wire.Unmarshal(raw, &g)
	}
	if err != nil {
		return nil, invalid("%s must be an AppStateGrant in unpadded base64url", grantHeader)
	}
	return &g, nil
}
