package domain

import "testing"

func TestParseContentType(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want WebhookContentType
		err  error
	}{
		{
			name: "JSON",
			s:    "application/json",
			want: WebhookContentTypeJSON,
		},
		{
			name: "Form",
			s:    "application/x-www-form-urlencoded",
			want: WebhookContentTypeForm,
		},
		{
			name: "Invalid",
			s:    "application/invalid",
			err:  ErrInvalidWebhookContentType,
			want: -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseWebhookContentType(tt.s)
			if err != tt.err {
				t.Errorf("ParseWebhookContentType() error = %v, wantErr %v", err, tt.err)
				return
			}
			if got != tt.want {
				t.Errorf("ParseWebhookContentType() got = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUnmarshalText(t *testing.T) {
	tests := []struct {
		name    string
		text    []byte
		want    WebhookContentType
		wantErr bool
	}{
		{
			name: "JSON",
			text: []byte("application/json"),
			want: WebhookContentTypeJSON,
		},
		{
			name: "Form",
			text: []byte("application/x-www-form-urlencoded"),
			want: WebhookContentTypeForm,
		},
		{
			name:    "Invalid",
			text:    []byte("application/invalid"),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := new(WebhookContentType)
			if err := c.UnmarshalText(tt.text); (err != nil) != tt.wantErr {
				t.Errorf("WebhookContentType.UnmarshalText() error = %v, wantErr %v", err, tt.wantErr)
			}
			if *c != tt.want {
				t.Errorf("WebhookContentType.UnmarshalText() got = %v, want %v", *c, tt.want)
			}
		})
	}
}

func TestMarshalText(t *testing.T) {
	tests := []struct {
		name    string
		c       WebhookContentType
		want    []byte
		wantErr bool
	}{
		{
			name: "JSON",
			c:    WebhookContentTypeJSON,
			want: []byte("application/json"),
		},
		{
			name: "Form",
			c:    WebhookContentTypeForm,
			want: []byte("application/x-www-form-urlencoded"),
		},
		{
			name:    "Invalid",
			c:       WebhookContentType(-1),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := tt.c.MarshalText()
			if (err != nil) != tt.wantErr {
				t.Errorf("WebhookContentType.MarshalText() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if string(b) != string(tt.want) {
				t.Errorf("WebhookContentType.MarshalText() got = %v, want %v", string(b), string(tt.want))
			}
		})
	}
}
