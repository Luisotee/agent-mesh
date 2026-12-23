; The Windows installer of agent-mesh Next (app/scripts/package.sh runs makensis on it): for this user, no admin prompt, its
; own folder, settings and uninstall entry beside today's desktop app. `/S` installs without a window: it is how the app
; updates itself as it quits (crates/client/src/updates.rs, which tells an installed app by its uninstall.exe).
;
; -DVERSION -DNUMBERS (four numbers) -DSOURCE (the folder to install: the program, its daemon, the licences) -DOUT

Unicode true
SetCompressor /SOLID lzma
RequestExecutionLevel user
Name "agent-mesh Next"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\Programs\agent-mesh-app"
InstallDirRegKey HKCU "Software\agent-mesh-app" "Folder"
VIProductVersion "${NUMBERS}"
VIAddVersionKey "ProductName" "agent-mesh Next"
VIAddVersionKey "FileDescription" "agent-mesh Next installer"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Apache-2.0"

!include MUI2.nsh
!include LogicLib.nsh

!define KEY "Software\agent-mesh-app"
!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\agent-mesh-app"
!define LINKS "Software\Classes\agentmesh"
; Today's desktop app (electron-builder makes this key from its appId, dev.agentmesh.desktop).
!define OLD_APP "Software\Microsoft\Windows\CurrentVersion\Uninstall\c1f06393-5cf4-5fbd-8725-88dcc02df6be"

!define MUI_ICON "icon.ico"
!define MUI_UNICON "icon.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\agent-mesh-app.exe"
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

; Waits up to 30 seconds for the app to end (an update starts as it quits), then asks; a silent run gives up.
!macro WaitForApp
  StrCpy $0 0
  ${DoWhile} ${FileExists} "$INSTDIR\agent-mesh-app.exe"
    ClearErrors
    FileOpen $1 "$INSTDIR\agent-mesh-app.exe" a ; refused while it runs
    ${IfNot} ${Errors}
      FileClose $1
      ${ExitDo}
    ${EndIf}
    ${If} $0 < 60
      IntOp $0 $0 + 1
      Sleep 500
    ${Else}
      MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "agent-mesh Next is running. Quit it, then try again." /SD IDCANCEL IDRETRY +2
      Abort
    ${EndIf}
  ${Loop}
!macroend

; Sets $2 to 1 when today's desktop app is installed: the daemon is then its own to install, update and remove.
!macro FindOldApp
  StrCpy $2 0
  ReadRegStr $0 HKCU "${OLD_APP}" "UninstallString"
  ${If} $0 == ""
    SetRegView 64 ; this installer is a 32-bit program: it would be shown the 32-bit apps' keys
    ReadRegStr $0 HKLM "${OLD_APP}" "UninstallString"
    SetRegView lastused
  ${EndIf}
  ${If} $0 != ""
    StrCpy $2 1
  ${EndIf}
!macroend

Section
  !insertmacro WaitForApp
  RMDir /r "$INSTDIR\daemon"
  SetOutPath "$INSTDIR"
  File /r "${SOURCE}/*"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateShortcut "$SMPROGRAMS\agent-mesh Next.lnk" "$INSTDIR\agent-mesh-app.exe"
  WriteRegStr HKCU "${KEY}" "Folder" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "agent-mesh Next"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\agent-mesh-app.exe"
  WriteRegStr HKCU "${UNINSTALL}" "Publisher" "agent-mesh developers"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1

  ; Pairing links, unless another app opens them, for this user or for all.
  ReadRegStr $0 HKCU "${LINKS}\shell\open\command" ""
  ${If} $0 == ""
    ReadRegStr $0 HKLM "${LINKS}\shell\open\command" ""
  ${EndIf}
  ${If} $0 == ""
    WriteRegStr HKCU "${LINKS}" "" "URL:agent-mesh pairing link"
    WriteRegStr HKCU "${LINKS}" "URL Protocol" ""
    WriteRegStr HKCU "${LINKS}\shell\open\command" "" '"$INSTDIR\agent-mesh-app.exe" "%1"'
  ${EndIf}

  ; The daemon, as today's app sets it up (desktop/installer/windows.nsh), but only one that this app installed before, or
  ; where there is none: never over the daemon of today's app or of the user.
  !insertmacro FindOldApp
  ReadRegStr $3 HKCU "${KEY}" "Daemon"
  ReadEnvStr $1 LOCALAPPDATA
  ${If} $2 == 0
    ${If} $3 == "1"
    ${OrIfNot} ${FileExists} "$1\agent-mesh\lib\bin\mesh.exe"
      DetailPrint "Setting up the agent-mesh daemon..."
      nsExec::ExecToLog '"$INSTDIR\daemon\bin\mesh.exe" service install --from "$INSTDIR\daemon"'
      Pop $0
      ${If} $0 == 0
        WriteRegStr HKCU "${KEY}" "Daemon" "1"
      ${Else}
        DetailPrint "mesh service install failed ($0)"
        MessageBox MB_ICONEXCLAMATION|MB_OK "The agent-mesh daemon could not be set up (exit $0). The app opens anyway; run$\r$\n$\r$\n  $\"$INSTDIR\daemon\bin\mesh.exe$\" service install$\r$\n$\r$\nin a terminal to see why." /SD IDOK
      ${EndIf}
    ${EndIf}
  ${EndIf}
SectionEnd

Section Uninstall
  !insertmacro WaitForApp
  !insertmacro FindOldApp
  ReadRegStr $3 HKCU "${KEY}" "Daemon"
  ReadEnvStr $1 LOCALAPPDATA
  ${If} $2 == 0
  ${AndIf} $3 == "1"
  ${AndIf} ${FileExists} "$1\agent-mesh\lib\bin\mesh.exe"
    ; Run a copy: the installed mesh.exe can't remove the folder it runs from.
    InitPluginsDir
    CopyFiles /SILENT "$1\agent-mesh\lib\bin\mesh.exe" "$PLUGINSDIR\mesh.exe"
    DetailPrint "Removing the agent-mesh daemon (its state is kept)..."
    nsExec::ExecToLog '"$PLUGINSDIR\mesh.exe" service uninstall'
    Pop $0
  ${EndIf}

  ReadRegStr $0 HKCU "${LINKS}\shell\open\command" ""
  ${If} $0 == '"$INSTDIR\agent-mesh-app.exe" "%1"'
    DeleteRegKey HKCU "${LINKS}"
  ${EndIf}
  DeleteRegKey HKCU "${UNINSTALL}"
  DeleteRegKey HKCU "${KEY}"
  Delete "$SMPROGRAMS\agent-mesh Next.lnk"
  ; Only what the installer put there: the user may have picked a folder with files of their own.
  RMDir /r "$INSTDIR\daemon"
  Delete "$INSTDIR\agent-mesh-app.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\THIRD-PARTY.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
SectionEnd
