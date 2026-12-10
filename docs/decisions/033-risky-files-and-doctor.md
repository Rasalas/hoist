# 033. Risky files and hoist doctor

**Status:** Accepted

## Context

Web servers serve whatever lands below the document root. A database dump, an `.env` file, a log, a key or a `phpinfo.php` that reaches the server by accident is readable by anyone who guesses its name, and hoist pushes whatever git or an explicit path names. hoist also keeps its own files in `.hoist/` on the server and protects them with an `.htaccess` that nginx and some hosts ignore.

## Decision

- `deploy.RiskyPatterns` is the one list of risky files, in gitignore syntax: `*.sql`, `*.sqlite`, `*.sqlite3`, `.env*`, `*.log`, `*.bak`, `*~`, `*.zip`, `*.tar`, `*.tar.*`, `*.tgz`, `*.gz`, `phpinfo.php`, `tests/`, `docker-compose*.yml`/`.yaml`, `Dockerfile`, `.DS_Store`, `*.pem`, `id_*`. A target's `risky` adds patterns, `allow_risky` takes files off. The mapper sets `Item.Risky` to the matching pattern.
- Include files are checked only against the target's own `risky` patterns. Dependency trees are full of `tests/` folders and archives; marking them would bury the real finds, and leaving parts of a package out would break it.
- Every audience shows risky files: a warning line under the row and a note under the plan; `--json` adds `risky` to the upload and `risky_left_out` to the result.
- On LIVE the gate leaves risky uploads out unless the request allows them (`Request.AllowRisky`). The review starts with them deselected. Only an explicit choice selects them: `r` toggles every risky file, space on a risky file's own row toggles that file. Selecting a folder leaves its risky files out, and a folder deselected and selected again drops them, so changing the selection of other files never opts in to a risky one. Without a terminal, `--allow-risky` allows them; `--plan` stores it, so `--apply` runs what was reviewed. Staging and dev only mark them.
- Risky files left out, by the gate or left deselected in the review, do not make a push partial: the deploy marker moves on. Otherwise every later push would plan them again and the marker would never advance; the file stays off the server until someone allows it.
- An optional target key `url` names the public address of the remote root. `hoist doctor` reads the server (the marker, the include manifest, and a walk for risky files, up to 50 of them) and fetches each one below `url`. It counts as exposed when the site answers 2xx with exactly the file's size (exit 3); 401, 403, 404, 410 and redirects are protected; anything else is unclear, which keeps front controllers that answer 200 for every path from raising false alarms. Requests go only to URLs below `url` and never follow redirects. HTTP goes through `Runtime.HTTP`, so tests use a local server.
- After a successful push with `url` set, hoist fetches `<url>/.hoist/deployed.json` once (5-second limit) and warns when the site serves it. Errors are ignored: the push already succeeded.

## Consequences

A dump or `.env` committed by mistake no longer reaches a LIVE server unless someone chooses it, and `hoist doctor` gives a quick answer to "can anyone read this?". The list will produce false positives (`.env.example`, a `tests/` route); `allow_risky` is the escape hatch. doctor and the push probe are the only network requests hoist makes besides the target's FTP or SFTP connection.
