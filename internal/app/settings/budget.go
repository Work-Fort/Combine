package settings

import (
	"fmt"

	"github.com/dustin/go-humanize"
)

// ParseWebBundleBudget returns the bytes of a budget such as 100GiB, or of a
// plain number of bytes. 0 refuses every upload that needs space.
func ParseWebBundleBudget(v string) (int64, error) {
	n, err := humanize.ParseBytes(v)
	if err != nil || n > 1<<60 {
		return 0, fmt.Errorf("must be a size from 0 to 1EiB, such as 100GiB")
	}
	return int64(n), nil
}
