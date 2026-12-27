package httpapi

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

const (
	// grantHeader carries the grant where the body is the raw bytes of a file.
	grantHeader = "Combine-App-State-Grant"
	// maxIndexBody is ample for the longest file index allowed.
	maxIndexBody = 4 << 20
)

func (a *api) runtimeRoutes(mux *http.ServeMux) {
	const runtime = PathPrefix + "runtime/"
	mux.HandleFunc("POST "+runtime+"load", a.asGateway(maxBody, a.handleLoad))
	mux.HandleFunc("GET "+runtime+"snapshots/{snapshot}/files/{sha256}", a.asGateway(maxBody, a.handleLoadFile))
	mux.HandleFunc("POST "+runtime+"writes", a.asGateway(maxIndexBody, a.handleBeginWrite))
	mux.HandleFunc("PUT "+runtime+"writes/{write}/files/{sha256}", a.asGateway(appstate.MaxFileBytes+1, a.handleStoreFile))
	mux.HandleFunc("POST "+runtime+"writes/{write}/complete", a.asGateway(maxBody, a.handleCompleteWrite))
}

// asGateway runs handle for the app gateway only, never for a person. handle
// returns nil and no error if it has sent the answer itself.
func (a *api) asGateway(limit int64, handle func(w http.ResponseWriter, r *http.Request) (proto.Message, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.gateway == nil || !a.gateway(r) {
			a.write(w, r, nil, &appstate.Error{Code: appstate.CodeForbidden, Message: "only the app gateway can use this"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if resp, err := handle(w, r); resp != nil || err != nil {
			a.write(w, r, resp, err)
		}
	}
}

func (a *api) handleLoad(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.LoadAppStateRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	snap, err := a.m.Load(r.Context(), req.GetGrant())
	if err != nil {
		return nil, err
	}
	return &combinev1.LoadAppStateResponse{Snapshot: snap}, nil
}

func (a *api) handleLoadFile(w http.ResponseWriter, r *http.Request) (proto.Message, error) {
	grant, err := headerGrant(r)
	if err != nil {
		return nil, err
	}
	f, size, err := a.m.OpenFile(r.Context(), grant, r.PathValue("snapshot"), r.PathValue("sha256"))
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
		a.logger.Error("failed to send an app state file", "err", err)
	}
	return nil, nil
}

func (a *api) handleBeginWrite(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.BeginAppStateWriteRequest
	if err := readBody(r, &req); err != nil {
		var bad *badBody
		if errors.As(err, &bad) && bad.status == http.StatusRequestEntityTooLarge {
			return nil, &appstate.Error{Code: appstate.CodeTooLarge, Message: "the file index is too large"}
		}
		return nil, err
	}
	resp, err := a.m.BeginWrite(r.Context(), r.Header.Values("Origin"), &req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (a *api) handleStoreFile(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	grant, err := headerGrant(r)
	if err != nil {
		return nil, err
	}
	resp, err := a.m.StoreFile(r.Context(), grant, r.Header.Values("Origin"), r.PathValue("write"), r.PathValue("sha256"), r.ContentLength, r.Body)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (a *api) handleCompleteWrite(_ http.ResponseWriter, r *http.Request) (proto.Message, error) {
	var req combinev1.CompleteAppStateWriteRequest
	if err := readBody(r, &req); err != nil {
		return nil, err
	}
	snap, err := a.m.CompleteWrite(r.Context(), req.GetGrant(), r.Header.Values("Origin"), r.PathValue("write"))
	if err != nil {
		return nil, err
	}
	return &combinev1.CompleteAppStateWriteResponse{Snapshot: snap}, nil
}

func headerGrant(r *http.Request) (*combinev1.AppStateGrant, error) {
	values := r.Header.Values(grantHeader)
	if len(values) != 1 {
		return nil, invalidRequest("%s must be sent once", grantHeader)
	}
	var g combinev1.AppStateGrant
	raw, err := base64.RawURLEncoding.DecodeString(values[0])
	if err == nil {
		err = wire.Unmarshal(raw, &g)
	}
	if err != nil {
		return nil, invalidRequest("%s must be an AppStateGrant in unpadded base64url", grantHeader)
	}
	return &g, nil
}
