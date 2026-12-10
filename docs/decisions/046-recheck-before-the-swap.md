# 046. Re-check the server right before the swap

**Status:** Accepted

## Context

The drift check of ADR 012 runs while the plan is made. An interactive review can stay open for minutes, and a build on a release target takes as long as it takes. A colleague who saves a file on the server in that window (FileZilla, an editor's SFTP sync) loses it to the swap without notice, and the backup holds the older content. Owner decision, 2026-12-10.

## Decision

- **Filephase.** The inspection lists every folder of the run before it reads the files, and remembers when. After phase 1 has staged every upload under a temp name, the engine lists each folder of the run once more and compares every file the run overwrites or deletes, and every path it creates, with the inspection:
  - a path that appeared, disappeared or changed size has changed;
  - a file listed with the same size and time is unchanged when that time lies before the inspection's minute; listings may have minute precision, so a later write within the same minute would show the same time;
  - everything else (newer times, servers that list no time) is downloaded and compared with the hash the inspection took.
  Listings may be in the server's time zone (FTP `LIST`), so the local time of the inspection is translated with the offset between the time each temp file was uploaded and the time the listing shows for it; the smallest offset wins and a minute of margin is subtracted. Without a temp file (`use_temp_file = false`, a run with only deletes) every file of equal size is downloaded.
- **Releases.** Right after the new release folder is complete, `current` is read again and the checksums of the live release run again (`sha256sum -c`). `current` pointing elsewhere, a file that fails its checksum now and did not at the inspection, or a hot edit whose content changed again, is a change.
- The check runs before the `before_switch` tasks of both strategies, so a stop never follows a task that changed the database. A release rollback reads `current` again before switching.
- On any change the run stops before phase 2 or the switch: temp files and new folders, or the new release folder and its records, are removed, nothing went live (state `unchanged`, stage `recheck`), and the command exits 3 with the changed paths and the hint to run it again or `hoist pull`. `--json` reports `result: "drift"` with the paths in `drift`. Include files, overlay paths and `--apply` runs are items of the same run and follow the same rule; a listing that fails stops the run with exit 1.
- The progress shows the step as "Checking the server for changes".

## Consequences

A change made during the review is noticed instead of overwritten. The cost is one listing per folder of the run plus downloads of files written within a few minutes of the inspection. Measured against the Docker pure-ftpd (`TestLiveRecheckCost`, `HOIST_RECHECK_COST=1`): 300 files in 10 folders written three minutes before the run cost 10 listings and no downloads, 15 ms of a 510 ms run; the same files written in the inspection's minute are all downloaded again, 0.3 to 0.7 s, about a third of the run. A change that keeps the size and is written with a back-dated time (an FTP client that preserves the local time) is not noticed when the old time was also more than a minute before the inspection. The window between the check and the last rename remains; it is as short as the swap itself.
