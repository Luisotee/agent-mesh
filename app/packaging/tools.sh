#!/usr/bin/env bash
# Fetches what app/scripts/package.sh builds with, once, into ~/.cache/agent-mesh-app-tools (AGENT_MESH_APP_TOOLS): no
# sudo, everything pinned by its checksum. One clang (llvm-mingw's) compiles for Linux and Windows, x86-64 and arm64; the Linux
# builds link against Debian 12's libraries, so they run on distros as old as that; Zig builds libghostty-vt;
# mksquashfs and the AppImage runtime make the AppImage, and makensis the Windows installer.
#
#   app/packaging/tools.sh      # prints the folder
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tools="${AGENT_MESH_APP_TOOLS:-$HOME/.cache/agent-mesh-app-tools}"
stamp="$(cat "$here/tools.sh" "$here/debian.lock" | sha256sum | cut -c1-16)"
if [ "$(cat "$tools/stamp" 2>/dev/null)" = "$stamp" ]; then
  touch "$tools/stamp" # in use: the daemon removes the folder when nothing in it changed for days
  echo "$tools"
  exit 0
fi

case "$(uname -m)" in
  x86_64) deb=amd64
    llvm=7f4e94c4c3a22644d55d161c15c3c0cb4aae2373a83af87e460bb8c0af7058be
    zig=02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239 ;;
  aarch64) deb=arm64
    llvm=8285046ceb5fb848bcdb8db2bdaef075725453b128ab339f8d4498140dd62eb5
    zig=958ed7d1e00d0ea76590d27666efbf7a932281b3d7ba0c6b01b0ff26498f667f ;;
  *) echo "tools.sh: unsupported machine $(uname -m)" >&2; exit 1 ;;
esac
llvm_release=20261215
zig_version=0.15.2
appimage_release=20251108
snapshot=https://snapshot.debian.org/archive/debian/20261215T000000Z

mkdir -p "$tools/dl"
rm -f "$tools/stamp"
fetch() { # fetch URL SHA256: prints the file's path
  local file="$tools/dl/$2"
  if [ ! -f "$file" ]; then
    curl -fsSL --retry 3 -o "$file.part" "$1"
    echo "$2  $file.part" | sha256sum -c --quiet - >&2 || { echo "tools.sh: checksum of $1 does not match" >&2; return 1; }
    mv "$file.part" "$file"
  fi
  echo "$file"
}
unpack() { # unpack ARCHIVE DIR: a .tar.xz with one top folder
  rm -rf "$2"
  mkdir -p "$2"
  tar -xJf "$1" -C "$2" --strip-components=1
}
debs() { # debs GROUP DIR: the packages of a group of debian.lock
  local sum path file link
  rm -rf "$2"
  mkdir -p "$2/usr/lib" "$2/usr/bin"
  ln -s usr/lib "$2/lib"
  export -f fetch
  export tools
  sed -n "s/^$1 //p" "$here/debian.lock" | xargs -P 6 -L 1 bash -c 'fetch "$0/$2" "$1" >/dev/null' "$snapshot"
  while read -r sum path; do
    file="$(fetch "$snapshot/$path" "$sum")"
    dpkg-deb --fsys-tarfile "$file" | tar -x -C "$2" --keep-directory-symlink --exclude='./usr/share/doc' --exclude='./usr/share/man'
  done < <(sed -n "s/^$1 //p" "$here/debian.lock")
  # Links to /lib/… would leave the folder.
  find "$2" -lname '/*' | while read -r link; do ln -sfnr "$2$(readlink "$link")" "$link"; done
}

echo "tools.sh: fetching the build tools into $tools" >&2
file="$(fetch "https://github.com/mstorsjo/llvm-mingw/releases/download/$llvm_release/llvm-mingw-$llvm_release-ucrt-ubuntu-22.04-$(uname -m).tar.xz" "$llvm")"
unpack "$file" "$tools/llvm"
file="$(fetch "https://ziglang.org/download/$zig_version/zig-$(uname -m)-linux-$zig_version.tar.xz" "$zig")"
unpack "$file" "$tools/zig"
debs sysroot-amd64 "$tools/sysroot-x86_64"
debs sysroot-arm64 "$tools/sysroot-aarch64"
debs "tools-$deb" "$tools/host"
runtime=https://github.com/AppImage/type2-runtime/releases/download/$appimage_release
file="$(fetch "$runtime/runtime-x86_64" 2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d)"
cp "$file" "$tools/appimage-runtime-x86_64"
file="$(fetch "$runtime/runtime-aarch64" 00cbdfcf917cc6c0ff6d3347d59e0ca1f7f45a6df1a428a0d6d8a78664d87444)"
cp "$file" "$tools/appimage-runtime-aarch64"

mkdir -p "$tools/bin"
for arch in x86_64 aarch64; do
  for lang in clang clang++; do
    cat > "$tools/bin/$arch-linux-$lang" <<SH
#!/bin/sh
exec "$tools/llvm/bin/$lang" --target=$arch-linux-gnu --sysroot="$tools/sysroot-$arch" -fuse-ld=lld \\
  --rtlib=libgcc --unwindlib=libgcc -stdlib=libstdc++ -Wno-unused-command-line-argument "\$@"
SH
  done
  # Rust's windows-gnu targets ask for GCC's runtime; clang's own two libraries do the same work under those names.
  gcc="$tools/gcc-names-$arch"
  mkdir -p "$gcc"
  cp "$tools/llvm/$arch-w64-mingw32/lib/libunwind.a" "$gcc/libgcc_eh.a"
  cp "$tools"/llvm/lib/clang/*/lib/windows/"libclang_rt.builtins-$arch.a" "$gcc/libgcc.a"
done
# The host's programs with their own libraries: this machine may have others, or none.
for program in mksquashfs makensis; do
  cat > "$tools/bin/$program" <<SH
#!/bin/sh
export NSISDIR="$tools/host/usr/share/nsis"
LD_LIBRARY_PATH="$tools/host/usr/lib/$(uname -m)-linux-gnu" exec "$tools/host/usr/bin/$program" "\$@"
SH
done
chmod +x "$tools"/bin/*
rm -rf "$tools/dl"
echo "$stamp" > "$tools/stamp"
echo "$tools"
