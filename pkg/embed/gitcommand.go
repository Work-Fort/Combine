package embed

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/githook"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// hostRunsGitCommands is set once this program is known to work as a hook of Git.
var hostRunsGitCommands atomic.Bool

// noGitCommands is no program, so a hook that starts it fails and Git refuses the push.
// Starting this program instead could run anything, and even let the push through.
const noGitCommands = "combine-hooks-are-not-available"

// RunGitCommand does the work if Git started this program for Combine, as a hook or to get
// a forge token. Then it returns true and the code to exit with. Otherwise it returns false
// at once. args are the whole command line, like os.Args.
func RunGitCommand(args []string) (exitCode int, handled bool) {
	hostRunsGitCommands.Store(true)
	if len(args) < 3 {
		return 0, false
	}
	var err error
	switch args[1] {
	case runtime.CredentialHelperCommand:
		err = credgit.RunHelper(args[2:], os.Stdin, os.Stdout)
	case "hook":
		// Only a server sets the configuration, so this is no command of the host.
		cfg, cerr := config.FromDaemon()
		if cfg == nil && cerr == nil {
			return 0, false
		}
		if err = cerr; err == nil {
			err = runHook(cfg, args[2], args[3:])
		}
	default:
		return 0, false
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1, true
	}
	return 0, true
}

func runHook(cfg *config.Config, name string, args []string) error {
	logger := log.NewWithOptions(os.Stderr, log.Options{ReportTimestamp: true, TimeFormat: cfg.Log.TimeFormat})
	ctx := log.WithContext(config.WithContext(context.Background(), cfg), logger)
	ctx, err := runtime.WithBackend(ctx, cfg, logger)
	if err != nil {
		// The cause can name the database, and whoever pushes sees this.
		return fmt.Errorf("internal server error")
	}
	defer domain.StoreFromContext(ctx).Close() //nolint:errcheck
	return githook.Run(ctx, name, args, os.Stdin, os.Stdout, os.Stderr)
}
