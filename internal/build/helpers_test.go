package build

import (
	"archive/tar"
	"io"
)

func ioPipe() (*io.PipeReader, *io.PipeWriter) { return io.Pipe() }

type tarW struct{ *tar.Writer }

func newTar(w io.Writer) tarW { return tarW{tar.NewWriter(w)} }

func (t tarW) file(name, body string) {
	t.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	io.WriteString(t, body)
	t.Close()
}
