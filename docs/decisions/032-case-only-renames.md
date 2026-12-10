# 032. Case-only renames remove the old name in the same run

**Status:** Accepted

## Context

macOS and Windows disks ignore letter case; most web servers do not. Renaming `Foo.php` to `foo.php` uploads `foo.php`, but the old `Foo.php` stays on the server until deletes are armed, and code that still loads one of them by its old name keeps working on the server while it fails elsewhere, or the reverse. Treating the old name as an ordinary delete candidate left it behind on every push without `--delete`. On a server that ignores case as well, deleting the old name after uploading the new one would delete the new file.

## Decision

- A delete whose remote path differs from an upload's only in case is a case pair (`Item.CaseOf` names the upload). git's rename detection finds them in ranges (also an add plus a delete that git did not pair). For explicit paths, `--all` and ranges alike, the inspection looks at the listings it already takes: a server file in the same folder whose name differs from an upload's only in case, and which the local tree does not have under that exact name and does not exclude, becomes a paired delete (`Spec.CaseTwin`, push only). It is inspected and backed up like any other file; git's base is used for drift only when it knows that name.
- Case pairs run with their upload whether deletes are armed or not, and never without it: the gate adds them to an unarmed selection and drops any whose upload is not selected. The review shows them selected, under the deletes, with `(old case of …)`; a person can still deselect them. `--json` marks them with `case_of`.
- Before removing the old name, the engine lists both paths' folders and deletes only when both names are listed exactly. A server that folds case shows one name, so hoist keeps the file and adds a warning.
- A server file that differs from an upload only in case and is not paired (it exists locally too, is excluded, or the upload is already identical), and two uploads that differ only in case, give a warning on the plan and in `warnings`/`case_clashes`.

## Consequences

Case-only renames land as one change, are undone by `hoist rollback` like any delete, and cannot remove the file on a case-insensitive server. Folder-only case changes are paired through git's per-file renames; the inspection finds twins only among files in the same folder. A server that matches names case-insensitively but lists both spellings would defeat the check; no tested server does.
