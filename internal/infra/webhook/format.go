package webhook

import (
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ErrInvalidFormat is returned when a webhook's body format is unknown or
// can't be sent with its content type.
var ErrInvalidFormat = errors.New("invalid webhook format")

// ValidateFormat checks that format is known and can be sent as contentType.
func ValidateFormat(format string, contentType ContentType) error {
	switch format {
	case domain.WebhookFormatLegacy:
		return nil
	case domain.WebhookFormatStandard:
		if contentType != ContentTypeJSON {
			return fmt.Errorf("%w: standard needs the json content type", ErrInvalidFormat)
		}
		return nil
	}
	return fmt.Errorf("%w: %q (use legacy or standard)", ErrInvalidFormat, format)
}
