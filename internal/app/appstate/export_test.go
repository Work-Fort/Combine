package appstate

import (
	"archive/tar"
	"context"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// What the tests need, which are in a package of their own to use the adapters.

const (
	WriteTTL       = writeTTL
	MaxPathLength  = maxPathLength
	MaxRecipients  = maxRecipients
	MaxLabelLength = maxLabelLength
)

func (m *Module) Clock() func() time.Time              { return m.now }
func (m *Module) SetClock(now func() time.Time)        { m.now = now }
func (m *Module) Access() Access                       { return m.access }
func (m *Module) SetAccess(a Access)                   { m.access = a }
func (m *Module) Sweep(ctx context.Context) error      { return m.sweep(ctx) }
func (s *Snapshot) Proto() *combinev1.AppStateSnapshot { return s.proto() }

func (m *Module) ExportTable(ctx context.Context, out *tar.Writer, table string) (int, error) {
	return m.exportTable(ctx, out, table)
}
