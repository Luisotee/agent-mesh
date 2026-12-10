import type { MenuItemConstructorOptions } from 'electron'

/**
 * The application menu on macOS, where the menu bar is the app's and Electron fills an unset one with its default,
 * whose Close Window takes Cmd+W and Settings Cmd+, before the page sees them: the renderer's own close-tab (Cmd+W) and
 * settings (Cmd+,) shortcuts (src/prefs.ts) would never fire. This one has no accelerator the renderer binds: the
 * clipboard and undo roles (fields and the terminal need them), hide, minimize, and quit. Windows and Linux set no menu.
 * Zoom (Cmd+=, Cmd+-, Cmd+0) is handled in `before-input-event` (window-input.ts), as there.
 */
export function macMenuTemplate(appName: string): MenuItemConstructorOptions[] {
  return [
    {
      label: appName,
      submenu: [
        { role: 'about' },
        { type: 'separator' },
        { role: 'services' },
        { type: 'separator' },
        { role: 'hide' },
        { role: 'hideOthers' },
        { role: 'unhide' },
        { type: 'separator' },
        { role: 'quit' },
      ],
    },
    {
      label: 'Edit',
      submenu: [
        { role: 'undo' },
        { role: 'redo' },
        { type: 'separator' },
        { role: 'cut' },
        { role: 'copy' },
        { role: 'paste' },
        { role: 'selectAll' },
      ],
    },
    {
      // No Close item: Cmd+W is the page's (close the tab). The window's red button still closes it.
      label: 'Window',
      submenu: [{ role: 'minimize' }, { role: 'zoom' }, { type: 'separator' }, { role: 'front' }],
    },
  ]
}
