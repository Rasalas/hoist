package ftp

import (
	"bufio"
	"errors"
	"time"
)

// HasFeature reports whether FEAT advertised name (e.g. "MLST").
func (c *ServerConn) HasFeature(name string) bool {
	_, ok := c.features[name]
	return ok
}

// ListLines runs a listing command such as "MLSD", "LIST -a" or "LIST" in
// the current directory and returns the raw lines.
func (c *ServerConn) ListLines(cmd string) ([]string, error) {
	conn, err := c.cmdDataConnFrom(0, "%s", cmd)
	if err != nil {
		return nil, err
	}
	r := &Response{conn: conn, c: c}
	var lines []string
	sc := bufio.NewScanner(c.options.wrapStream(r))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines, errors.Join(sc.Err(), r.Close())
}

// ParseMLSDLine parses one MLSD line (RFC 3659).
func ParseMLSDLine(line string, loc *time.Location) (*Entry, error) {
	return parseRFC3659ListLine(line, time.Time{}, loc)
}

// ParseListLine parses one LIST line in Unix, DOS/IIS or similar formats;
// times without a year are placed relative to now.
func ParseListLine(line string, now time.Time, loc *time.Location) (*Entry, error) {
	return parseListLine(line, now, loc)
}

// MDTM asks for a file's modification time (UTC) whether or not FEAT lists
// MDTM: some servers answer it without implementing FEAT.
func (c *ServerConn) MDTM(path string) (time.Time, error) {
	_, msg, err := c.cmd(StatusFile, "MDTM %s", path)
	if err != nil {
		return time.Time{}, err
	}
	return time.ParseInLocation(timeFormat, msg, time.UTC)
}
