package domain

// WebBundleObjectUse is a stored file of web bundles and one app that uses it. An
// object that several apps of its project use comes once for each of them.
type WebBundleObjectUse struct {
	ProjectID, SHA256 string
	Size              int64
	// AppID is empty if nothing uses the object any more, so that it only waits to
	// be removed.
	AppID string
	// Kept is unset if the app uses the object only for builds that the cleanup
	// would remove.
	Kept bool
}
