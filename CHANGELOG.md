# Changelog

All notable changes to hoist. Versions follow from the commit messages (Conventional Commits).

## 0.4.0 (2026-12-12)

### Features

- the long demo also shows hoist clean --ignored
- review and plan card are one list, and open folders stay in place
- a menu to choose one row from
- **breaking:** hoist demo is a menu that runs the commands
- find unresolved conflict markers in a file
- a push stops at unresolved conflict markers
- hoist status names files hoist pull left unresolved
- hoist edit stops at unresolved conflict markers
- the demo offers the ways out of a conflict

### Fixes

- a resized screen leaves fewer copies in the scrollback
- the demo shell runs this hoist, also when an rc file puts another one first
- the demo offers to undo hoist clean --ignored
- hoist pull --theirs and --ours settle a conflict
- each way out of a conflict is a line to copy
- a push after hoist pull --ours says it replaces the server's change

### Refactoring

- folder trees that keep open folders, for the review

### Documentation

- the hoist demo menu (ADR 057, README, DESIGN, glossary)
- conflict markers stop a push (ADR 058)
- promo images with the new review

## 0.3.0 (2026-12-12)

### Features

- one definition of "the same apart from line endings"
- verify counts other line endings as a match, not a mismatch
- diffs and line counts ignore line endings and name them
- a server copy with other line endings is not drift
- pull and get see past line endings
- list the versions a path ever had in git
- find ignored copies on the server
- verify --extra lists ignored files from git still on the server
- clean --ignored removes ignored files from git on the server

### Fixes

- uploads over FTPS from Linux no longer end in a connection reset

### Documentation

- line endings (ADR 054) and files that stay in the repository
- ignored files still on the server (ADR 055)

## 0.2.0 (2026-12-11)

### Features

- per-target connect timeout, ssh config, agent, keyboard-interactive prompts and jump hosts
- **config:** sort every sftp.json field and honor hop, connectTimeout, sshConfigPath, agent and interactiveAuth
- hoist get downloads files and folders into the working tree
- meta names the PHP agent's script and its files in .hoist/ as leftovers
- the PHP agent script and its signed request protocol (ADR 052)
- tasks on FTP, FTPS and SFTP targets run through the PHP agent
- counted progress shows as occasional lines on stderr without a terminal
- verify says what it compares and checks contents over several connections
- **remote:** reads retry transient network errors with backoff
- network failures say what failed, the likely cause and that nothing changed
- offer to save tls_server_name when the certificate names another host

### Fixes

- server names that are no local path stay inside the backup folder and out of hoist get
- a push's plan card no longer labels after_switch tasks as after_rollback
- **deploy:** retries find the reconnecting client behind the app's connection
- verify's scope line fits a 100-column terminal
- network failures on Windows are recognized by their Winsock codes

### Documentation

- AGENTS.md holds the agent instructions; CLAUDE.md imports it
- ADR 051, README section for VS Code SFTP users, hoist get, jump hosts and glossary
- ADR 052 proposes a temporary PHP agent for tasks on FTP hosts
- ADR 052 accepted as built, tasks on FTP and SFTP hosts in the README
- ADR 053, README on verify scope and speed, network failures and tls_server_name

## 0.1.0 (2026-12-11)

### Features

- folder-backed simulated server for hoist demo
- hoist demo runs the real commands against a simulated server
- hoist demo's starting state is deployed by a colleague
- release runs show their own steps between the tasks
- a line below the review says which files p merged
- hoist version prints the version, commit and build date
- passwords on Windows and Linux go to the system's credential store
- hoist update installs the latest release and a daily notice mentions it
- install.sh and install.ps1 install a release without admin rights
- **demo:** hidden --clock repeats the sample history

### Fixes

- hoist demo keeps SSH_AUTH_SOCK in its shell
- a closed terminal or SIGTERM aborts every question like ctrl+c
- a project reached through a symlink plans its files
- hoist demo never shows the local account in its output
- questions reach the Windows console, and checkouts keep LF
- make screenshots keeps bash's job-control warnings off the screens
- project-relative paths use forward slashes on every OS
- hoist init creates .hoist only when it writes the config
- $VISUAL and $EDITOR follow Windows rules on Windows
- owner-only files and folders get an owner-only DACL on Windows
- releases built on Windows keep git's exec bit
- symlinks checked out as plain files are skipped, not uploaded
- local tasks find Git for Windows' sh and end their whole tree
- closing the Windows console ends hoist like a hangup
- a narrower terminal no longer leaves copies of the review's lines
- hoist update on Windows no longer suggests sudo and curl | sh
- a closed Windows console exits 129 even when a prompt noticed first
- **remote:** an FTP login ends on ctrl+c and on a server that never answers
- ctrl+c while connecting or planning aborts with 130
- **edit:** on Windows the editor starts in its temp folder, not the project
- **demo:** a demo folder Windows kept is removed by the next hoist demo
- a cancelled local task repeats SIGTERM until its tree has ended

### Documentation

- use Conventional Commits from now on
- hoist demo (ADR 048, README, glossary, CLAUDE.md)
- releases, installers and hoist update in CLAUDE.md, the glossary and ADR 049
- promo images (hero, website motives, social card, push GIF)
- README for first-time visitors; CONTRIBUTING and SECURITY
- summaries name SSH next to FTP, FTPS and SFTP
- CLAUDE.md names internal/private, proctree and ui/console
- ADRs record aborts while connecting, the editor's folder on Windows and demo leftovers


