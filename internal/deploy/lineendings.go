package deploy

import "github.com/rasalas/hoist/internal/eol"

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
