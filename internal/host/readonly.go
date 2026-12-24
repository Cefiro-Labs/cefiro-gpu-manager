package host

import (
	"context"
	"io/fs"
)

// ReadOnly wraps a Host and refuses every change.
func ReadOnly(h Host) Host { return readOnly{h} }

type readOnly struct{ Host }

func (r readOnly) Info() Info {
	i := r.Host.Info()
	i.ReadOnly = true
	return i
}
func (readOnly) WriteFile(string, []byte, fs.FileMode) error { return ErrReadOnly }
func (readOnly) WriteAttr(string, string) error              { return ErrReadOnly }
func (readOnly) Remove(string) error                         { return ErrReadOnly }
func (readOnly) MkdirAll(string) error                       { return ErrReadOnly }
func (r readOnly) Run(ctx context.Context, c Cmd) (Result, error) {
	if !c.Safe {
		return Result{}, ErrReadOnly
	}
	return r.Host.Run(ctx, c)
}
