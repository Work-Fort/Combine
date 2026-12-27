package domain

import (
	"encoding"
	"errors"
	"strings"
)

// WebhookContentType is the type of content that will be sent in a webhook request.
type WebhookContentType int8

const (
	// WebhookContentTypeJSON is the JSON content type.
	WebhookContentTypeJSON WebhookContentType = iota
	// WebhookContentTypeForm is the form content type.
	WebhookContentTypeForm
)

var webhookContentTypeStrings = map[WebhookContentType]string{
	WebhookContentTypeJSON: "application/json",
	WebhookContentTypeForm: "application/x-www-form-urlencoded",
}

// String returns the string representation of the content type.
func (c WebhookContentType) String() string {
	return webhookContentTypeStrings[c]
}

var stringWebhookContentType = map[string]WebhookContentType{
	"application/json":                  WebhookContentTypeJSON,
	"application/x-www-form-urlencoded": WebhookContentTypeForm,
}

// ErrInvalidWebhookContentType is returned when the content type is invalid.
var ErrInvalidWebhookContentType = errors.New("invalid content type")

// ParseWebhookContentType parses a content type string and returns the content type.
func ParseWebhookContentType(s string) (WebhookContentType, error) {
	for k, v := range stringWebhookContentType {
		if strings.HasPrefix(s, k) {
			return v, nil
		}
	}

	return -1, ErrInvalidWebhookContentType
}

var (
	_ encoding.TextMarshaler   = WebhookContentType(0)
	_ encoding.TextUnmarshaler = (*WebhookContentType)(nil)
)

// UnmarshalText implements encoding.TextUnmarshaler.
func (c *WebhookContentType) UnmarshalText(text []byte) error {
	ct, err := ParseWebhookContentType(string(text))
	if err != nil {
		return err
	}

	*c = ct
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (c WebhookContentType) MarshalText() (text []byte, err error) {
	ct := c.String()
	if ct == "" {
		return nil, ErrInvalidWebhookContentType
	}

	return []byte(ct), nil
}
