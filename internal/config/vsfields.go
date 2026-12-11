package config

import (
	"fmt"
	"sort"
	"strings"
)

// The fields of .vscode/sftp.json that the VS Code SFTP extension
// (Natizyskunk/vscode-sftp) documents, and what hoist does with each (ADR 051).
const (
	vsHonored   = iota
	vsReplaced  // a workflow hoist replaces: no warning, listed by init and doctor
	vsUnhonored // changes how hoist connects or what reaches the server: warned about
)

type vsField struct {
	kind int
	note string // why hoist ignores it, or what not honoring it means
}

var vsFields = map[string]vsField{
	"name": {}, "context": {}, "protocol": {}, "host": {}, "port": {}, "username": {}, "password": {},
	"remotePath": {}, "privateKeyPath": {}, "passphrase": {}, "secure": {}, "secureOptions": {},
	"ignore": {}, "ignoreFile": {}, "useTempFile": {}, "profiles": {}, "defaultProfile": {},
	"connectTimeout": {}, "sshConfigPath": {}, "agent": {}, "interactiveAuth": {}, "hop": {},

	"uploadOnSave":            {vsReplaced, "hoist uploads when you run hoist push, never on save"},
	"watcher":                 {vsReplaced, "hoist push uploads what git changed, not what a file watcher saw"},
	"downloadOnOpen":          {vsReplaced, "hoist get and hoist pull bring server files over when you ask"},
	"syncOption":              {vsReplaced, "hoist push plans from git and asks before deletes"},
	"remoteExplorer":          {vsReplaced, "hoist browse and hoist ls show the server"},
	"openSsh":                 {vsReplaced, "hoist's two-phase upload already renames files into place atomically where the server can"},
	"sshCustomParams":         {vsReplaced, "only for the extension's Open SSH in Terminal"},
	"concurrency":             {vsReplaced, "a push uploads over one connection in a fixed order; hoist backup --jobs sets parallel connections"},
	"limitOpenFilesOnRemote":  {vsReplaced, "hoist keeps one remote file open at a time per connection"},
	"remoteTimeOffsetInHours": {vsReplaced, "hoist compares sizes and content, never modification times"},
	"passive":                 {vsReplaced, "hoist, like the extension, always opens passive data connections"},

	"filePerm":   {vsUnhonored, "hoist does not change permissions: new files get the server's default mode, replaced files keep theirs on SFTP"},
	"dirPerm":    {vsUnhonored, "hoist does not change permissions: new folders get the server's default mode"},
	"algorithms": {vsUnhonored, "hoist offers Go's SSH defaults; a server that only speaks the listed (older) algorithms refuses the login"},
	"remote":     {vsUnhonored, "hoist cannot read VS Code's remotefs.remote user setting; put host and login into sftp.json"},
}

// hop entries are logins of their own (host and sftp fields of the schema).
var vsHopFields = map[string]vsField{
	"host": {}, "port": {}, "username": {}, "password": {}, "passphrase": {}, "agent": {}, "interactiveAuth": {},
	"privateKeyPath":  {}, // refused: a path on the previous host
	"remotePath":      {vsUnhonored, "the top-level remotePath names the folder on the target"},
	"connectTimeout":  {vsUnhonored, "the top-level connectTimeout applies to every login"},
	"sshConfigPath":   {vsUnhonored, "the top-level sshConfigPath applies to every login"},
	"algorithms":      vsFields["algorithms"],
	"concurrency":     vsFields["concurrency"],
	"sshCustomParams": vsFields["sshCustomParams"],
}

// tlsOptions are the secureOptions keys hoist honors; Node's tls.connect takes many more.
var tlsOptions = map[string]bool{"rejectUnauthorized": true, "servername": true}

// sftpOnly are fields the extension reads only on protocol sftp.
var sftpOnly = []string{"privateKeyPath", "passphrase", "agent", "interactiveAuth", "sshConfigPath"}

// vsCheck sorts the keys of one entry: warnings for fields hoist does not
// honor or does not know, and the fields of workflows hoist replaces.
func vsCheck(m map[string]any, fields map[string]vsField, where string) (warns, replaced []string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, ok := fields[k]
		switch {
		case k == "$schema":
		case !ok:
			w := fmt.Sprintf("%sunknown field %q, which the VS Code SFTP extension does not document either; hoist ignores it", where, k)
			for known := range fields {
				if strings.EqualFold(known, k) {
					w = fmt.Sprintf("%sunknown field %q (did you mean %q?); hoist ignores it", where, k, known)
				}
			}
			warns = append(warns, w)
		case f.kind == vsReplaced:
			replaced = append(replaced, k)
		case f.kind == vsUnhonored:
			warns = append(warns, fmt.Sprintf("%s%s is not honored: %s", where, k, f.note))
		}
	}
	return warns, replaced
}

// VSCodeReplaced explains a field hoist ignores because it replaces that workflow.
func VSCodeReplaced(field string) string {
	if f, ok := vsFields[field]; ok && f.kind == vsReplaced {
		return f.note
	}
	return ""
}
