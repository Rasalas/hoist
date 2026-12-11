// Package agenttest answers requests to the PHP agent the way the script
// would, for tests and hoist demo without PHP: it reads the uploaded script,
// its key and the deploy lock through a remote.Client and checks every
// request like the script does. The real script is tested in internal/agent
// against PHP and in the integration tests.
package agenttest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/rasalas/hoist/internal/agent"
	"github.com/rasalas/hoist/internal/meta"
	"github.com/rasalas/hoist/internal/remote"
)

// Server is an http.Handler for the site's URL.
type Server struct {
	C remote.Client
	// WebRoot is the folder the site's URL serves; MetaRoot holds .hoist/
	// (the remote root).
	WebRoot, MetaRoot string
	// Task answers an action with its output and exit code; nil succeeds
	// without output. An error fails before the task starts.
	Task func(a agent.Action, env map[string]string, out io.Writer) (int, error)
	// Opcache is the OPcache answer; "" means ok.
	Opcache string
	// Text serves the script as text, like a host where PHP does not run.
	Text bool
	// BreakOff answers 502 to task requests after running them, like a proxy that gave up.
	BreakOff bool

	mu       sync.Mutex
	Requests []string // the actions it accepted
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusNotFound)
}

func (s *Server) read(ctx context.Context, p string) ([]byte, error) {
	var b bytes.Buffer
	if _, err := s.C.Stat(ctx, p); err != nil {
		return nil, err
	}
	err := s.C.Download(ctx, p, &b, 0)
	return b.Bytes(), err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := context.Background()
	name := path.Base(r.URL.Path)
	if !meta.IsAgentScript(name) {
		notFound(w)
		return
	}
	src, err := s.read(ctx, remote.Join(s.WebRoot, name))
	if err != nil {
		notFound(w)
		return
	}
	if s.Text {
		w.Header().Set("Content-Type", "text/plain")
		w.Write(src)
		return
	}
	cfg, err := agent.ParseConfig(src)
	if err != nil {
		http.Error(w, "PHP Parse error", http.StatusInternalServerError)
		return
	}
	file := func(kind string) string { return meta.AgentFile(s.MetaRoot, cfg.ID, kind) }
	keyHex := cfg.Key
	if keyHex == "" {
		b, _ := s.read(ctx, file(meta.AgentKey))
		keyHex = strings.TrimSpace(string(b))
	}
	key, _ := hex.DecodeString(keyHex)
	body, _ := io.ReadAll(io.LimitReader(r.Body, agent.MaxBody+1))
	seq, _ := strconv.ParseInt(r.Header.Get(agent.HeaderSeq), 10, 64)
	nonce, sig := r.Header.Get(agent.HeaderNonce), r.Header.Get(agent.HeaderSignature)
	if r.Method != http.MethodPost || len(key) != 32 || seq < 1 || len(nonce) != 32 || len(body) > agent.MaxBody ||
		agent.Sign(key, name, seq, nonce, body) != sig {
		notFound(w)
		return
	}
	var req agent.Request
	if json.Unmarshal(body, &req) != nil || req.Lock != cfg.Lock {
		notFound(w)
		return
	}
	lb, _ := s.read(ctx, meta.LockPath(s.MetaRoot))
	if l, err := meta.ParseLock(lb); err != nil || l.Token != cfg.Lock {
		notFound(w)
		return
	}
	switch {
	case req.Action == "task" && req.Task != nil && *req.Task >= 0 && *req.Task < len(cfg.Actions):
	case req.Action == "probe" || req.Action == "shutdown":
	default:
		notFound(w)
		return
	}
	last, _ := s.read(ctx, file(meta.AgentSeq))
	if n, _ := strconv.ParseInt(string(last), 10, 64); seq <= n {
		notFound(w)
		return
	}
	_ = s.C.Upload(ctx, strings.NewReader(strconv.FormatInt(seq, 10)), file(meta.AgentSeq))
	s.mu.Lock()
	s.Requests = append(s.Requests, req.Action)
	s.mu.Unlock()

	done := func(code int, msg string, extra map[string]any) agent.Event {
		d := map[string]any{"seq": seq, "code": code, "error": msg}
		for k, v := range extra {
			d[k] = v
		}
		raw, _ := json.Marshal(d)
		return agent.Event{T: "done", Body: string(raw), MAC: agent.SignDone(key, string(raw))}
	}
	var events []agent.Event
	switch req.Action {
	case "probe":
		events = append(events, done(0, "", map[string]any{"info": agent.Probe{PHP: "8.3.14", SAPI: "fpm-fcgi", Opcache: "on", Laravel: true, Artisan: true,
			Symlink: true, SetTimeLimit: true, MaxExecutionTime: 30, Root: s.MetaRoot}}))
	case "shutdown":
		for _, p := range append(meta.AgentFiles(s.MetaRoot, cfg.ID), remote.Join(s.WebRoot, name)) {
			_ = s.C.Remove(ctx, p)
		}
		events = append(events, done(0, "", nil))
	default:
		a := cfg.Actions[*req.Task]
		var out bytes.Buffer
		code, extra, msg := 0, map[string]any{}, ""
		switch {
		case a.Kind == agent.KindOpcache:
			extra["opcache"] = "ok"
			if s.Opcache != "" {
				extra["opcache"] = s.Opcache
			}
		case s.Task != nil:
			c, err := s.Task(a, req.Env, &out)
			code = c
			if err != nil {
				code, msg = 1, err.Error()
			}
		}
		var lines []string
		for _, l := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
			if l != "" {
				lines = append(lines, l)
				events = append(events, agent.Event{T: "line", S: l})
			}
		}
		d := done(code, msg, extra)
		events = append(events, d)
		tail := lines[max(0, len(lines)-agent.TailLines):]
		st, _ := json.Marshal(agent.Status{Seq: seq, State: "done", Lines: len(lines), Tail: tail, Body: d.Body, MAC: d.MAC})
		_ = s.C.Upload(ctx, bytes.NewReader(st), file(meta.AgentStatus))
		if s.BreakOff {
			http.Error(w, "<h1>502 Bad Gateway</h1>", http.StatusBadGateway)
			return
		}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	for _, e := range events {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "%s\n", b)
	}
}

// Transport routes requests to h without a network, for http.Client.
type Transport struct{ H http.Handler }

func (t Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := &recorder{h: http.Header{}, code: http.StatusOK}
	t.H.ServeHTTP(rec, r)
	return &http.Response{StatusCode: rec.code, Status: fmt.Sprintf("%d %s", rec.code, http.StatusText(rec.code)), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: rec.h, Body: io.NopCloser(&rec.body), Request: r}, nil
}

type recorder struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.h }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(code int)        { r.code = code }
