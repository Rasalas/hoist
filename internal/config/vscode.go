package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// vsEntry is one sftp.json entry, or one profile merged over it. vsCheck
// sorts the fields hoist does not read (vsfields.go).
type vsEntry struct {
	Name           string          `json:"name"`
	Context        string          `json:"context"`
	Protocol       string          `json:"protocol"`
	Host           string          `json:"host"`
	Port           int             `json:"port"`
	Username       string          `json:"username"`
	Password       *string         `json:"password"`
	PrivateKeyPath string          `json:"privateKeyPath"`
	Passphrase     json.RawMessage `json:"passphrase"`
	Agent          string          `json:"agent"`
	Interactive    json.RawMessage `json:"interactiveAuth"`
	RemotePath     string          `json:"remotePath"`
	Secure         json.RawMessage `json:"secure"`
	SecureOptions  map[string]any  `json:"secureOptions"`
	Ignore         []string        `json:"ignore"`
	IgnoreFile     string          `json:"ignoreFile"`
	UseTempFile    *bool           `json:"useTempFile"`
	ConnectTimeout *float64        `json:"connectTimeout"` // milliseconds
	SSHConfigPath  string          `json:"sshConfigPath"`
	Hop            json.RawMessage `json:"hop"`
}

// ParseVSCode converts sftp.json content (object or array, optionally with
// profiles) into targets. It returns the default target name and warnings.
func ParseVSCode(data []byte) (targets []*Target, def string, warnings []string, err error) {
	clean := StripJSONC(data)
	var raw any
	if err := json.Unmarshal(clean, &raw); err != nil {
		return nil, "", nil, fmt.Errorf("invalid JSON: %w", err)
	}
	var entries []map[string]any
	switch v := raw.(type) {
	case map[string]any:
		entries = []map[string]any{v}
	case []any:
		for i, e := range v {
			m, ok := e.(map[string]any)
			if !ok {
				return nil, "", nil, fmt.Errorf("entry %d is not an object", i)
			}
			entries = append(entries, m)
		}
	default:
		return nil, "", nil, errors.New("expected an object or an array of objects")
	}

	used := map[string]bool{}
	unique := func(n string) string {
		base, out := n, n
		for i := 2; used[out]; i++ {
			out = fmt.Sprintf("%s-%d", base, i)
		}
		used[out] = true
		return out
	}

	for i, entry := range entries {
		entryName := slug(str(entry["name"]))
		if entryName == "" {
			if len(entries) == 1 {
				entryName = "default"
			} else {
				entryName = fmt.Sprintf("config-%d", i+1)
			}
		}
		profiles, _ := entry["profiles"].(map[string]any)
		defaultProfile := str(entry["defaultProfile"])
		if len(profiles) == 0 {
			t, w, err := vsTarget(entry)
			if err != nil {
				return nil, "", nil, fmt.Errorf("%s: %w", entryName, err)
			}
			t.Name = unique(entryName)
			targets = append(targets, t)
			warnings = append(warnings, prefix(t.Name, w)...)
			continue
		}
		names := make([]string, 0, len(profiles))
		for n := range profiles {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, pn := range names {
			pm, ok := profiles[pn].(map[string]any)
			if !ok {
				return nil, "", nil, fmt.Errorf("%s: profile %q is not an object", entryName, pn)
			}
			merged := map[string]any{}
			for k, v := range entry {
				if k != "profiles" && k != "defaultProfile" {
					merged[k] = v
				}
			}
			for k, v := range pm {
				merged[k] = v
			}
			t, w, err := vsTarget(merged)
			if err != nil {
				return nil, "", nil, fmt.Errorf("%s/%s: %w", entryName, pn, err)
			}
			name := slug(pn)
			if len(entries) > 1 {
				name = entryName + "-" + name
			}
			t.Name = unique(name)
			if pn == defaultProfile && def == "" {
				def = t.Name
			}
			targets = append(targets, t)
			warnings = append(warnings, prefix(t.Name, w)...)
		}
	}
	return targets, def, warnings, nil
}

func vsTarget(m map[string]any) (*Target, []string, error) {
	var e vsEntry
	if err := vsDecode(m, vsFields, &e); err != nil {
		return nil, nil, err
	}
	warns, replaced := vsCheck(m, vsFields, "")
	t := &Target{
		DisplayName:   e.Name,
		Protocol:      strings.ToLower(e.Protocol),
		Host:          e.Host,
		Port:          e.Port,
		User:          e.Username,
		RemoteRoot:    e.RemotePath,
		LocalRoot:     e.Context,
		Ignore:        e.Ignore,
		IgnoreFile:    e.IgnoreFile,
		UseTempFile:   e.UseTempFile,
		VSCodeIgnored: replaced,
	}
	if t.Protocol == "" {
		t.Protocol = SFTP // extension default
	}
	if t.Protocol == FTP && len(e.Secure) > 0 {
		var b bool
		var s string
		switch {
		case json.Unmarshal(e.Secure, &b) == nil:
			if b {
				t.Protocol = FTPS
			}
		case json.Unmarshal(e.Secure, &s) == nil:
			switch s {
			case "control":
				t.Protocol = FTPS
			case "implicit":
				t.Protocol = FTPSImplicit
			}
		}
	}
	if v, ok := e.SecureOptions["rejectUnauthorized"].(bool); ok && !v {
		f := false
		t.TLSVerify = &f
	}
	if t.Protocol != SFTP {
		t.TLSServerName, _ = e.SecureOptions["servername"].(string)
		var keys []string
		for k := range e.SecureOptions {
			if !tlsOptions[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			warns = append(warns, "secureOptions."+k+" is not honored: hoist uses Go's TLS settings and the system's certificates")
		}
	}
	if e.ConnectTimeout != nil {
		if ms := *e.ConnectTimeout; ms > 0 {
			t.ConnectTimeout = (time.Duration(ms) * time.Millisecond).String()
		} else {
			warns = append(warns, "connectTimeout must be more than 0 milliseconds; hoist uses its default")
		}
	}
	if t.Protocol == SFTP {
		t.PrivateKey, t.SSHConfig = e.PrivateKeyPath, e.SSHConfigPath
		t.Password, t.PlainPassword, warns = vsPassword(e.Password, "", warns)
		t.Passphrase, t.PlainPassphrase, t.AskPassphrase, warns = vsPassphrase(e.Passphrase, "", warns)
		t.Agent, warns = vsAgent(e.Agent, "", warns)
		t.InteractiveAuth, t.PlainAnswers, warns = vsInteractive(e.Interactive, "", warns)
		if len(e.Hop) > 0 && string(e.Hop) != "null" {
			var err error
			if warns, err = vsHops(t, e.Hop, warns); err != nil {
				return nil, nil, err
			}
		}
	} else {
		t.Password, t.PlainPassword, warns = vsPassword(e.Password, "", warns)
		if len(e.Hop) > 0 && string(e.Hop) != "null" {
			return nil, nil, errors.New("hop only works with protocol sftp")
		}
		for _, k := range sftpOnly {
			if _, ok := m[k]; ok {
				warns = append(warns, k+" only applies to protocol sftp; hoist ignores it here")
			}
		}
	}
	if t.Name == "" {
		t.Name = slug(e.Name)
	}
	if err := t.Validate(); err != nil {
		msg := strings.TrimPrefix(err.Error(), fmt.Sprintf("target %q: ", t.Name))
		if r, ok := m["remote"].(string); ok && t.Host == "" {
			msg += fmt.Sprintf(" (remote %q names a remotefs.remote entry in VS Code's settings, which hoist cannot read)", r)
		}
		return nil, nil, errors.New(msg)
	}
	return t, warns, nil
}

// vsDecode decodes the known fields of m only: encoding/json matches names
// regardless of case, the extension does not (a stray "remotepath" is no remotePath).
func vsDecode(m map[string]any, fields map[string]vsField, e *vsEntry) error {
	known := map[string]any{}
	for k, v := range m {
		if _, ok := fields[k]; ok {
			known[k] = v
		}
	}
	buf, err := json.Marshal(known)
	if err != nil {
		return err
	}
	return json.Unmarshal(buf, e)
}

// vsHops maps hop onto jump hosts. In sftp.json the top-level login is the
// first host and the last hop entry is the target, the reverse of ProxyJump.
func vsHops(t *Target, raw json.RawMessage, warns []string) ([]string, error) {
	var list []map[string]any
	var one map[string]any
	switch {
	case json.Unmarshal(raw, &one) == nil:
		if len(one) > 0 {
			list = []map[string]any{one}
		}
	case json.Unmarshal(raw, &list) == nil:
	default:
		return nil, errors.New("hop must be an object or an array of objects")
	}
	if len(list) == 0 {
		return warns, nil
	}
	first := &Jump{Host: t.Host, Port: t.Port, User: t.User, Password: t.Password, PlainPassword: t.PlainPassword,
		PrivateKey: t.PrivateKey, Passphrase: t.Passphrase, PlainPassphrase: t.PlainPassphrase, AskPassphrase: t.AskPassphrase,
		Agent: t.Agent, InteractiveAuth: t.InteractiveAuth, PlainAnswers: t.PlainAnswers}
	t.Jumps = []*Jump{first}
	for i, h := range list {
		where := fmt.Sprintf("hop %d: ", i+1)
		if h == nil {
			return nil, fmt.Errorf("hop %d is not an object", i+1)
		}
		if k, ok := h["privateKeyPath"].(string); ok && k != "" {
			return nil, fmt.Errorf("hop %d: privateKeyPath %q is a key file on the previous host, and hoist never reads keys from a server; "+
				"list the jump hosts as ProxyJump in ~/.ssh/config with keys on this computer, and remove hop", i+1, k)
		}
		w, _ := vsCheck(h, vsHopFields, where)
		warns = append(warns, w...)
		var e vsEntry
		if err := vsDecode(h, vsHopFields, &e); err != nil {
			return nil, fmt.Errorf("hop %d: %w", i+1, err)
		}
		j := &Jump{Host: e.Host, Port: e.Port, User: e.Username}
		if j.Host == "" {
			return nil, fmt.Errorf("hop %d: host is required", i+1)
		}
		j.Password, j.PlainPassword, warns = vsPassword(e.Password, where, warns)
		j.Passphrase, j.PlainPassphrase, j.AskPassphrase, warns = vsPassphrase(e.Passphrase, where, warns)
		j.Agent, warns = vsAgent(e.Agent, where, warns)
		j.InteractiveAuth, j.PlainAnswers, warns = vsInteractive(e.Interactive, where, warns)
		t.Jumps = append(t.Jumps, j)
	}
	last := t.Jumps[len(t.Jumps)-1]
	t.Jumps = t.Jumps[:len(t.Jumps)-1]
	t.Host, t.Port, t.User = last.Host, last.Port, last.User
	t.Password, t.PlainPassword = last.Password, last.PlainPassword
	t.PrivateKey, t.Passphrase, t.PlainPassphrase, t.AskPassphrase = "", last.Passphrase, last.PlainPassphrase, last.AskPassphrase
	t.Agent, t.InteractiveAuth, t.PlainAnswers = last.Agent, last.InteractiveAuth, last.PlainAnswers
	return warns, nil
}

func vsPassword(pw *string, where string, warns []string) (ref, plain string, _ []string) {
	if pw == nil || *pw == "" {
		return "", "", warns
	}
	if IsSecretRef(*pw) {
		return *pw, "", warns
	}
	return "", *pw, append(warns, where+"plaintext password in sftp.json; move it to the system's credential store or Proton Pass (hoist init --from-vscode)")
}

func vsPassphrase(raw json.RawMessage, where string, warns []string) (ref, plain string, ask bool, _ []string) {
	var b bool
	var s string
	switch {
	case len(raw) == 0:
	case json.Unmarshal(raw, &b) == nil:
		ask = b
	case json.Unmarshal(raw, &s) == nil && s != "":
		if IsSecretRef(s) {
			ref = s
		} else {
			plain = s
			warns = append(warns, where+"plaintext key passphrase in sftp.json")
		}
	}
	return ref, plain, ask, warns
}

func vsAgent(agent, where string, warns []string) (string, []string) {
	if strings.EqualFold(agent, "pageant") {
		return "", append(warns, where+"agent \"pageant\" is not honored: hoist does not talk to Pageant; it uses the OpenSSH agent (SSH_AUTH_SOCK or IdentityAgent)")
	}
	return agent, warns
}

// vsInteractive reads interactiveAuth: true, or predefined answers, which
// are secrets in plaintext.
func vsInteractive(raw json.RawMessage, where string, warns []string) (bool, []string, []string) {
	var b bool
	var answers []string
	switch {
	case len(raw) == 0:
	case json.Unmarshal(raw, &b) == nil:
		return b, nil, warns
	case json.Unmarshal(raw, &answers) == nil:
		if len(answers) > 0 {
			warns = append(warns, where+"interactiveAuth holds answers in plaintext in sftp.json; set it to true and hoist asks for them")
		}
		return true, answers, warns
	}
	return false, nil, warns
}

func prefix(name string, ws []string) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = name + ": " + w
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// StripJSONC removes // and /* */ comments and trailing commas, which the VS Code
// extensions accept in sftp.json.
func StripJSONC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	inStr := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			out = append(out, c)
			if c == '\\' && i+1 < len(in) {
				i++
				out = append(out, in[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
			out = append(out, c)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			if i < len(in) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			end := strings.Index(string(in[i+2:]), "*/")
			if end < 0 {
				i = len(in)
			} else {
				i += end + 3
			}
		case c == ']' || c == '}':
			// Drop a trailing comma before the closing bracket.
			j := len(out) - 1
			for j >= 0 && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j--
			}
			if j >= 0 && out[j] == ',' {
				out = append(out[:j], out[j+1:]...)
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
