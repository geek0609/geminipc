# geminipc in detail

Start with the [README](../README.md). This page has everything else.
- **Set up:** [Installing](#installing) · [Ways to connect](#ways-to-connect) · [Your own domain](#your-own-domain) · [Your own relay](#your-own-relay)
- **Use:** [Commands](#commands) · [Options](#options) · [Keys](#keys) · [Files and searches](#files-and-searches) · [Undo and recover files](#undo-and-recover-files) · [Temporary secrets](#temporary-secrets)
- **Stay in control:** [Checks and questions](#checks-and-questions) · [Answer from your phone](#answer-from-your-phone) · [Activity log](#activity-log) · [What is protected](#what-is-protected)
- **Add more:** [More than one computer](#more-than-one-computer) · [Projects](#projects) · [MCP servers](#mcp-servers) · [Settings](#settings)
- **Fix or remove:** [If something doesn't work](#if-something-doesnt-work) · [Go back to v2.2.1](#go-back-to-v221) · [Uninstall](#uninstall)

## Installing
- **To update geminipc**, run `geminipc update`. The window tells you when there is a new version.
- **To update cloudflared too**, run the install command again. It doesn't touch a cloudflared that you installed in another way.
- Downloads are checked against their published checksums. If GitHub doesn't give the one of cloudflared, the installer says so and installs it unchecked.

**If Windows 11 blocks geminipc**, Smart App Control is probably on. It blocks geminipc because it isn't signed, and [can't allow a single program](https://support.microsoft.com/en-us/windows/smart-app-control-frequently-asked-questions-285ea03d-fa88-4d56-882e-6698afdb7003). You can only turn it off for the whole computer, under Windows Security > App & browser control. That makes your computer less safe. Install the Windows updates first, or you may not be able to turn it on again without a reset.

## Ways to connect
| Choice | You need | Address |
|---|---|---|
| **1. Sign in with Google** | A Google account | `pc-<id>.dsashwin.dpdns.org`, made for you |
| **2. Your own domain** | A domain on Cloudflare. The free plan is enough | Your choice, such as `pc.example.com` |

Both addresses stay the same after a restart. A Google account can have up to 3 computers.
- **To change your choice**, run `geminipc setup` and restart geminipc. Your own domain is kept. Google asks you to sign in again.
- **To skip the question**, run `geminipc setup google` or `geminipc setup pc.example.com`.
- **On a server without a browser**, open the sign-in link that geminipc prints on another device.
- **Without a terminal**, geminipc doesn't ask and prints the Google sign-in link. After `geminipc logout` from your own domain or relay, it stops instead and says what to run.

**When the address changes:**
1. Remove the app in Gemini and add it again. geminipc shows the client secret again.
2. If another computer uses this one, run `geminipc share` here and `geminipc add` there.
3. Pair your phone again. It only works with the address it was paired with.

## Your own domain
geminipc then doesn't use the sign-in server, and you don't sign in with Google.
1. Run `geminipc setup pc.example.com`. In the browser, sign in to Cloudflare and pick the domain.
2. Run `geminipc` and [connect Gemini](../README.md#connect).

geminipc adds a tunnel and a DNS record to your Cloudflare account. It never overwrites a record that exists.
- Use a name directly under your domain. Cloudflare's free certificate covers `pc.example.com`, but not `pc.home.example.com`.
- **To repair the address**, run the same command again. If you deleted the tunnel, first delete the DNS record in Cloudflare too.

**The Cloudflare certificate.** The sign-in gives geminipc a certificate that can manage all tunnels of your account.
- geminipc deletes it after setup, but Cloudflare still accepts copies of it. To cancel it, open My Profile > API Tokens at Cloudflare and delete its Cloudflare Tunnel or Argo Tunnel token.
- If cloudflared was already signed in here, geminipc uses that certificate and leaves it in `~/.cloudflared`. Commands from Gemini can read it there. Delete it if you don't need it.

## Your own relay
For a family or team, you can run the sign-in server yourself. You need a server, a domain on Cloudflare and a Google OAuth client. For one person, [your own domain](#your-own-domain) is simpler.
1. Follow the [relay's guide](https://github.com/geek0609/geminipc-relay#run-your-own-relay).
2. On each computer, run `geminipc login --relay https://api.example.com`. geminipc remembers the relay.
3. Add the app in Gemini again, because the address is new.

To go back, run `geminipc login --relay https://api.dsashwin.dpdns.org`.

If you set `GEMINIPC_API_URL` before, remove it after this sign-in, not before. geminipc stops if it names another server than your sign-in.

## Commands
| Command | What it does |
|---|---|
| `geminipc` | Gives Gemini access until you close the window |
| `geminipc setup` | Asks again [how to connect](#ways-to-connect) |
| `geminipc login` | Signs in with Google again, or with another account. `--relay <url>` uses [your own relay](#your-own-relay) |
| `geminipc logout` | Signs out and deletes this computer's address and tunnel. Forgets your own domain, and names what you can delete in Cloudflare |
| `geminipc delete-account` | Deletes your account from the sign-in server and disconnects all its computers |
| `geminipc update` | Installs the newest version |
| `geminipc reset` | Makes a new client secret, which disconnects Gemini |
| `geminipc share` | Shows the line that lets your main computer [use this one](#more-than-one-computer) |
| `geminipc add` / `geminipc remove` | Adds or removes another computer |
| `geminipc project` | Lets Gemini open this folder as a [project](#projects) |
| `geminipc mcp` | Copies [MCP servers](#mcp-servers) from Antigravity or Gemini CLI |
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

## Keys
| Key | What it does |
|---|---|
| `p` | Pauses or goes on. Running commands continue |
| `r` | Turns read-only on or off. It blocks new commands and file changes. Running commands continue |
| `k` | Stops a running command. If there are several, you choose |
| `n` | Sends Gemini a note with its next answer from geminipc |
| `u` | [Undoes](#undo-and-recover-files) a file change |
| `x` | Clears [temporary secrets](#temporary-secrets) |
| `a` / `d` | Allows or refuses what a [question](#checks-and-questions) shows |
| `m` | Lets [your phone](#answer-from-your-phone) answer questions, or stops that |
| `?` | Shows the keys |

## Files and searches
Gemini can search names and contents, read the end of a log, and read text from Word, Excel and PowerPoint files. It can also list running commands and recent activity.

| | Limit |
|---|---|
| Search | 20 seconds. Your own folders come first, and Gemini hears which ones are left |
| Folder as a ZIP | 5,000 files and 500 MB before compression. `LEFT OUT.txt` in it lists what is missing, such as blocked files |
| Upload to your computer | 100 MB, or more on Cloudflare's larger paid plans |
| Download and upload links | 15 minutes |

## Undo and recover files
Press `u` on the computer where the change happened.
- It works for files that Gemini's file tools wrote, edited, uploaded or moved to the trash. **Changes by commands and MCP tools can't be undone.**
- It keeps the old contents of files up to 10 MB, and 50 MB in all, until geminipc closes.
- It refuses if the file changed again since then.

Gemini's trash is the folder `~/.geminipc-trash`. Files stay there after geminipc closes. Move them back yourself, or delete them to free space.

## Temporary secrets
Don't paste a password or key into the chat. Ask Gemini to use `request_secret`, which gives you a link to a form.
- Check the computer, the name and the purpose before you fill it in. The link works once and for 5 minutes.
- A value can have 6 to 8192 bytes.
- **Every new command on that computer gets the value** for 15 minutes, or up to 60 if Gemini asks for that. Programs that already run may keep it longer.
- geminipc hides the value in output, but a command can still save it or send it somewhere. Use keys that expire soon and can do little.

## Checks and questions
geminipc looks at each command and decides what happens. The project is the folder that the command runs in.

| What happens | Commands |
|---|---|
| **Runs at once** | Everything not listed below. Also deletes of single files in the project, of folders that can be built again such as `node_modules` and `dist`, and of things in the temporary folder. Publishing and shutting down also run at once |
| **Gemini has to look again** and send it once more | Deletes of other folders in the project and of single files outside it. Lost git work or a forced push. Scripts straight from the internet. Databases and services. System settings, and permissions outside the project |
| **Waits for your key** | Erasing or changing a disk. Deletes of your home folder or a main folder in it such as Documents, the top of a drive, a system folder, the whole project or another folder outside it. Deletes where geminipc can't tell what they hit, such as `rm -rf $FOLDER`. `rsync --delete`, `robocopy /MIR` and `shred` |

If the project is your home folder, the top of a drive or a system folder, deletes of folders in it wait for your key too, unless they can be built again.

The window shows `CHECK` for what Gemini says about a command, and `HELD` when it has to look again. When a command waits for you, you also get a notification. Press `a` to allow it once or `d` to refuse.
- Without an answer within a minute, it doesn't run. Keys pressed in the first second don't count.
- A command for another computer asks on that computer. Without a terminal or a paired phone there, it is refused.
- **To turn the questions off**, set `"askInWindow": false` in the [settings](#settings), or use `--dangerously-skip-permissions` once. Gemini then only has to look again.

**This catches mistakes, not attacks.**
- geminipc knows these commands by their text, so scripts and unusual commands can get past it. The lists are `risks` in [check.go](../check.go) and `deleteLevels` in [deletes.go](../deletes.go).
- Commands can also get around the questions. They can change the settings, read a pairing code in the window or press keys in it. The window shows a line when `askInWindow` or the phone changes.
- Gemini's file tools never ask here. MCP tools only ask if you [turn that on](#mcp-servers).

## Answer from your phone
Press `m` in the geminipc window and follow the steps. You need [ntfy](https://ntfy.sh), a free app. You can also use your own ntfy server.
- **Before you enter the pairing code, check that the page has the address shown in the geminipc window.** Anyone who knows the topic can send you fake notifications. Never enter the code anywhere else.
- The ntfy server sees that a question is waiting and its link, but not the command. The link only works in the browser that you paired.
- You can still answer for 10 minutes after Gemini stopped waiting. Then tell Gemini to try again within 5 minutes. It can do exactly that one thing, once.
- **If you lose the phone, press `m` and type `off`.** `geminipc reset` doesn't turn it off.
- At the start, geminipc shows whether a phone can answer. If you didn't pair one, press `m` and type `off`.

## Activity log
What the window shows is also saved in `~/.geminipc.log`. At 5 MB it becomes `~/.geminipc.log.1`, which replaces the one before. It stays on your computer. Secrets that geminipc knows are hidden, but other private text is not. Commands can read it, but Gemini's file tools can't. To turn it off, set `"activityLog": false` in the [settings](#settings).

## What is protected
**Commands and MCP tools ignore the rules in this section.** They can read anything you can.
- **Blocked paths.** Gemini's file tools can't open geminipc's settings and log, `~/.cloudflared`, and common places for keys and browser data, such as `~/.ssh`, `~/.aws` and browser profiles. The full list is `sensitivePaths` in [protect.go](../protect.go). Change it with `denyPaths` and `allowPaths` in the [settings](#settings).
- **Hidden secrets.** Gemini sees `[REDACTED]` instead of geminipc's own secrets, temporary secrets, and what looks like a secret in the `env` and `headers` of your MCP servers. A command can still show them in another form. When Gemini saves such a file, geminipc puts the secrets back, or saves nothing if it can't tell where they belong.

Who else can see or keep your data:
- **Cloudflare** can read all traffic, also with your own domain. Whoever controls your Cloudflare account can send your address somewhere else.
- **The sign-in server** never gets your client secret, commands or files. With your own relay, that server stores your email address, Google account ID and computer names instead. With your own domain, no server does. To delete your data, run `geminipc delete-account`.
- **Google** keeps reviewed chats for up to three years, even if you delete them. Don't use geminipc with client or regulated data.
- **Download links:** geminipc tells Gemini to ask you before it makes one, but Gemini decides whether to ask.

## More than one computer
Gemini reaches your other computers through the one you connected it to, your main computer. Don't connect Gemini to the others.
1. Install geminipc on the other computer and choose [how to connect](#ways-to-connect).
2. Run `geminipc share` there. Then run `geminipc` and keep it open.
3. On your main computer, run `geminipc add`, paste the line and choose a name such as `laptop`.
4. Name the computer when you ask: "@geminipc on laptop, find the PDF I downloaded yesterday".

The line from `share` is a password to that computer and works for a year. **The client secret of your main computer opens all computers you added.** To cut one off, run `geminipc remove` on the main computer and `geminipc reset` on the other one.

## Projects
Run `geminipc project` in a folder and choose a name. Gemini can then open the folder by name and follows its `AGENTS.md`, or `GEMINI.md` if there is none. Add only folders you trust. To remove a project, delete it from the [settings](#settings).

## MCP servers
Run `geminipc mcp` to copy the MCP servers you use in Antigravity or Gemini CLI. Gemini can then use their tools. Run it again after you change them there.
- Local programs and Streamable HTTP servers work. Remote ones need HTTPS.
- They run as you, so add only ones you trust. Gemini may not show images from their tools. Write tokens in `env` as `$NAME`, so they come from your environment and stay out of the settings.
- Copying again replaces a server's command, arguments and address. Your limits stay, and `geminipc mcp` says what it kept, replaced or removed.
- If a server crashes, geminipc starts it again at the next call. If it can't start at all, restart geminipc or change its settings.

You can set these for each server, under `mcpServers` in the [settings](#settings):

| Name | What it does |
|---|---|
| `"askInWindow": true` | Waits for your key before each call, except for `readOnlyTools` |
| `includeTools`, `excludeTools` | Lists of the only tools that Gemini gets, or of those it doesn't get |
| `readOnlyTools` | List of tools that also work in read-only mode. Without it, read-only blocks all of them |

If you have many tools, set `"mcpMode": "search"` next to `mcpServers`. Gemini then searches for tools instead of getting the whole list.

## Settings
The settings are in `~/.geminipc.json`, in your user folder. The file holds secrets, so don't share it.

```json
{
  "askInWindow": true,
  "activityLog": true,
  "denyPaths": ["C:\\private"],
  "allowPaths": ["~/.ssh/config"]
}
```

| Name | What it does |
|---|---|
| `askInWindow` | `false` turns [questions about commands](#checks-and-questions) off. MCP servers have their own setting |
| `activityLog` | `false` turns the [log](#activity-log) off |
| `denyPaths` | More paths that Gemini's file tools can't use |
| `allowPaths` | Lets them use a path that is blocked by default. `denyPaths` and geminipc's own files stay blocked. If you allow one file, give Gemini its full path |
| `mcpServers`, `mcpMode` | See [MCP servers](#mcp-servers) |
| `projects`, `computers`, `phone` | Delete an entry to remove it |

- Add these to what is in the file, and keep the rest. Write every `\` in a Windows path twice.
- geminipc uses changes after about two seconds. A new or changed phone only counts after a restart.
- If the file has a mistake, geminipc says so and keeps the settings from before.

## If something doesn't work
- **Gemini doesn't know a new tool, or says `computer` is missing.** Remove the app in Gemini and add it again. This also helps after an update from an old version.
- **The connection drops.** geminipc reconnects by itself and keeps commands running. Gemini can still get their results. If it sends the same command again within 10 minutes, geminipc says once that it already ran.
- **The window doesn't move.** Selected text can pause it, but not Gemini's work. If it skips lines, the [log](#activity-log) has them.
- **A program is still open.** Closing geminipc stops running commands, but not programs that they opened earlier.

## Go back to v2.2.1
v2.2.1 has no checks and no questions, and only knows the Google sign-in. If you use your own domain, you have to add the app in Gemini again.
1. If you use [your own relay](#your-own-relay), run `geminipc logout`. v2.2.1 would send that sign-in to geminipc's own server.
2. Close geminipc and copy `~/.geminipc.json`, because v2.2.1 deletes the settings that it doesn't know.
3. Install it:
   - **Windows:** `$env:GEMINIPC_VERSION = 'v2.2.1'; irm https://raw.githubusercontent.com/geek0609/geminipc/main/install.ps1 | iex; $env:GEMINIPC_VERSION = ''`
   - **macOS and Linux:** `curl -fsSL https://raw.githubusercontent.com/geek0609/geminipc/main/install.sh | GEMINIPC_VERSION=v2.2.1 sh`

To return, run `geminipc update`, close geminipc and put your copy back.

## Uninstall
1. In Gemini, remove the app under **Settings > Connected Apps**. If your main computer uses this one, run `geminipc remove` there.
2. Run `geminipc logout`, or `geminipc delete-account` to delete your whole account. With your own domain, delete the DNS record and the tunnel that it names in Cloudflare, and [cancel the certificate](#your-own-domain).
3. Close geminipc and delete these files. Keep `cloudflared` if you use it for something else.
   - **Windows:** in `%LOCALAPPDATA%\Microsoft\WindowsApps`, everything that starts with `geminipc` or `cloudflared`
   - **macOS and Linux:** `geminipc` and `cloudflared` in `~/.local/bin`. The installer may have added that folder to the PATH in your shell's startup file. You can leave that line.
   - In your user folder, everything that starts with `.geminipc`. Look through `.geminipc-trash` first, because it holds files that Gemini moved there.
   - In your temporary folder (`%TEMP%`, `$TMPDIR` or `/tmp`), folders that start with `geminipc-`. They can hold copies of files and command output.
4. If you set `GEMINIPC_API_URL`, remove it. If you paired a phone, remove the topic in the ntfy app.
