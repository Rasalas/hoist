package deploy

import (
	"crypto/sha256"

	"github.com/rasalas/hoist/internal/eol"
)

// acceptLineEndings clears st's drift when the server copy saved at file
// equals, apart from line endings, the expected content, the content hoist
// pull merged or the upload itself: replacing it loses nobody's edit (ADR
// 054). An expectation known only by its checksum stays byte-exact.
func (st *State) acceptLineEndings(file string) error {
	if st.Drift == "" {
		return nil
	}
	server, err := eol.OfFile(file)
	if err != nil {
		return err
	}
	if st.Base.Earlier != nil {
		if done, err := st.acceptEarlier(server); done || err != nil {
			return err
		}
	}
	style := server.Style()
	if style == "" {
		return nil
	}
	if b := st.Base; b.Exists && b.Content != nil && eol.Of(b.Content).Same(server) {
		st.Drift, st.LineEndings = "", style
		return nil
	}
	if st.Base.pulledCopy != nil {
		if data, ok := st.Base.pulledCopy(); ok && eol.Of(data).Same(server) {
			st.Drift, st.LineEndings, st.Pulled = "", style, true
			return nil
		}
	}
	if st.Item.Op == Upload {
		if local, err := eol.OfFile(st.Item.Local); err == nil && local.Same(server) {
			st.Drift, st.LineEndings = "", style
		}
	}
	return nil
}

// acceptEarlier clears st's drift when the server copy is any version the
// expectation offers; an exact one wins over one with other line endings.
func (st *State) acceptEarlier(server eol.Digest) (bool, error) {
	exact, text := false, false
	err := st.Base.Earlier(func(b []byte) bool {
		exact = int64(len(b)) == st.Size && sha256.Sum256(b) == st.Sum
		text = text || server.Style() != "" && eol.Of(b).Same(server)
		return exact
	})
	if err != nil || !exact && !text {
		return false, err
	}
	st.Drift = ""
	if !exact {
		st.LineEndings = server.Style()
	}
	return true, nil
}
