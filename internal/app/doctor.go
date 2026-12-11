package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/config"
	"github.com/rasalas/hoist/internal/deploy"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// DoctorOptions are the flags of hoist doctor.
type DoctorOptions struct {
	TrustHost bool
}

// DoctorReport is the result of hoist doctor.
type DoctorReport struct {
	Target   *config.Target
	URL      string
	Result   string // ok, exposed, error
	ExitCode int
	Checks   []DoctorCheck
	// Unchecked counts risky server files beyond the probe limit.
	Unchecked int
	Error     string
	// VSCodeIgnored are the sftp.json fields hoist ignores on purpose.
	VSCodeIgnored []string
}

// DoctorCheck is one URL hoist doctor fetched.
type DoctorCheck struct {
	Path   string // below the remote root
	URL    string
	Status int    // HTTP status, 0 when there was no answer
	Result string // protected, exposed, unclear
	Note   string
}

// maxProbes caps the risky files hoist doctor fetches per run.
const maxProbes = 50

// Doctor checks over HTTP(S) that the target's site does not serve hoist's
// .hoist/ files or risky files that are on the server (ADR 033). It reads
// the server and fetches only URLs below the target's url, without
// following redirects.
func (a *App) Doctor(ctx context.Context, o DoctorOptions) error {
	s, err := a.LoadSession()
	if err != nil {
		return err
	}
	t := s.Target
	rep := &DoctorReport{Target: t, URL: t.SiteURL, VSCodeIgnored: t.VSCodeIgnored}
	if note := vscodeIgnored(t); note != "" {
		a.emit(Info{Text: note, Now: true})
	}
	fail := func(err error) error {
		rep.Result, rep.Error, rep.ExitCode = "error", err.Error(), ExitCode(err)
		a.emit(Report{Doc: rep})
		return err
	}
	if t.SiteURL == "" {
		return fail(Usagef("target %s has no url; add url = \"https://…\" to it in .hoist/config.toml", t.Name))
	}
	base, err := url.Parse(t.SiteURL)
	if err != nil {
		return fail(Usage(err))
	}
	m, err := deploy.NewMapper(s.Project.Root, t)
	if err != nil {
		return fail(Usage(err))
	}
	a.header("doctor", s)
	defer a.emit(Idle{})
	c, err := a.connect(ctx, t, o.TrustHost)
	if err != nil {
		return fail(Failure(err))
	}
	defer c.Close()
	a.emit(Busy{Text: "Reading .hoist/ on the server"})
	st, err := meta.Store{C: c, Root: t.MetaRoot()}.ReadState(ctx)
	if err != nil {
		return fail(Failure(err))
	}
	a.emit(Idle{})
	a.targetCard(s, c.status())
	if t.IsReleases() {
		// The web root lies in the live release.
		if _, err := needLive(ctx, c, t, "doctor"); err != nil {
			return fail(err)
		}
	}

	checks, unchecked, answered, n, err := a.doctorChecks(ctx, s, c, m, base, st)
	if err != nil {
		return fail(Failure(err))
	}
	rep.Checks, rep.Unchecked = checks, unchecked
	a.emit(Idle{})
	rep.Result = "ok"
	for _, ch := range rep.Checks {
		if ch.Result == "exposed" {
			rep.Result = "exposed"
		}
	}
	a.emit(doctorMessage(rep))
	switch {
	case rep.Result == "exposed":
		rep.ExitCode = ExitDrift
		a.emit(Report{Doc: rep})
		return Silent(ExitDrift)
	case n > 0 && answered == 0:
		return fail(Failure(fmt.Errorf("%s did not answer", t.SiteURL)))
	}
	a.emit(Report{Doc: rep})
	return nil
}

// httpClient fetches without following redirects: hoist only asks the target's own URLs.
func (rt *Runtime) httpClient() *http.Client {
	c := http.Client{Timeout: 15 * time.Second}
	if rt.HTTP != nil {
		c = *rt.HTTP
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// siteURL is rel below the site's base URL.
func siteURL(base *url.URL, rel string) string {
	u := *base
	u.Path = strings.TrimSuffix(base.Path, "/") + "/" + rel
	u.RawPath = ""
	return u.String()
}

// fetch asks for one file. It counts as exposed only when the answer is a
// success with the file's size; a front controller answering 200 for every
// path is unclear rather than a false alarm.
func fetch(ctx context.Context, hc *http.Client, base *url.URL, rel string, size int64, version string) DoctorCheck {
	ch := DoctorCheck{Path: rel, URL: siteURL(base, rel)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ch.URL, nil)
	if err != nil {
		ch.Result, ch.Note = "unclear", err.Error()
		return ch
	}
	req.Header.Set("User-Agent", "hoist-doctor/"+version)
	res, err := hc.Do(req)
	if err != nil {
		ch.Result, ch.Note = "unclear", errText(err)
		return ch
	}
	defer res.Body.Close()
	ch.Status = res.StatusCode
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		n, _ := io.Copy(io.Discard, io.LimitReader(res.Body, size+1))
		if n == size {
			ch.Result, ch.Note = "exposed", "anyone can download it"
		} else {
			ch.Result, ch.Note = "unclear", fmt.Sprintf("answered %d with other content (%d bytes instead of %d)", res.StatusCode, n, size)
		}
	case res.StatusCode >= 300 && res.StatusCode < 400:
		ch.Result, ch.Note = "protected", "redirects to "+res.Header.Get("Location")
	case res.StatusCode == 401 || res.StatusCode == 403 || res.StatusCode == 404 || res.StatusCode == 410:
		ch.Result = "protected"
	default:
		ch.Result, ch.Note = "unclear", "answered "+res.Status
	}
	return ch
}

func doctorMessage(rep *DoctorReport) Message {
	var notes []Note
	exposed, unclear := 0, 0
	for _, ch := range rep.Checks {
		label := ch.Path
		if ch.Status != 0 {
			label += fmt.Sprintf("  %d", ch.Status)
		}
		if ch.Note != "" {
			label += "  " + ch.Note
		}
		switch ch.Result {
		case "exposed":
			exposed++
			notes = append(notes, badNote(label))
		case "unclear":
			unclear++
			notes = append(notes, warnNote(label))
		default:
			notes = append(notes, okNote(label))
		}
	}
	if len(rep.Checks) == 0 {
		notes = append(notes, muted("nothing to check: no .hoist/ files and no risky files on the server"))
	}
	if rep.Unchecked > 0 {
		notes = append(notes, muted(fmt.Sprintf("%d more risky %s not checked", rep.Unchecked, plural(rep.Unchecked, "file"))))
	}
	if exposed > 0 {
		notes = append(notes, muted("remove these files from the server, or deny access to them (.htaccess or the host's settings)"))
		return Message{Kind: MessageFail, Title: []string{fmt.Sprintf("%d %s served publicly", exposed, plural(exposed, "file is", "files are")), rep.URL}, Notes: notes}
	}
	if unclear > 0 {
		return Message{Kind: MessageWarn, Title: []string{"Nothing exposed, " + fmt.Sprintf("%d unclear", unclear), rep.URL}, Notes: notes}
	}
	return Message{Kind: MessageOK, Title: []string{"Nothing exposed", rep.URL}, Notes: notes}
}

// probeMeta warns after a push when the site serves the deploy marker:
// the server ignores the .htaccess that protects .hoist/.
func (a *App) probeMeta(ctx context.Context, t *config.Target, marker []byte, rep *RunReport) {
	if t.SiteURL == "" || marker == nil {
		return
	}
	base, err := url.Parse(t.SiteURL)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ch := fetch(ctx, a.RT.httpClient(), base, ".hoist/"+meta.MarkerFile, int64(len(marker)), a.RT.Version)
	if ch.Result != "exposed" {
		return
	}
	w := ch.URL + " is publicly readable; run hoist doctor"
	rep.Warnings = append(rep.Warnings, w)
	a.emit(Warn{Text: w, Now: true})
}

// doctorChecks fetches the server's .hoist/ files (when they lie in the web
// root) and its risky files through the target's url.
func (a *App) doctorChecks(ctx context.Context, s *Session, c remote.Client, m *deploy.Mapper, base *url.URL, st meta.State) (checks []DoctorCheck, unchecked, answered, probed int, err error) {
	t := s.Target
	type probe struct {
		rel  string
		size int64
	}
	var probes []probe
	// The marker is only reachable over HTTP when .hoist/ lies in the web root.
	if t.WebRoot() == t.MetaRoot() {
		if st.MarkerRaw != nil {
			probes = append(probes, probe{".hoist/" + meta.MarkerFile, int64(len(st.MarkerRaw))})
		}
		if st.IncludesRaw != nil {
			probes = append(probes, probe{".hoist/" + meta.IncludesFile, int64(len(st.IncludesRaw))})
		}
	}
	a.emit(Busy{Text: "Looking for risky files on the server"})
	var risky []probe
	root := strings.TrimSuffix(t.WebRoot(), "/")
	var scripts []DoctorCheck
	err = remote.Walk(ctx, c, t.WebRoot(), func(e remote.Entry) error {
		rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, root), "/")
		if !e.IsDir && (meta.IsAgentScript(e.Name) || meta.IsOpcacheScript(e.Name)) && e.Name != a.agentName {
			// A killed run left it: reachable by anyone, though it answers only signed requests.
			scripts = append(scripts, DoctorCheck{Path: rel, URL: siteURL(base, rel), Result: "exposed", Note: "a PHP script an interrupted hoist run left; hoist clean removes it"})
			return nil
		}
		if meta.IsReserved(e.Name) || rel == meta.Dir {
			if e.IsDir {
				return remote.ErrSkipDir
			}
			return nil
		}
		// URLs are relative to the web root, risk rules to the deployed tree.
		if !e.IsDir && m.Risk(filepath.Join(m.LocalDir, filepath.FromSlash(t.PublicDir), filepath.FromSlash(rel))) != "" {
			risky = append(risky, probe{rel, e.Size})
		}
		return nil
	})
	a.emit(Idle{})
	if err != nil {
		return nil, 0, 0, 0, err
	}
	if len(risky) > maxProbes {
		unchecked = len(risky) - maxProbes
		risky = risky[:maxProbes]
	}
	probes = append(probes, risky...)

	hc := a.RT.httpClient()
	a.emit(Busy{Text: "Fetching " + t.SiteURL})
	for _, p := range probes {
		ch := fetch(ctx, hc, base, p.rel, p.size, a.RT.Version)
		if ch.Status != 0 {
			answered++
		}
		checks = append(checks, ch)
	}
	// Fetches cut off by ctrl+c are not answers.
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, 0, err
	}
	return append(scripts, checks...), unchecked, answered, len(probes), nil
}
