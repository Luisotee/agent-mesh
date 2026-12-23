# shellcheck shell=bash
# Sourced: prints the path of the HLSL file of the GPUI version that app/Cargo.lock names.
gpui_shaders() { # gpui_shaders APP_DIR
  local version file
  version="$(sed -n '/^name = "gpui_renderer_d3d11"$/{n;s/version = "\(.*\)"/\1/p}' "$1/Cargo.lock")"
  "${CARGO:-$HOME/.cargo/bin/cargo}" fetch -q --locked --manifest-path "$1/Cargo.toml" >&2
  for file in "$HOME"/.cargo/registry/src/*/gpui_renderer_d3d11-"$version"/src/shaders.hlsl; do
    [ -f "$file" ] && { echo "$file"; return; }
  done
  echo "GPUI's Windows renderer $version is not in cargo's registry" >&2
  return 1
}
