package web

import (
	"net/http"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
)

type bundleCleanupResponse struct {
	DryRun         bool                    `json:"dry_run"`
	KeepUnpromoted int                     `json:"keep_unpromoted"`
	FreedBytes     int64                   `json:"freed_bytes"`
	Removed        []removedBundleResponse `json:"removed"`
}

type removedBundleResponse struct {
	ProjectID  string    `json:"project_id"`
	AppID      string    `json:"app_id"`
	Digest     string    `json:"digest"`
	UploadedAt time.Time `json:"uploaded_at"`
	// FreedBytes leaves out files that something else still uses.
	FreedBytes int64 `json:"freed_bytes"`
}

// handleBundleCleanup removes old web bundles with POST. GET is the dry run: it
// lists what POST would remove.
func handleBundleCleanup(w http.ResponseWriter, r *http.Request) {
	id, ok := authorizePolicyAdmin(w, r)
	if !ok {
		return
	}
	done, err := backend.FromContext(r.Context()).Bundles().Cleanup(r.Context(), id.Subject, r.Method != http.MethodPost)
	if err != nil {
		log.FromContext(r.Context()).Error("failed to clean up web bundles", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to clean up web bundles"})
		return
	}
	resp := bundleCleanupResponse{
		DryRun: done.DryRun, KeepUnpromoted: done.Keep, FreedBytes: done.Freed(),
		Removed: make([]removedBundleResponse, 0, len(done.Removed)),
	}
	for _, b := range done.Removed {
		resp.Removed = append(resp.Removed, removedBundleResponse{
			ProjectID: b.ProjectID, AppID: b.AppID, Digest: b.Digest, UploadedAt: b.UploadedAt, FreedBytes: b.Freed(),
		})
	}
	writeJSON(w, http.StatusOK, resp)
}
