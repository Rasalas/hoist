# 046. Re-check the server right before the swap

**Status:** Accepted

## Context

The drift check of ADR 012 runs while the plan is made. An interactive review can stay open for minutes, and a build on a release target takes as long as it takes. A colleague who saves a file on the server in that window (FileZilla, an editor's SFTP sync) loses it to the swap without notice, and the backup holds the older content. Owner decision, 2026-12-10.

## Decision

- **Filephase.** The inspection lists every folder of the run before it reads the files, and remembers when. After phase 1 has staged every upload under a temp name, the engine lists each folder of the run once more and compares every file the run overwrites or deletes, and every path it creates, with the inspection:
  - a path that appeared, disappeared or changed size has changed;
  - a file listed with the same size and time is unchanged when that time lies before the inspection's minute; listings may have minute precision, so a later write within the same minute would show the same time;
  - a file the listing cannot settle is asked for its exact time where the FTP server has one (`MLST` where FEAT lists it, `MDTM` otherwise, also on servers without FEAT): written at least a second before the inspection listed its folder, it is unchanged (owner decision, 2026-12-10);
  - everything else (newer times, servers that report no time) is downloaded and compared with the hash the inspection took.
  Listings may be in the server's time zone (FTP `LIST`), so the local time of the inspection is translated with the offset between the time each temp file was uploaded and the time the listing shows for it; the smallest offset wins and a minute of margin is subtracted. Exact times get their own offset, from the exact times of up to three temp files. A server that refuses `MDTM` is not asked again on that connection. Without a temp file (`use_temp_file = false`, a run with only deletes) every file of equal size is downloaded.
- **Releases.** Right after the new release folder is complete, `current` is read again and the checksums of the live release run again (`sha256sum -c`). `current` pointing elsewhere, a file that fails its checksum now and did not at the inspection, or a hot edit whose content changed again, is a change.
- The check runs before the `before_switch` tasks of both strategies, so a stop never follows a task that changed the database. A release rollback reads `current` again before switching.
- On any change the run stops before phase 2 or the switch: temp files and new folders, or the new release folder and its records, are removed, nothing went live (state `unchanged`, stage `recheck`), and the command exits 3 with the changed paths and the hint to run it again or `hoist pull`. `--json` reports `result: "drift"` with the paths in `drift`. Include files, overlay paths and `--apply` runs are items of the same run and follow the same rule; a listing that fails stops the run with exit 1.
- The progress shows the step as "Checking the server for changes".

## Consequences

A change made during the review is noticed instead of overwritten. The cost is one listing per folder of the run, one `MLST` or `MDTM` per file written within a few minutes of the inspection, and downloads of files written within about two seconds of it or on servers without exact times. Measured against the Docker pure-ftpd (`TestLiveRecheckCost`, `HOIST_RECHECK_COST=1`): 300 files in 10 folders written three minutes before the run cost 10 listings and no downloads, 15 ms of a 510 ms run. The same files written five seconds before the run were all downloaded again before `MDTM` was asked: 284–313 ms of a 784–870 ms run (34–39 %, three runs). With `MDTM` they cost 300 `MDTM` and no downloads: 67–86 ms of a 586–633 ms run (11–14 %). Files written in the second or two before the run are still downloaded (299–385 ms). A change that keeps the size and is written with a back-dated time (an FTP client that preserves the local time) is not noticed when the old time was also more than a minute before the inspection. The window between the check and the last rename remains; it is as short as the swap itself.
