# A walk as a newcomer, on a machine that is thrown away

`walk/w start windows` (or `windows-arm`, `mac`) commits and pushes this branch as `try/windows-walk`; the push starts one GitHub-hosted machine, which opens a tunnel guarded by a random token. Its address and token come back encrypted with a key made for that start, so nothing usable is in the public log. The machine ends at `walk/w stop`, or by itself within the hour.

- `walk/w run '<PowerShell, or bash on a Mac>' [seconds]`
- `walk/w do '[["click",10,20],["type","hi"],["press","enter"],["hotkey","ctrl","a"],["scroll",-500],["sleep",1]]'`
- `walk/w shot out.png`, `walk/w get <path there> <path here>`
- `WALK_DIR=<dir>` keeps two machines apart.

`walk/clean-windows.ps1` takes away what a newcomer's PC does not have (Git, Node, the GitHub CLI): `walk/w run "$(cat walk/clean-windows.ps1)"`. Never put a secret, a login or an unencrypted pairing link on the machine's log or in an artifact.
