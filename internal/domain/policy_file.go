package domain

import "context"

// PolicyFile is the port to the policy file of a server whose database has no
// policy.
type PolicyFile interface {
	// Path names the file in messages.
	Path() string
	Read() ([]byte, error)
	// Follow calls changed after each change of the file, until ctx ends or the
	// file is closed. It is called once.
	Follow(ctx context.Context, changed func())
	Close()
}
