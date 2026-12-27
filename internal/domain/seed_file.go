package domain

// SeedFile is the port to the file that sets up a new local server. It holds
// plaintext keys, so errors never quote any of it.
type SeedFile interface {
	// Path names the file in messages.
	Path() string
	// Read returns the content, or fs.ErrNotExist if there is no file. It refuses a
	// file that others than its owner can read.
	Read() ([]byte, error)
}
