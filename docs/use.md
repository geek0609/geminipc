# Use

What you can type and press, and what Gemini can do with your files.

## Keys

| Key | What it does |
|---|---|
| `p` | Pauses or goes on. Running commands continue |
| `r` | Turns read-only on or off. It blocks new commands and file changes. Running commands continue |
| `k` | Stops a running command. If there are several, you choose |
| `n` | Sends Gemini a note with its next answer from geminipc |
| `u` | [Undoes](#undo-and-recover-files) a file change |
| `x` | Clears [temporary secrets](#temporary-secrets) |
| `a` / `d` | Allows or refuses what a [question](stay-in-control.md#checks-and-questions) shows |
| `m` | Lets [your phone](stay-in-control.md#answer-from-your-phone) answer questions, or stops that |
| `?` | Shows the keys |

## Commands

| Command | What it does |
|---|---|
| `geminipc` | Gives Gemini access until you close the window |
| `geminipc setup` | Asks again [how to connect](set-up.md#ways-to-connect) |
| `geminipc login` | Signs in with Google again, or with another account. `--relay <url>` uses [your own relay](set-up.md#your-own-relay) |
| `geminipc logout` | Signs out and deletes this computer's address and tunnel. Forgets your own domain, and names what you can delete in Cloudflare |
| `geminipc delete-account` | Deletes your account from the sign-in server and disconnects all its computers |
| `geminipc update` | Installs the newest version |
| `geminipc reset` | Makes a new client secret, which disconnects Gemini |
| `geminipc share` | Shows the line that lets your main computer [use this one](add-more.md#more-than-one-computer) |
| `geminipc add` / `geminipc remove` | Adds or removes another computer |
| `geminipc project` | Lets Gemini open this folder as a [project](add-more.md#projects) |
| `geminipc mcp` | Copies [MCP servers](add-more.md#mcp-servers) from Antigravity or Gemini CLI |
| `geminipc version` / `geminipc help` | Shows the version or all commands |

## Options

You can combine these, such as `geminipc --idle 30m --for 4h`.

| Option | What it does |
|---|---|
| `--idle 30m` | Stops after 30 minutes without requests or running commands |
| `--for 4h` | Stops after 4 hours, even if a command is running |
| `--keep-awake` | Keeps the computer from going to sleep when nobody uses it. Uses more battery |
| `--dangerously-skip-permissions` | Never waits for a key. A tricked Gemini could then delete your files |

The time that the computer sleeps counts for both limits. Gemini can't reach a computer that is asleep. About `--keep-awake`:

- Closing the lid or choosing Sleep can still put the computer to sleep. On Windows, restart geminipc afterwards.
- Windows laptops with Modern Standby still go to sleep on battery, about 5 minutes later than usual.
- On Linux, it works with GNOME, or with systemd where no desktop runs. GNOME may then ask for your password or refuse when you choose Sleep. On other desktops, turn off automatic sleep in their power settings. In WSL, run geminipc in Windows instead.

## Files and searches

Gemini can move and rename thousands of files in one step, which one `u` undoes. It can search names and contents, read the end of a log, and read text from Word, Excel and PowerPoint files. It can also list running commands and recent activity.

| What | Limit |
|---|---|
| Search | 20 seconds. Your own folders come first, and Gemini hears which ones are left |
| Folder as a ZIP | 5,000 files and 500 MB before compression. `LEFT OUT.txt` in it lists what is missing, such as blocked files |
| Upload to your computer | 100 MB, or more on Cloudflare's larger paid plans |
| Download and upload links | 15 minutes |

## Undo and recover files

Press `u` on the computer where the change happened.

- It works for files that Gemini's file tools wrote, edited, uploaded, moved or put in the trash. **Changes by commands and MCP tools can't be undone.**
- It keeps the old contents of files up to 10 MB, and 50 MB in all, until geminipc closes.
- It refuses if a written file changed again since then. Moved files go back as they are now, but never over a file that is there.

Gemini's trash is the folder `~/.geminipc-trash`. Files that a move replaced are there too. Files stay there after geminipc closes. Move them back yourself, or delete them to free space.

## Temporary secrets

Don't paste a password or key into the chat. Ask Gemini to use `request_secret`, which gives you a link to a form.

- Check the computer, the name and the purpose before you fill it in. The link works once and for 5 minutes.
- A value can have 6 to 8192 bytes.
- **Every new command on that computer gets the value** for 15 minutes, or up to 60 if Gemini asks for that. Programs that already run may keep it longer.
- geminipc hides the value in output, but a command can still save it or send it somewhere. Use keys that expire soon and can do little.
