package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// vsEntry mirrors the fields hoist uses from the VS Code SFTP extensions
// (Natizyskunk/vscode-sftp, sftp-neo). Unknown fields are ignored.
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
	RemotePath     string          `json:"remotePath"`
	Secure         json.RawMessage `json:"secure"`
	SecureOptions  *struct {
		RejectUnauthorized *bool  `json:"rejectUnauthorized"`
		ServerName         string `json:"servername"`
	} `json:"secureOptions"`
	Ignore       []string `json:"ignore"`
	IgnoreFile   string   `json:"ignoreFile"`
	UploadOnSave bool     `json:"uploadOnSave"`
	UseTempFile  *bool    `json:"useTempFile"`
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
	buf, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	var e vsEntry
	if err := json.Unmarshal(buf, &e); err != nil {
		return nil, nil, err
	}
	var warns []string
	t := &Target{
		DisplayName: e.Name,
		Protocol:    strings.ToLower(e.Protocol),
		Host:        e.Host,
		Port:        e.Port,
		User:        e.Username,
		PrivateKey:  e.PrivateKeyPath,
		RemoteRoot:  e.RemotePath,
		LocalRoot:   e.Context,
		Ignore:      e.Ignore,
		IgnoreFile:  e.IgnoreFile,
		UseTempFile: e.UseTempFile,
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
	if e.SecureOptions != nil && e.SecureOptions.RejectUnauthorized != nil && !*e.SecureOptions.RejectUnauthorized {
		f := false
		t.TLSVerify = &f
	}
	if e.SecureOptions != nil && t.Protocol != SFTP {
		t.TLSServerName = e.SecureOptions.ServerName
	}
	if e.Password != nil && *e.Password != "" {
		if IsSecretRef(*e.Password) {
			t.Password = *e.Password
		} else {
			t.PlainPassword = *e.Password
			warns = append(warns, "plaintext password in sftp.json; move it to the system's credential store or Proton Pass (hoist init --from-vscode)")
		}
	}
	if len(e.Passphrase) > 0 {
		var b bool
		var s string
		switch {
		case json.Unmarshal(e.Passphrase, &b) == nil:
			t.AskPassphrase = b
		case json.Unmarshal(e.Passphrase, &s) == nil && s != "":
			if IsSecretRef(s) {
				t.Passphrase = s
			} else {
				t.PlainPassphrase = s
				warns = append(warns, "plaintext key passphrase in sftp.json")
			}
		}
	}
	if t.Name == "" {
		t.Name = slug(e.Name)
	}
	if err := t.Validate(); err != nil {
		return nil, nil, errors.New(strings.TrimPrefix(err.Error(), fmt.Sprintf("target %q: ", t.Name)))
	}
	return t, warns, nil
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
