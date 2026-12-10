# Security policy

hoist handles server credentials and writes to production web servers, so security reports are welcome and taken seriously.

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub: open the [Security tab](https://github.com/Rasalas/hoist/security) of this repository and choose **Report a vulnerability** ([direct link](https://github.com/Rasalas/hoist/security/advisories/new)). Do not open a public issue or pull request for a vulnerability.

Include what you can of:

- the hoist version (`hoist version`) and your operating system;
- the protocol and target settings involved (with host names, users and passwords removed);
- the steps to reproduce, and what an attacker gains.

Replies come in the advisory thread. Once a fix is released, the advisory is published with credit to you, unless you prefer otherwise.

## Supported versions

Fixes go into the latest release; `hoist update` installs it.

## Scope

Examples of what counts: a password, passphrase or secret reaching disk outside the system credential store, logs, output or the command line; host key checks that can be bypassed; a run that changes the server without passing the confirmation; paths that escape the remote root or the local project; the update or install scripts accepting a tampered download.
