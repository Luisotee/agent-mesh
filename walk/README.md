# A walk as a newcomer, on a machine that is thrown away

`walk/w start windows` (or `windows-arm`, `mac`) commits and pushes this branch as `try/windows-walk`; the push starts one GitHub-hosted machine, which opens a tunnel guarded by a random token. Its address and token come back encrypted with a key made for that start, so nothing usable is in the public log. The machine ends at `walk/w stop`, or by itself within the hour.

- `walk/w wait` goes on waiting when `start` was cut off.
- `walk/w clean`, then `walk/w installer <version>` (or `walk/w put <setup.exe here> '~/Downloads/x.exe'` and `walk/w installer x.exe`).
- `walk/w shot out.png`, `walk/w do '[["click",10,20],["type","hi"],["press","enter"],["hotkey","ctrl","a"],["scroll",-500],["sleep",1]]'`
- `walk/w run '<PowerShell, or bash on a Mac>' [seconds, 90 at most]`, `walk/w log`, `walk/w get <path there> <path here>`
- `walk/w pair` opens the link in the machine's clipboard on the phone, never printing it.
- `WALK_DIR=<dir>` keeps two machines apart.

Never put a secret, a login or an unencrypted pairing link in the machine's log or in an artifact.
