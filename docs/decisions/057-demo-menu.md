# 057. hoist demo is a menu that runs commands

**Status:** Accepted. Amends ADR 048: how a person starts a demo, the projects it sets up and what the demo's website answers. The simulated server, the session and its guards stay as ADR 048 describes them.

## Context

`hoist demo` printed a list of scenario names. To see anything a person had to pick a name, start a shell with it, and know which command to type there. People who try a tool for the first time know neither the names nor the commands. They know what they want: push something, undo it, see what happens when a colleague changed the server.

`hoist demo push` also looked like "run push in a demo" and meant "open a shell in the project named push".

## Decision

**A menu.** On a terminal, `hoist demo` lists what there is to try in plain words, grouped by what a person wants to do, with the command next to each row. `enter` runs the command at once in a fresh sample project: hoist prints the command line and the command's own screens follow. When the command has ended, also with an error or cancelled, a short menu offers what makes sense next in the same project. The server and the project keep their state. The last rows open a shell there, go back to the list, or leave. A command that ended with an error gets one line with its exit status before that menu.

**The rule for words.** The words after `demo` are always a hoist command, or `shell`. `hoist demo push` runs `hoist push` in the project where it has something to show. A sample project is named only with `--scenario NAME`, which goes with a command, with `shell`, or alone (a menu of that project's steps). demo's own flags come before the command, what follows the command belongs to it. A scenario's name used as a word is an error that prints the right form. Commands with nothing to show in a demo (`update`, `version`, `demo`) say so. Words and flags are checked before a project is set up.

**Child processes.** The menu runs each command as a child process of the same binary, on the same terminal, with `HOIST_DEMO` set and the project as its working directory. The guards of ADR 048, the signals and the exit status are then the real ones, and a command that crashes does not take the cleanup with it. Running the use cases in process would have saved a few milliseconds and needed a second way to build a demo runtime.

**Keys.** `esc` in the list leaves, `esc` in the menu after a command goes back to the list. `ctrl+c` in either menu leaves with 130. While a command runs, `ctrl+c` belongs to the command and the menu follows. A hangup ends the command and the demo. Every way out removes the temp folder, apart from `--keep`.

**Without a terminal** nothing asks: `hoist demo` prints the list, `hoist demo <command>` runs the command, ends with its exit status and removes the project.

**Inside a demo shell** `hoist demo` lists what to try in this project. Starting another demo there is refused as before.

**What to offer next** (`internal/demo/menu.go`) follows from the commands already run in the project, not from reading the server: after a push the undo, after an undo the same command again, after a pull the push. The one look at the project is for conflict markers: while a file has some, the menu offers only the ways out (ADR 058). At most five commands, so the menu stays short enough to read.

**The website.** The simulated HTTP answers 403 for dotfiles, 200 with the content for files below the web folder that are not PHP, and 404 otherwise. `hoist doctor` needs a file that is really reachable to have something to find.

**The menu screen** (`tui.RunMenu`) reuses the list of the review for cursor and scrolling. It gives up its blank lines before it scrolls, and where both columns do not fit, the command moves to the line below the list.

## Consequences

Nobody needs to know a scenario name to try hoist. The old form `hoist demo <scenario>` is gone: names such as `drift` print the new form, and `push`, `rollback`, `browse` and `init` now run the command, with a shell only on request. Recordings and scripts use `hoist demo --scenario NAME --norc shell`.

A new command needs a step in `demo.Scenarios`, or an entry among the commands a demo does not run; a test fails otherwise. Another test runs every row of the menu and follows the offers, so a project whose command has nothing to show does not stay unnoticed.
