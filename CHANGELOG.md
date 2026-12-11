# Changelog

All notable changes to hoist. Versions follow from the commit messages (Conventional Commits).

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


