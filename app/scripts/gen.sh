#!/usr/bin/env bash
# Regenerates crates/client/src/gen from ../proto (prost messages and the typed calls a device may make).
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
"$here/cargo.sh" run -q --locked -p agent-mesh-codegen -- ../proto crates/client/src/gen
