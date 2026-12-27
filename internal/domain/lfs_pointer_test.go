package domain

import (
	"errors"
	"path"
	"strconv"
	"testing"
)

func TestReadPointer(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		want     LFSPointer
		wantErr  error
		wantErrp interface{}
	}{
		{
			name: "valid pointer",
			content: `version https://git-lfs.github.com/spec/v1
oid sha256:1234567890123456789012345678901234567890123456789012345678901234
size 1234
`,
			want: LFSPointer{
				Oid:  "1234567890123456789012345678901234567890123456789012345678901234",
				Size: 1234,
			},
		},
		{
			name: "invalid prefix",
			content: `version https://foobar/spec/v2
oid sha256:1234567890123456789012345678901234567890123456789012345678901234
size 1234
`,
			wantErr: ErrLFSMissingPrefix,
		},
		{
			name: "invalid oid",
			content: `version https://git-lfs.github.com/spec/v1
oid sha256:&2345a78$012345678901234567890123456789012345678901234567890123
size 1234
`,
			wantErr: ErrLFSInvalidOID,
		},
		{
			name: "invalid size",
			content: `version https://git-lfs.github.com/spec/v1
oid sha256:1234567890123456789012345678901234567890123456789012345678901234
size abc
`,
			wantErrp: &strconv.NumError{},
		},
		{
			name: "invalid structure",
			content: `version https://git-lfs.github.com/spec/v1
`,
			wantErr: ErrLFSInvalidStructure,
		},
		{
			name:    "empty pointer",
			wantErr: ErrLFSMissingPrefix,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseLFSPointer([]byte(tc.content))
			if err != tc.wantErr && !errors.As(err, &tc.wantErrp) {
				t.Errorf("ParseLFSPointer() error = %v(%T), wantErr %v(%T)", err, err, tc.wantErr, tc.wantErr)
				return
			}
			if err != nil {
				return
			}

			if err == nil {
				if !p.IsValid() {
					t.Errorf("Expected a valid pointer")
					return
				}
				if path.Join(p.Oid[:2], p.Oid[2:4], p.Oid) != p.RelativePath() {
					t.Errorf("Expected a valid relative path")
					return
				}
			}

			if p.Oid != tc.want.Oid {
				t.Errorf("ParseLFSPointer() oid = %v, want %v", p.Oid, tc.want.Oid)
			}
			if p.Size != tc.want.Size {
				t.Errorf("ParseLFSPointer() size = %v, want %v", p.Size, tc.want.Size)
			}
		})
	}
}
