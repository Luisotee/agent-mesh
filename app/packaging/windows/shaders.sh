#!/usr/bin/env bash
# Compiles GPUI's shaders for Windows into app/packaging/windows/shaders, which `package.sh` hands to its build
# (GPUI_SHADERS_DIR). Microsoft's compiler runs only on Windows, so this runs in WSL, with the d3dcompiler_47.dll that every
# Windows has. The result is committed: run it again when package.sh says that GPUI's shaders changed.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$here/../gpui-shaders.sh"
hlsl="$(gpui_shaders "$here/../..")"
powershell="$(command -v powershell.exe || echo /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe)"
[ -x "$powershell" ] || { echo "shaders.sh: this needs WSL" >&2; exit 1; }
temp="$("$powershell" -NoProfile -NonInteractive -Command '[IO.Path]::GetTempPath()' | tr -d '\r')"
work="$(mktemp -d "$(wslpath -u "$temp")/agent-mesh-shaders.XXXXXX")"
trap 'rm -rf "$work"' EXIT
cp "$hlsl" "$work/shaders.hlsl"
cat > "$work/compile.ps1" <<'PS'
$ErrorActionPreference = 'Stop'
Add-Type @'
using System; using System.IO; using System.Runtime.InteropServices;
[ComImport, Guid("8BA5FB08-5195-40e2-AC58-0D989C3A0102"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
public interface IBlob { [PreserveSig] IntPtr GetBufferPointer(); [PreserveSig] IntPtr GetBufferSize(); }
public static class Compiler {
  [DllImport("d3dcompiler_47.dll")]
  static extern int D3DCompile(byte[] source, IntPtr size, [MarshalAs(UnmanagedType.LPStr)] string name, IntPtr defines, IntPtr include,
    [MarshalAs(UnmanagedType.LPStr)] string entry, [MarshalAs(UnmanagedType.LPStr)] string target, uint flags, uint effect, out IBlob code, out IBlob errors);
  static byte[] Bytes(IBlob b) { var a = new byte[(int)b.GetBufferSize()]; Marshal.Copy(b.GetBufferPointer(), a, 0, a.Length); return a; }
  public static void Run(string dir, string entry, string target, string file) {
    var source = File.ReadAllBytes(Path.Combine(dir, "shaders.hlsl"));
    IBlob code, errors;
    // D3DCOMPILE_OPTIMIZATION_LEVEL3: what GPUI's own build asks fxc for (/O3).
    int r = D3DCompile(source, (IntPtr)source.Length, "shaders.hlsl", IntPtr.Zero, IntPtr.Zero, entry, target, 1u << 15, 0, out code, out errors);
    if (r != 0) throw new Exception(entry + ": " + (errors == null ? r.ToString("x") : System.Text.Encoding.ASCII.GetString(Bytes(errors))));
    File.WriteAllBytes(Path.Combine(dir, file), Bytes(code));
  }
}
'@
$dir = Split-Path -Parent $MyInvocation.MyCommand.Path
foreach ($m in 'quad', 'opaque_quad', 'shadow', 'path_tile', 'underline', 'monochrome_sprite', 'subpixel_sprite', 'polychrome_sprite') {
  [Compiler]::Run($dir, "${m}_vertex", 'vs_4_1', "${m}_vs.cso")
  [Compiler]::Run($dir, "${m}_fragment", 'ps_4_1', "${m}_ps.cso")
}
PS
"$powershell" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "$(wslpath -w "$work/compile.ps1")"
rm -rf "$here/shaders"
mkdir "$here/shaders"
install -m 644 "$work"/*.cso "$here/shaders/"
sha256sum < "$hlsl" | cut -d' ' -f1 > "$here/shaders/source.sha256"
echo "$(ls "$here/shaders"/*.cso | wc -l) shaders compiled"
