// Package updatetest fakes GitHub's release API and downloads for tests:
// requests to api.github.com and github.com go to a local TLS server.
package updatetest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rasalas/hoist/internal/update"
)

// Server is a fake GitHub with releases.
type Server struct {
	srv *httptest.Server
	mu  sync.Mutex
	// Latest is the tag the API names as the latest release.
	Latest string
	// Files maps "v<version>/<file>" to its content.
	Files map[string][]byte
	// Handler, when set, answers every request instead.
	Handler http.HandlerFunc
	// Requests counts the requests the server answered.
	Requests atomic.Int64
}

// New starts a fake GitHub that is stopped when t ends.
func New(t testing.TB) *Server {
	s := &Server{Files: map[string][]byte{}}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.Requests.Add(1)
	s.mu.Lock()
	h, latest := s.Handler, s.Latest
	s.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	switch {
	case r.Host == "api.github.com" && r.URL.Path == "/repos/"+update.Repo+"/releases/latest":
		if latest == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"tag_name":%q,"name":"x"}`, latest)
	case r.Host == "github.com" && strings.HasPrefix(r.URL.Path, "/"+update.Repo+"/releases/download/"):
		s.mu.Lock()
		b, ok := s.Files[strings.TrimPrefix(r.URL.Path, "/"+update.Repo+"/releases/download/")]
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	default:
		http.NotFound(w, r)
	}
}

// SetHandler replaces the fake's answers.
func (s *Server) SetHandler(h http.HandlerFunc) {
	s.mu.Lock()
	s.Handler = h
	s.mu.Unlock()
}

// Client sends every request to the fake, keeping the original host.
func (s *Server) Client() *http.Client {
	base := s.srv.Client().Transport
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Host = r.URL.Host
		r.URL.Host = s.srv.Listener.Addr().String()
		return base.RoundTrip(r)
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Release publishes version with bin as hoist for goos/goarch, plus checksums.txt.
func (s *Server) Release(t testing.TB, version, goos, goarch string, bin []byte) {
	t.Helper()
	name := update.ArchiveName(version, goos, goarch)
	archive := Archive(t, goos, version, bin)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Files["v"+version+"/"+name] = archive
	sums := s.Files["v"+version+"/checksums.txt"]
	if sums == nil {
		sums = fmt.Appendf(nil, "%x  hoist_%s_other.tar.gz\n", sha256.Sum256(nil), version)
	}
	s.Files["v"+version+"/checksums.txt"] = fmt.Appendf(sums, "%x  %s\n", sha256.Sum256(archive), name)
}

// Archive packs bin as GoReleaser does: a zip on Windows, else a tar.gz,
// with the binary next to the README.
func Archive(t testing.TB, goos, version string, bin []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	exe := "hoist"
	if goos == "windows" {
		exe += ".exe"
		zw := zip.NewWriter(&b)
		for _, f := range []struct {
			name string
			data []byte
		}{{"README.md", []byte("readme")}, {exe, bin}} {
			w, err := zw.Create(f.name)
			if err != nil {
				t.Fatal(err)
			}
			w.Write(f.data)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		data []byte
	}{{"README.md", []byte("readme")}, {exe, bin}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(f.data)
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}
