package remote

import (
	"context"
	"errors"
	"io/fs"
	"net/textproto"
	"time"

	"github.com/rasalas/hoist/internal/ftp"
)

// ErrNoModTime means the server cannot report a file's time to the second.
var ErrNoModTime = errors.New("the server reports no exact modification time")

// ModTimer reports a file's modification time to the second, where listings
// may show only minutes (FTP MLST or MDTM, ADR 046).
type ModTimer interface {
	ModTime(ctx context.Context, p string) (time.Time, error)
}

// ModTime asks c for p's exact modification time, looking through
// Reconnecting and Wrappers; ErrNoModTime when c cannot tell.
func ModTime(ctx context.Context, c Client, p string) (time.Time, error) {
	if w, ok := c.(Wrapper); ok {
		return ModTime(ctx, w.Unwrap(), p)
	}
	if mt, ok := c.(ModTimer); ok {
		return mt.ModTime(ctx, p)
	}
	return time.Time{}, ErrNoModTime
}

func (r *reconnecting) ModTime(ctx context.Context, p string) (time.Time, error) {
	c := r.current()
	t, err := ModTime(ctx, c, p)
	if err == nil || !IsConnLost(err) || ctx.Err() != nil {
		return t, err
	}
	if c, err = r.reconnect(ctx, c); err != nil {
		return time.Time{}, err
	}
	return ModTime(ctx, c, p)
}

// ModTime uses MLST where FEAT lists it, MDTM otherwise (also without FEAT,
// as pure-ftpd answers it); both are UTC.
func (c *ftpClient) ModTime(ctx context.Context, p string) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var t time.Time
	err := error(ErrNoModTime)
	var te *textproto.Error
	if c.conn.HasFeature("MLST") {
		var e *ftp.Entry
		if e, err = c.conn.GetEntry(p); err == nil {
			t = e.Time
		}
	}
	if (errors.Is(err, ErrNoModTime) || errors.As(err, &te) && te.Code == ftp.StatusNotImplemented) && !c.noMDTM {
		t, err = c.conn.MDTM(p)
		if errors.As(err, &te) && (te.Code == ftp.StatusBadCommand || te.Code == ftp.StatusNotImplemented || te.Code == ftp.StatusBadArguments) {
			c.noMDTM, err = true, ErrNoModTime
		}
	}
	switch {
	case errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable:
		return time.Time{}, &fs.PathError{Op: "mdtm", Path: p, Err: fs.ErrNotExist}
	case err != nil:
		return time.Time{}, err
	case t.IsZero():
		return time.Time{}, ErrNoModTime
	}
	return t.UTC(), nil
}
