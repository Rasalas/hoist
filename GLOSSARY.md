# hoist

Deploying changed files from a git working tree to a web server reachable only over FTP, FTPS or SFTP.

## Language

**Target**:
One named deploy destination: protocol, server, login and remote root.
_Avoid_: profile, server, site (sftp.json "profiles" become targets)

**LIVE target**:
A target that is not marked staging or dev; uploads to it need the host name confirmed.
_Avoid_: production, prod

**Remote root**:
The directory on the server that corresponds to the local root.
_Avoid_: remote path, webroot

**Local root**:
The folder in the project whose contents map onto the remote root.
_Avoid_: context

**Range**:
The git comparison a plan is built from: the merge-base of a ref and HEAD, up to HEAD.
_Avoid_: diff, since

**Plan**:
The uploads and delete candidates derived from a range or from explicit paths, after ignore rules.
_Avoid_: changeset

**Delete candidate**:
A remote file whose local counterpart was deleted or renamed away; removed only when deletes are armed.
_Avoid_: orphan

**Armed**:
The state in which delete candidates will actually be removed from the server.
