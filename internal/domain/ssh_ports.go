package domain

// SSHUserCAs is the port to the authorities whose SSH user certificates are
// accepted.
type SSHUserCAs interface {
	// Keys returns the keys that are trusted now.
	Keys() ([]AuthorizedKey, error)
}
