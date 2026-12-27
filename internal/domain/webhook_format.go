package domain

import (
	"errors"
	"fmt"
)

// ErrInvalidWebhookFormat is returned when a webhook's body format is unknown or
// can't be sent with its content type.
var ErrInvalidWebhookFormat = errors.New("invalid webhook format")

// ValidateWebhookFormat checks that format is known and can be sent as contentType.
func ValidateWebhookFormat(format string, contentType WebhookContentType) error {
	switch format {
	case WebhookFormatLegacy:
		return nil
	case WebhookFormatStandard:
		if contentType != WebhookContentTypeJSON {
			return fmt.Errorf("%w: standard needs the json content type", ErrInvalidWebhookFormat)
		}
		return nil
	}
	return fmt.Errorf("%w: %q (use legacy or standard)", ErrInvalidWebhookFormat, format)
}
