#!/usr/bin/env bash
# What a fresh Ubuntu CI runner lacks to check the app: the headers GPUI's dependencies build against, and the
# toolchain. The same packages as the developers' image (the `agent-mesh-gpui` Dockerfile), without its test tools.
set -euo pipefail
sudo apt-get update
sudo apt-get install -y --no-install-recommends build-essential clang mold cmake pkg-config \
  libfontconfig-dev libwayland-dev libxkbcommon-x11-dev libxkbcommon-dev libx11-xcb-dev libxcb1-dev libssl-dev \
  libzstd-dev libvulkan-dev libasound2-dev libxcb-shape0-dev libxcb-xfixes0-dev libxcb-render0-dev \
  libxcb-randr0-dev libxcb-xkb-dev libxcb-cursor-dev
rustup toolchain install stable --profile minimal --component rustfmt --component clippy
rustup default stable
