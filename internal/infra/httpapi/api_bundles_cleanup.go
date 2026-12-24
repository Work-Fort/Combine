package web

import (
	"net/http"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
)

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
	writePlain(w, r, http.StatusOK, bundleCleanupToProto(done))
}

func bundleCleanupToProto(done *bundles.Cleanup) *combinev1.CleanUpWebBundlesResponse {
	return &combinev1.CleanUpWebBundlesResponse{
		DryRun: done.DryRun, KeepUnpromoted: int32(done.Keep), FreedBytes: done.Freed(),
		Removed: protoList(done.Removed, func(b bundles.RemovedBuild) *combinev1.RemovedWebBundle {
			return &combinev1.RemovedWebBundle{
				ProjectId: b.ProjectID, AppId: b.AppID, Digest: b.Digest, UploadedAt: timestamppb.New(b.UploadedAt), FreedBytes: b.Freed(),
			}
		}),
	}
}
