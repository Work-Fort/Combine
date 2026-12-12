package git

import (
	"slices"
	"testing"
)

func TestServeGitConfigArgs(t *testing.T) {
	args := ServeGitConfigArgs()
	wantSettings := []string{
		"uploadpack.allowFilter=true",
		"uploadpack.allowAnySHA1InWant=true",
		"receive.advertisePushOptions=true",
		"receive.autogc=false",
		"gc.auto=0",
		"maintenance.auto=false",
		"core.commitGraph=true",
		"fetch.writeCommitGraph=false",
		"core.multiPackIndex=true",
		"pack.useBitmaps=true",
		"pack.useBitmapBoundaryTraversal=true",
		"pack.allowPackReuse=multi",
	}

	for _, setting := range wantSettings {
		idx := slices.Index(args, setting)
		if idx <= 0 || args[idx-1] != "-c" {
			t.Errorf("missing -c %s in ServeGitConfigArgs: %v", setting, args)
		}
	}
}
