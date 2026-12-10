; The Windows installer's part in setting up the agent-mesh daemon (electron-builder's nsis.include).
;
; The app ships the daemon's release folder (bin, share, rules) as resources\daemon (extraResources, per arch). On
; install and on every update, `mesh service install` copies it into %LOCALAPPDATA%\agent-mesh\lib (the daemon runs from
; there, never from the app's folder, so an update never meets a running program), registers the logon task, puts
; lib\bin on the user's PATH and starts the daemon (daemon/README.md, "Windows"). Only a real uninstall, not the
; uninstall an update runs first, removes it again; the state dir is kept.

!macro customInstall
  DetailPrint "Setting up the agent-mesh daemon..."
  nsExec::ExecToLog '"$INSTDIR\resources\daemon\bin\mesh.exe" service install --from "$INSTDIR\resources\daemon"'
  Pop $0
  ${if} $0 != 0
    DetailPrint "mesh service install failed ($0)"
    MessageBox MB_ICONEXCLAMATION|MB_OK "The agent-mesh daemon could not be set up (exit $0). The app opens anyway; run$\r$\n$\r$\n  $\"$INSTDIR\resources\daemon\bin\mesh.exe$\" service install$\r$\n$\r$\nin a terminal to see why." /SD IDOK
  ${endIf}
!macroend

!macro customUnInstall
  ${ifNot} ${isUpdated}
    ; Run a copy: the installed mesh.exe can't remove the folder it runs from. The user's own %LOCALAPPDATA%, which
    ; `mesh service install` used: NSIS's $LOCALAPPDATA is ProgramData in an install for all users.
    ReadEnvStr $1 LOCALAPPDATA
    ${if} ${FileExists} "$1\agent-mesh\lib\bin\mesh.exe"
      InitPluginsDir
      CopyFiles /SILENT "$1\agent-mesh\lib\bin\mesh.exe" "$PLUGINSDIR\mesh.exe"
      DetailPrint "Removing the agent-mesh daemon (its state is kept)..."
      nsExec::ExecToLog '"$PLUGINSDIR\mesh.exe" service uninstall'
      Pop $0
    ${endIf}
  ${endIf}
!macroend
