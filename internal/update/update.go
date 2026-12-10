// Package update finds hoist's releases on GitHub, checks a download against
// the release's checksums.txt and replaces the running binary (ADR 049).
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// Repo is where releases are published.
const Repo = "Rasalas/hoist"

const (
	latestURL   = "https://api.github.com/repos/" + Repo + "/releases/latest"
	downloadURL = "https://github.com/" + Repo + "/releases/download/"
	// maxArchive bounds a download; a release archive is a few MB.
	maxArchive = 64 << 20
)

// ErrRateLimited means GitHub refused an unauthenticated API request.
var ErrRateLimited = errors.New("GitHub's API rate limit for this network is used up")

// Client reads releases over HTTPS only.
type Client struct {
	HTTP *http.Client
}

// New returns a client on hc's transport that follows redirects only to HTTPS.
func New(hc *http.Client) Client {
	c := http.Client{Timeout: 2 * time.Minute}
	if hc != nil {
		c.Transport, c.Jar = hc.Transport, hc.Jar
	}
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" {
			return fmt.Errorf("refusing a redirect to %s: not HTTPS", r.URL.Redacted())
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}
	return Client{HTTP: &c}
}

// Latest returns the newest release's version without the v.
func (c Client) Latest(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("ask GitHub for the latest release: %w", err)
	}
	defer resp.Body.Close()
	if err := rateLimited(resp); err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", errors.New("no release of hoist is published yet")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ask GitHub for the latest release: %s", resp.Status)
	}
	var rel struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil || rel.Tag == "" {
		return "", fmt.Errorf("read the latest release: %v", err)
	}
	return strings.TrimPrefix(rel.Tag, "v"), nil
}

func rateLimited(resp *http.Response) error {
	if (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests) || resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return nil
	}
	if s, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return fmt.Errorf("%w until %s; try again then, or pass --version", ErrRateLimited, time.Unix(s, 0).Format("15:04"))
	}
	return fmt.Errorf("%w; try again in an hour, or pass --version", ErrRateLimited)
}

// ArchiveName is the release archive for one platform (.goreleaser.yaml).
func ArchiveName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("hoist_%s_%s_%s%s", version, goos, goarch, ext)
}

// Binary downloads the release archive for goos/goarch, verifies it against
// checksums.txt and returns the hoist binary in it.
func (c Client) Binary(ctx context.Context, version, goos, goarch string) ([]byte, error) {
	name := ArchiveName(version, goos, goarch)
	sums, err := c.get(ctx, version, "checksums.txt", 1<<20)
	if err != nil {
		return nil, err
	}
	want, err := checksum(sums, name)
	if err != nil {
		return nil, err
	}
	archive, err := c.get(ctx, version, name, maxArchive)
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("%s does not match its checksum in checksums.txt; nothing was replaced", name)
	}
	exe := "hoist"
	if goos == "windows" {
		exe += ".exe"
	}
	if goos == "windows" {
		return fromZip(archive, exe)
	}
	return fromTarGz(archive, exe)
}

func (c Client) get(ctx context.Context, version, file string, limit int64) ([]byte, error) {
	u := downloadURL + "v" + version + "/" + file
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", file, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("release v%s has no %s", version, file)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", file, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", file, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d bytes", file, limit)
	}
	return b, nil
}

// checksum finds name's sha256 in a checksums.txt ("<hex>  <name>" lines).
func checksum(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt lists no %s", name)
}

func fromTarGz(b []byte, exe string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == exe {
			return io.ReadAll(io.LimitReader(tr, maxArchive))
		}
	}
	return nil, fmt.Errorf("the archive holds no %s", exe)
}

func fromZip(b []byte, exe string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if path.Base(f.Name) != exe || f.FileInfo().IsDir() {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, maxArchive))
	}
	return nil, fmt.Errorf("the archive holds no %s", exe)
}

// Newer reports whether version a is newer than b ("1.2.3", "1.2.3-rc.1").
func Newer(a, b string) bool { return compare(a, b) > 0 }

func compare(a, b string) int {
	ma, pa, _ := strings.Cut(strings.TrimPrefix(a, "v"), "-")
	mb, pb, _ := strings.Cut(strings.TrimPrefix(b, "v"), "-")
	fa, fb := strings.Split(ma, "."), strings.Split(mb, ".")
	for i := 0; i < 3; i++ {
		x, y := num(fa, i), num(fb, i)
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	switch {
	case pa == pb:
		return 0
	case pa == "": // a release is newer than its pre-releases
		return 1
	case pb == "":
		return -1
	case pa > pb:
		return 1
	}
	return -1
}

func num(f []string, i int) int {
	if i >= len(f) {
		return 0
	}
	n, _ := strconv.Atoi(f[i])
	return n
}
