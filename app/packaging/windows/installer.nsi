; The Windows installer of agent-mesh (app/scripts/package.sh runs makensis on it): for this user, no admin prompt, one
; file for x64 and arm64. `/S` installs without a window: it is how the app updates itself as it quits
; (crates/client/src/updates.rs, which tells an installed app by its uninstall.exe).
;
; It also takes over from the Electron app, whose updater runs it as `--updated /S` (docs/releases.md, "From the Electron
; app"), and from the previews named agent-mesh Next. The new files are unpacked beside the folder first and the old app
; goes only then, so a setup that is stopped leaves the old app or the new one. The daemon and the data of either app are
; never touched by that: only a real uninstall removes the daemon, and nothing removes the data.
;
; -DVERSION -DNUMBERS (four numbers) -DX64 -DARM64 (the folders to install: the program, its daemon, the licences) -DOUT

Unicode true
SetCompressor /SOLID lzma
AllowSkipFiles off ; an app with a file missing is never put in place of a whole one
RequestExecutionLevel user
Name "agent-mesh"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\Programs\agent-mesh"
InstallDirRegKey HKCU "Software\agent-mesh" "Folder"
VIProductVersion "${NUMBERS}"
VIAddVersionKey "ProductName" "agent-mesh"
VIAddVersionKey "FileDescription" "agent-mesh installer"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Apache-2.0"

!include MUI2.nsh
!include LogicLib.nsh
!include FileFunc.nsh
!include x64.nsh

!define KEY "Software\agent-mesh"
!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\agent-mesh"
!define LINKS "Software\Classes\agentmesh"
; The Electron app's keys (electron-builder made the name from its appId, dev.agentmesh.desktop) and its uninstaller.
!define OLD_KEY "Software\c1f06393-5cf4-5fbd-8725-88dcc02df6be"
!define OLD_UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\c1f06393-5cf4-5fbd-8725-88dcc02df6be"
!define OLD_UNINSTALLER "Uninstall agent-mesh.exe"
; The previews'.
!define NEXT_KEY "Software\agent-mesh-app"

Var OldFolder  ; where the Electron app is, or empty
Var NextFolder ; where a preview is, or empty
Var New        ; the new files, beside the folder they go to
Var Before     ; where this app was, or empty
Var Replaced   ; 1 once the old files are being deleted: a failure after that leaves no whole app to open

!define MUI_ICON "icon.ico"
!define MUI_UNICON "icon.ico"
!define MUI_FINISHPAGE_RUN "$INSTDIR\agent-mesh.exe"
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
; The last page says what stays: the daemon's state and the app's own data are never removed.
!define MUI_FINISHPAGE_TITLE "agent-mesh was removed"
!define MUI_FINISHPAGE_TEXT_LARGE
!define MUI_FINISHPAGE_TEXT "Your data is kept:$\r$\n$\r$\n$LOCALAPPDATA\agent-mesh$\r$\n(runs, logs, keys and the agents' worktrees)$\r$\n$\r$\n$APPDATA\agent-mesh-app$\r$\n(this app's settings and paired computers)$\r$\n$\r$\nTo remove it too, delete those folders. Work that is only in a worktree goes with them."
!insertmacro MUI_UNPAGE_FINISH
!insertmacro MUI_LANGUAGE "English"

; Waits up to 30 seconds for a program to end (an update starts as the app quits), then asks; a silent run gives up.
!macro WaitFor PROGRAM
  StrCpy $0 0
  ${DoWhile} ${FileExists} "${PROGRAM}"
    ClearErrors
    FileOpen $1 "${PROGRAM}" a ; refused while it runs
    ${IfNot} ${Errors}
      FileClose $1
      ${ExitDo}
    ${EndIf}
    ${If} $0 < 60
      IntOp $0 $0 + 1
      Sleep 500
    ${Else}
      MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "agent-mesh is running. Quit it, then try again." /SD IDCANCEL IDRETRY +2
      Abort "agent-mesh is running: nothing was changed."
    ${EndIf}
  ${Loop}
!macroend

; Puts one of the new files or folders in its place. A virus scanner may hold a new file for some seconds. The message is shown in
; a silent run too: there is no app until the setup is run again.
!macro Place NAME
  StrCpy $0 0
  ${Do}
    ClearErrors
    Rename "$New\${NAME}" "$INSTDIR\${NAME}"
    ${IfNot} ${Errors}
      ${ExitDo}
    ${EndIf}
    ${If} $0 >= 60
      MessageBox MB_ICONSTOP|MB_OK "agent-mesh is not installed yet: ${NAME} could not be put into $INSTDIR. Run this setup again."
      Abort "${NAME} could not be put into $INSTDIR."
    ${EndIf}
    IntOp $0 $0 + 1
    Sleep 500
  ${Loop}
!macroend

Function .onInit
  ; An Electron app installed for all users can't be replaced without an admin: two apps would stand side by side.
  SetRegView 64 ; this installer is a 32-bit program: it would be shown the 32-bit apps' keys
  ReadRegStr $0 HKLM "${OLD_UNINSTALL}" "UninstallString"
  SetRegView lastused
  ${If} $0 != ""
    MessageBox MB_ICONSTOP|MB_OK "An older agent-mesh is installed for all users of this computer. Uninstall it in Windows' settings, then run this setup again. Your hosts and data are kept." ; shown in a silent run too: the older app's updater would go on trying
    SetErrorLevel 2
    Quit
  ${EndIf}

  ReadRegStr $OldFolder HKCU "${OLD_KEY}" "InstallLocation"
  ${IfNot} ${FileExists} "$OldFolder\${OLD_UNINSTALLER}"
    StrCpy $OldFolder ""
  ${EndIf}
  ReadRegStr $NextFolder HKCU "${NEXT_KEY}" "Folder"
  ${IfNot} ${FileExists} "$NextFolder\uninstall.exe"
    StrCpy $NextFolder ""
  ${EndIf}
  ; The same place and program name: the user's shortcuts and pins go on working.
  ${If} $OldFolder != ""
    StrCpy $INSTDIR $OldFolder
  ${EndIf}
FunctionEnd

Section
  ; What the setup replaces and the uninstaller removes includes a folder named daemon, so a folder with files of the user's own is
  ; not used: the app goes into one of its name in there. Folder is noted before anything is put there, so it says which is ours.
  ReadRegStr $Before HKCU "${KEY}" "Folder"
  ${Do}
    ${If} $INSTDIR == $OldFolder
    ${OrIf} $INSTDIR == $Before
      ${ExitDo}
    ${EndIf}
    ${DirState} "$INSTDIR" $0
    ${If} $0 != 1 ; 1: there is something in it
      ${ExitDo}
    ${EndIf}
    StrCpy $INSTDIR "$INSTDIR\agent-mesh"
  ${Loop}

  !insertmacro WaitFor "$INSTDIR\agent-mesh.exe"
  ${If} $OldFolder != ""
    !insertmacro WaitFor "$OldFolder\agent-mesh.exe"
  ${EndIf}
  ${If} $NextFolder != ""
    !insertmacro WaitFor "$NextFolder\agent-mesh-app.exe"
  ${EndIf}

  StrCpy $New "$INSTDIR.agent-mesh-setup" ; emptied below, so a name nobody else gives a folder
  RMDir /r "$New" ; what a setup that was stopped left
  ClearErrors
  SetOutPath "$New"
  ${If} ${IsNativeARM64}
    File /r "${ARM64}/*"
  ${Else}
    File /r "${X64}/*"
  ${EndIf}
  WriteUninstaller "$New\uninstall.exe"
  ${If} ${Errors}
    SetOutPath "$TEMP"
    RMDir /r "$New"
    MessageBox MB_ICONSTOP|MB_OK "The new files could not be written to $New. Nothing was changed." /SD IDOK
    Abort "The new files could not be written to $New: nothing was changed."
  ${EndIf}
  SetOutPath "$TEMP" ; a folder that is some program's current one can't be moved

  InitPluginsDir
  WriteRegStr HKCU "${KEY}" "Folder" "$INSTDIR"
  StrCpy $4 $Before
  ${If} $OldFolder != ""
    ; Noted first, so a setup that is stopped from here on goes on where it was when it is run again: this folder, and a daemon
    ; that is this app's to update (the Electron app always set one up).
    StrCpy $4 $OldFolder
    WriteRegStr HKCU "${KEY}" "Daemon" "1"
    ; As its own installer does for an update: `--updated` keeps the daemon and the data.
    DetailPrint "Replacing the older agent-mesh (its data is kept)..."
    CopyFiles /SILENT "$OldFolder\${OLD_UNINSTALLER}" "$PLUGINSDIR\old-uninstaller.exe"
    ClearErrors
    ExecWait '"$PLUGINSDIR\old-uninstaller.exe" /S /KEEP_APP_DATA /currentuser --keep-shortcuts --updated _?=$OldFolder' $0
    ${If} ${Errors}
    ${OrIf} $0 != 0
    ${OrIf} ${FileExists} "$OldFolder\agent-mesh.exe"
      RMDir /r "$New"
      MessageBox MB_ICONSTOP|MB_OK "The older agent-mesh could not be replaced (exit $0). It is still installed; close it and run this setup again." /SD IDOK
      Abort "The older agent-mesh could not be replaced (exit $0)."
    ${EndIf}
  ${EndIf}

  StrCpy $Replaced "1"
  CreateDirectory "$INSTDIR"
  RMDir /r "$INSTDIR\daemon"
  Delete "$INSTDIR\agent-mesh.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\THIRD-PARTY.txt"
  Delete "$INSTDIR\uninstall.exe"
  !insertmacro Place "agent-mesh.exe"
  !insertmacro Place "daemon"
  !insertmacro Place "LICENSE.txt"
  !insertmacro Place "THIRD-PARTY.txt"
  !insertmacro Place "uninstall.exe"
  RMDir "$New"

  ; One that opens this folder stays, the Electron app's too: Windows ties the user's pins to it.
  ${IfNot} ${FileExists} "$SMPROGRAMS\agent-mesh.lnk"
  ${OrIf} $4 != $INSTDIR
    CreateShortcut "$SMPROGRAMS\agent-mesh.lnk" "$INSTDIR\agent-mesh.exe"
  ${EndIf}
  ${If} ${FileExists} "$DESKTOP\agent-mesh.lnk"
  ${AndIf} $4 != $INSTDIR
    CreateShortcut "$DESKTOP\agent-mesh.lnk" "$INSTDIR\agent-mesh.exe"
  ${EndIf}
  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "agent-mesh"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\agent-mesh.exe"
  WriteRegStr HKCU "${UNINSTALL}" "Publisher" "agent-mesh developers"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1

  ${If} $NextFolder != ""
    ; Its uninstaller removes the daemon it set up, so that is noted as this app's first.
    ReadRegStr $0 HKCU "${NEXT_KEY}" "Daemon"
    ${If} $0 == "1"
      WriteRegStr HKCU "${KEY}" "Daemon" "1"
      DeleteRegValue HKCU "${NEXT_KEY}" "Daemon"
    ${EndIf}
    DetailPrint "Removing the preview, agent-mesh Next (its data is kept)..."
    CopyFiles /SILENT "$NextFolder\uninstall.exe" "$PLUGINSDIR\next-uninstaller.exe"
    ExecWait '"$PLUGINSDIR\next-uninstaller.exe" /S _?=$NextFolder' $0
  ${EndIf}

  ; Pairing links.
  WriteRegStr HKCU "${LINKS}" "" "URL:agent-mesh pairing link"
  WriteRegStr HKCU "${LINKS}" "URL Protocol" ""
  WriteRegStr HKCU "${LINKS}\shell\open\command" "" '"$INSTDIR\agent-mesh.exe" "%1"'

  ; The daemon: `mesh service install` copies it to %LOCALAPPDATA%\agent-mesh\lib, registers the logon task, puts lib\bin
  ; on the user's PATH and starts it (daemon/README.md, "Windows"). Only one that this app or the one before it installed, or
  ; where there is none: never over a daemon the user installed.
  ReadRegStr $3 HKCU "${KEY}" "Daemon"
  ReadEnvStr $1 LOCALAPPDATA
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

  ; "Restart to update" in the app (and Electron's updater) asks for the new one to be opened.
  ${GetParameters} $0
  ClearErrors
  ${GetOptions} $0 "--force-run" $1
  ${IfNot} ${Errors}
    Exec '"$INSTDIR\agent-mesh.exe"'
  ${EndIf}
SectionEnd

; A silent install that fails before it touched the old files (a file held, an older app still running): "Restart to
; update" opens the app that is still there, so the person is not left without it. One that fails after deleting files
; opens nothing: there may be no whole app left (the message says to run the setup again). An ordinary quit stays closed.
Function .onInstFailed
  ${GetParameters} $0
  ClearErrors
  ${GetOptions} $0 "--force-run" $1
  ${IfNot} ${Errors}
  ${AndIf} $Replaced != "1"
  ${AndIf} ${FileExists} "$INSTDIR\agent-mesh.exe"
    Exec '"$INSTDIR\agent-mesh.exe"'
  ${EndIf}
FunctionEnd

Section Uninstall
  !insertmacro WaitFor "$INSTDIR\agent-mesh.exe"
  ReadRegStr $3 HKCU "${KEY}" "Daemon"
  ReadEnvStr $1 LOCALAPPDATA
  ${If} $3 == "1"
  ${AndIf} ${FileExists} "$1\agent-mesh\lib\bin\mesh.exe"
    ; Run a copy: the installed mesh.exe can't remove the folder it runs from.
    InitPluginsDir
    CopyFiles /SILENT "$1\agent-mesh\lib\bin\mesh.exe" "$PLUGINSDIR\mesh.exe"
    DetailPrint "Removing the agent-mesh daemon (its state is kept)..."
    nsExec::ExecToLog '"$PLUGINSDIR\mesh.exe" service uninstall'
    Pop $0
  ${EndIf}

  ReadRegStr $0 HKCU "${LINKS}\shell\open\command" ""
  ${If} $0 == '"$INSTDIR\agent-mesh.exe" "%1"'
    DeleteRegKey HKCU "${LINKS}"
  ${EndIf}
  DeleteRegKey HKCU "${UNINSTALL}"
  DeleteRegKey HKCU "${KEY}"
  Delete "$SMPROGRAMS\agent-mesh.lnk"
  Delete "$DESKTOP\agent-mesh.lnk" ; the Electron app made one
  ; Only what the installer put there: the user may have picked a folder with files of their own.
  RMDir /r "$INSTDIR\daemon"
  Delete "$INSTDIR\agent-mesh.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\THIRD-PARTY.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
SectionEnd
