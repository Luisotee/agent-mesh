# Give disk space back to Windows (WSL)

Under WSL, Linux lives in one file on the Windows drive, `ext4.vhdx`. The file grows as Linux writes and does not shrink when files in Linux are deleted. So what agent-mesh cleans is free inside Linux at once, but free on `C:` only after you compact the file. agent-mesh never does that: it stops WSL, and every agent with it.

`mesh disk` shows how full `C:` is, and you get one notice when it passes `housekeeping.disk_alert_percent`.

1. Clean up first (`mesh disk`), let the agents finish and push what matters: a backup is wise before you work on the disk file.
2. Close the app, terminals, editors and Docker on Windows, so that nothing starts WSL again.
3. In PowerShell, find the file:

   ```powershell
   Get-ChildItem "$env:LOCALAPPDATA\wsl", "$env:LOCALAPPDATA\Packages" -Recurse -Filter ext4.vhdx -ErrorAction SilentlyContinue | Select-Object FullName, Length
   ```

4. In PowerShell as administrator, run `wsl --shutdown`, then `wsl --list --running`. It must say that no distribution is running.
5. Run `diskpart` and type, with your file's path:

   ```text
   select vdisk file="C:\Users\you\AppData\Local\wsl\{...}\ext4.vhdx"
   attach vdisk readonly
   compact vdisk
   detach vdisk
   exit
   ```

   If `attach vdisk` says the file is in use, WSL started again: go back to step 4. Don't interrupt `compact vdisk`, and always end with `detach vdisk`.
6. Open your distribution again and check the daemon: `systemctl --user is-active agent-mesh`.

Microsoft documents these `diskpart` commands, but not for WSL's file, and advises against changing WSL's files with Windows tools: hence the backup. `wsl --manage <distribution> --set-sparse true` would make the file shrink by itself, but WSL turned it off because it could corrupt data (WSL issue 13075); leave it off.

Old WSL sessions can also leave `%TEMP%\<GUID>\swap.vhdx` files behind, several GB each. One that belongs to the running session is in use, and Windows refuses to delete it.
