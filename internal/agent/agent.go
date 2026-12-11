// Package agent generates the temporary PHP agent that runs tasks on hosts
// without a shell, and speaks its signed protocol (ADR 052). Uploading and
// removing the script is a server write; internal/deploy does that.
package agent

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rasalas/hoist/internal/meta"
)

//go:embed agent.php
var source string

// Request headers. The body carries everything else; only the signature
// and its inputs travel in headers.
const (
	HeaderSeq       = "X-Hoist-Seq"
	HeaderNonce     = "X-Hoist-Nonce"
	HeaderSignature = "X-Hoist-Signature"
)

// MaxBody bounds a request body; the script refuses larger ones.
const MaxBody = 64 << 10

// TTL is how long the script lives after its upload or its last accepted
// request; after that every request removes it.
const TTL = 15 * time.Minute

// Kinds of actions.
const (
	KindArtisan = "artisan" // an artisan command, in-process
	KindPHP     = "php"     // a project file returning callable(array $ctx): int
	KindOpcache = "opcache" // opcache_reset() in the web server
)

// Action is one thing the script may do besides probe and shutdown.
type Action struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Argv    []string `json:"argv,omitempty"`    // artisan
	File    string   `json:"file,omitempty"`    // php, below the project root
	Symlink bool     `json:"symlink,omitempty"` // fails early without symlink()
}

// Script is one generated agent.
type Script struct {
	ID  string
	Key []byte
	// KeyInFile keeps the key in .hoist/ (outside the web root) instead of
	// in the script, so a server that sends the source shows no key.
	KeyInFile bool
	// UpMeta and UpLive count the folders from the script's folder, with
	// links resolved, up to the remote root and to the project root.
	UpMeta, UpLive int
	// Lock is the deploy lock token of the run.
	Lock    string
	Actions []Action
}

// New returns a script with a fresh id and key.
func New(actions []Action, lock string, upMeta, upLive int, keyInFile bool) (*Script, error) {
	id, key := make([]byte, 16), make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return &Script{ID: hex.EncodeToString(id), Key: key, KeyInFile: keyInFile, UpMeta: upMeta, UpLive: upLive, Lock: lock, Actions: actions}, nil
}

// Name is the script's file name.
func (s *Script) Name() string { return strings.TrimPrefix(meta.AgentScript("", s.ID), "/") }

// Config is what the script reads from its first line.
type Config struct {
	V       int               `json:"v"`
	ID      string            `json:"id"`
	Key     string            `json:"key"`
	UpMeta  int               `json:"up_meta"`
	UpLive  int               `json:"up_live"`
	Lock    string            `json:"lock"`
	TTL     int               `json:"ttl"`
	Files   map[string]string `json:"files"`
	Actions []Action          `json:"actions"`
}

func base(p string) string { return p[strings.LastIndex(p, "/")+1:] }

// Source is the PHP script.
func (s *Script) Source() []byte {
	c := Config{V: 1, ID: s.ID, UpMeta: s.UpMeta, UpLive: s.UpLive, Lock: s.Lock, TTL: int(TTL / time.Second), Actions: s.Actions,
		Files: map[string]string{"lock": meta.LockFile}}
	for _, k := range []string{meta.AgentKey, meta.AgentSeq, meta.AgentStatus, meta.AgentTemp} {
		c.Files[k] = base(meta.AgentFile("", s.ID, k))
	}
	if c.Actions == nil {
		c.Actions = []Action{}
	}
	if !s.KeyInFile {
		c.Key = hex.EncodeToString(s.Key)
	}
	raw, _ := json.Marshal(c)
	return []byte(strings.Replace(source, "@@CONFIG@@", base64.StdEncoding.EncodeToString(raw), 1))
}

// KeyFile is the content of the key file in .hoist/.
func (s *Script) KeyFile() []byte { return []byte(hex.EncodeToString(s.Key) + "\n") }

// ParseConfig reads the configuration back from a script (agenttest).
func ParseConfig(src []byte) (Config, error) {
	var c Config
	_, rest, ok := bytes.Cut(src, []byte("base64_decode('"))
	enc, _, ok2 := bytes.Cut(rest, []byte("'"))
	if !ok || !ok2 {
		return c, errors.New("no configuration in the script")
	}
	raw, err := base64.StdEncoding.DecodeString(string(enc))
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(raw, &c)
	return c, err
}

// Request is the body of a request.
type Request struct {
	Action string            `json:"action"` // probe, task or shutdown
	Lock   string            `json:"lock"`
	Task   *int              `json:"task,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
}

// Sign is the signature of a request to the script named name.
func Sign(key []byte, name string, seq int64, nonce string, body []byte) string {
	sum := sha256.Sum256(body)
	m := hmac.New(sha256.New, key)
	m.Write([]byte("POST\n" + name + "\n" + strconv.FormatInt(seq, 10) + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])))
	return hex.EncodeToString(m.Sum(nil))
}

// SignDone is the signature of a result body.
func SignDone(key []byte, body string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("done\n" + body))
	return hex.EncodeToString(m.Sum(nil))
}

// Event is one line of a response.
type Event struct {
	T    string `json:"t"` // line or done
	S    string `json:"s,omitempty"`
	Body string `json:"body,omitempty"`
	MAC  string `json:"mac,omitempty"`
}

// Done is the signed result of a request.
type Done struct {
	Seq     int64  `json:"seq"`
	Code    int    `json:"code"`
	Error   string `json:"error"`
	Opcache string `json:"opcache,omitempty"` // ok, off, missing or denied
	Info    *Probe `json:"info,omitempty"`
}

// Probe is what the first request learns about the host.
type Probe struct {
	PHP              string `json:"php"`
	SAPI             string `json:"sapi"`
	DisableFunctions string `json:"disable_functions"`
	MaxExecutionTime int    `json:"max_execution_time"`
	OpenBasedir      string `json:"open_basedir"`
	Opcache          string `json:"opcache"` // on, off or missing
	Artisan          bool   `json:"artisan"`
	Laravel          bool   `json:"laravel"`
	Symlink          bool   `json:"symlink"`
	SetTimeLimit     bool   `json:"set_time_limit"`
	Root             string `json:"root"`
}

// OpenDone checks a result's signature and decodes it.
func OpenDone(key []byte, body, mac string, seq int64) (Done, error) {
	var d Done
	if !hmac.Equal([]byte(SignDone(key, body)), []byte(mac)) {
		return d, errors.New("the agent's answer has a bad signature")
	}
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		return d, err
	}
	if d.Seq != seq {
		return d, fmt.Errorf("the agent answered request %d, not %d", d.Seq, seq)
	}
	return d, nil
}

// Status is the agent's status file in .hoist/.
type Status struct {
	Seq   int64    `json:"seq"`
	State string   `json:"state"` // running or done
	Lines int      `json:"lines"` // output lines so far; Tail holds the last of them
	Tail  []string `json:"tail"`
	Body  string   `json:"body,omitempty"`
	MAC   string   `json:"mac,omitempty"`
}

// TailLines is how many lines the status file keeps.
const TailLines = 40
