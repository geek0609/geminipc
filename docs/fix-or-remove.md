# Fix or remove

What to do when something doesn't work, and how to go back or uninstall.

## If something doesn't work

- **Gemini doesn't know a new tool, or says `computer` is missing.** Remove the app in Gemini and add it again. This also helps after an update from an old version.
- **The connection drops.** geminipc reconnects by itself and keeps commands running. Gemini can still get their results. If it sends the same command again within 10 minutes, geminipc says once that it already ran.
- **The window doesn't move.** Selected text can pause it, but not Gemini's work. If it skips lines, the [log](stay-in-control.md#activity-log) has them.
- **A program is still open.** Closing geminipc stops running commands, but not programs that they opened earlier.

## Go back to v2.2.1

v2.2.1 has no checks and no questions, and only knows the Google sign-in. If you use your own domain, you have to add the app in Gemini again.

1. If you use [your own relay](set-up.md#your-own-relay), run `geminipc logout`. v2.2.1 would send that sign-in to geminipc's own server.
2. Close geminipc and copy `~/.geminipc.json`, because v2.2.1 deletes the settings that it doesn't know.
3. Install it:

   On Windows:

   ```powershell
   $env:GEMINIPC_VERSION = 'v2.2.1'; irm https://raw.githubusercontent.com/geek0609/geminipc/main/install.ps1 | iex; $env:GEMINIPC_VERSION = ''
   ```

   On macOS and Linux:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/geek0609/geminipc/main/install.sh | GEMINIPC_VERSION=v2.2.1 sh
   ```

To return, run `geminipc update`, close geminipc and put your copy back.

## Uninstall

1. In Gemini, remove the app under **Settings > Connected Apps**. If your main computer uses this one, run `geminipc remove` there.
2. Run `geminipc logout`, or `geminipc delete-account` to delete your whole account. With your own domain, delete the DNS record and the tunnel that it names in Cloudflare, and [cancel the certificate](set-up.md#your-own-domain).
3. Close geminipc and delete these files. Keep `cloudflared` if you use it for something else.
   - **Windows:** in `%LOCALAPPDATA%\Microsoft\WindowsApps`, everything that starts with `geminipc` or `cloudflared`
   - **macOS and Linux:** `geminipc` and `cloudflared` in `~/.local/bin`. The installer may have added that folder to the PATH in your shell's startup file. You can leave that line.
   - In your user folder, everything that starts with `.geminipc`. Look through `.geminipc-trash` first, because it holds files that Gemini moved there.
   - In your temporary folder (`%TEMP%`, `$TMPDIR` or `/tmp`), folders that start with `geminipc-`. They can hold copies of files and command output.
4. If you set `GEMINIPC_API_URL`, remove it. If you paired a phone, remove the topic in the ntfy app.
