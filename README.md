# geminipc

Let [Gemini](https://gemini.google.com) run commands and use the files on your computer. It works on Windows, macOS and Linux.

Run `geminipc` when you want Gemini to have access, watch what it does in the window, and close the window to stop it.

> [!WARNING]
> While geminipc is open, Gemini can run any command and read, change or delete any file that you can. Read [Safety](#safety) first.

## Install

**Windows** (in PowerShell)

```powershell
irm https://raw.githubusercontent.com/geek0609/geminipc/main/install.ps1 | iex
```

**macOS and Linux**

```sh
curl -fsSL https://raw.githubusercontent.com/geek0609/geminipc/main/install.sh | sh
```

This also installs [cloudflared](https://github.com/cloudflare/cloudflared), which tunnels your computer to Gemini, if you don't have it. The installers and `geminipc update` check the downloads against their published checksums. If GitHub doesn't give the one of cloudflared, the installer says so and installs it unchecked.

To update geminipc, run `geminipc update`. To update cloudflared too, run the install command again. It leaves a cloudflared that you installed in another way alone.

geminipc needs macOS 13 or later on a Mac.

**If Windows 11 blocks geminipc**, Smart App Control is probably on. It blocks geminipc because it isn't signed, and [can't allow a single program](https://support.microsoft.com/en-us/windows/smart-app-control-frequently-asked-questions-285ea03d-fa88-4d56-882e-6698afdb7003). You can only turn it off for the whole computer, under Windows Security > App & browser control, which makes your computer less safe. Install the Windows updates first, or you may not be able to turn it on again without a reset.

## Set up

### 1. Start geminipc and choose how to connect

```
geminipc
```

The first time, geminipc asks how Gemini should reach this computer. Type the number and press Enter, or press only Enter for Google.

| Choice | You need | Address |
|---|---|---|
| **1. Sign in with Google** (easiest) | A Google account | `pc-<id>.dsashwin.dpdns.org`, made for you |
| **2. Your own domain** | A domain on Cloudflare. The free plan is enough | Your choice, such as `pc.example.com`. See [Use your own domain](#use-your-own-domain) |

Both addresses are permanent. To change your choice later, run `geminipc setup`. If you signed in with an earlier version, geminipc doesn't ask and keeps your sign-in.

**With Google**, your browser opens and the terminal shows a short verification code. Approve the sign-in only if the browser shows the same code.

- Each verified Google account can link up to **3 computers**.
- Each computer keeps the same permanent address across restarts.
- Works on headless/SSH servers too: open the printed sign-in link on your phone or laptop.

To skip the question, run `geminipc setup google` for Google or `geminipc setup pc.example.com` for your own domain, then `geminipc`. If its output doesn't go to a terminal, geminipc doesn't ask and prints the Google sign-in link. After `geminipc logout` from your own domain or [your own relay](#use-your-own-relay), it stops instead and names these commands.

### 2. Connect Gemini

In a terminal, geminipc shows your MCP server URL, client ID and **client secret** at every start until Gemini has signed in. After that it shows only the address. To see all three again, run `geminipc reset`, which makes a new secret. You'll need to reconnect Gemini after a reset.

Keep the terminal open while you connect Gemini.

1. Go to [gemini.google.com](https://gemini.google.com) and open **Settings > Connected Apps**.
2. Under **Custom apps**, add an app and enter the **MCP server URL**.
3. Enter the **client ID** and **client secret**. If you don't see those fields, click **Show more** next to **Advanced features**.
4. Click **Next** and follow the steps. You don't need the redirect URI.

The geminipc window shows "Gemini signed in" when it worked. You only need to add it to Gemini once.

Google decides who can add custom apps. It currently [asks for](https://support.google.com/gemini/answer/17209137) a personal account, History turned on, English, and being 18 or over and in the US.

### Use your own domain

With a domain on Cloudflare, Gemini can reach this computer at an address of your own. The free plan is enough. geminipc then doesn't use the sign-in server, and you don't need to sign in with Google.

Choose 2 when geminipc asks, and enter the address. Or run:

```
geminipc setup pc.example.com
```

Your browser opens Cloudflare. Sign in and pick the domain. geminipc adds a tunnel and a DNS record for the address to your Cloudflare account, and never overwrites a record that exists. Then run `geminipc` and [connect Gemini](#2-connect-gemini).

- Use a name directly under your domain. Cloudflare's free certificate covers `pc.example.com` but not `pc.home.example.com`.
- **The sign-in gives geminipc a certificate that can manage all tunnels of your Cloudflare account.** geminipc deletes the file after setup, but Cloudflare keeps accepting copies of it. To cancel it, delete its Cloudflare Tunnel or Argo Tunnel token at Cloudflare under My Profile > API Tokens. If cloudflared was already signed in on this computer, geminipc uses that certificate and leaves it in `~/.cloudflared`, where commands from Gemini can read it. Delete it there if you don't need it.
- To repair the address, run the same command again. If you deleted the tunnel, first delete the DNS record of the address in Cloudflare too.
- **To switch**, run `geminipc setup`, which marks the choice in use, and restart geminipc. You can switch back: your own domain is kept and needs no new Cloudflare sign-in, but choosing Google always asks you to sign in again. The address changes, so remove the app in Gemini and add it again. geminipc shows the client secret again until Gemini has signed in. If another computer uses this one, run `geminipc share` and `geminipc add` again. A paired phone only works with the address it was paired with.

### Use your own relay

For a family or team, you can run the sign-in server yourself. You need a server, a domain on Cloudflare and a Google OAuth client. For one person, [your own domain](#use-your-own-domain) is simpler. First follow the [relay's guide](https://github.com/geek0609/geminipc-relay#run-your-own-relay), then sign in on each computer:

```
geminipc login --relay https://api.example.com
```

geminipc remembers the relay, and `geminipc login` signs in there again. Your sign-in is only ever sent to the relay that gave it out. To go back to geminipc's own server, run `geminipc login --relay https://api.dsashwin.dpdns.org`. A different relay means a different address, so add the app in Gemini again.

If you set `GEMINIPC_API_URL` before, remove it after this sign-in, not before. While it names another server than your sign-in, geminipc stops instead of connecting.

## Use

Open a terminal in the folder you want Gemini to start in, and run `geminipc`. Then ask Gemini, for example:

> @geminipc find the PDF I downloaded yesterday and summarize it

| Command | What it does |
|---|---|
| `geminipc` | Gives Gemini access until you close the window |
| `geminipc login` | Sign in with Google again or switch Google accounts |
| `geminipc login --relay https://api.example.com` | Signs in through [your own relay](#use-your-own-relay) |
| `geminipc setup` | Asks again [how Gemini reaches this computer](#1-start-geminipc-and-choose-how-to-connect) |
| `geminipc setup google` | Chooses the Google sign-in without asking |
| `geminipc setup pc.example.com` | Chooses an address on [your own domain](#use-your-own-domain) without asking |
| `geminipc logout` | Signs out and deletes this computer's subdomain and tunnel. Also forgets your own domain, and names what you can delete in Cloudflare |
| `geminipc delete-account` | Deletes your account from the sign-in server and disconnects all of its computers |
| `geminipc update` | Installs the newest version. geminipc tells you when there is one |
| `geminipc reset` | Replaces the client secret, which disconnects Gemini |
| `geminipc share` | Shows the line that lets your main computer use this one |
| `geminipc add` | Lets Gemini use another computer through this one |
| `geminipc remove` | Stops letting Gemini use another computer |
| `geminipc project` | Lets Gemini open this folder as a project |
| `geminipc mcp` | Lets Gemini use the MCP servers you added to Antigravity or Gemini CLI |
| `geminipc version` | Shows the installed version |

### Session controls

Run `geminipc --idle 30m --for 4h` to stop after 30 minutes without requests or running jobs, or after four hours even if a job is running. Both limits are optional and count the time that the computer sleeps.

Gemini can't reach a computer that is asleep. Run `geminipc --keep-awake` to keep yours from going to sleep when nobody uses it. It is off by default because it uses more battery. It changes no power settings and ends with geminipc. The window says whether it works.

- **Closing the lid or choosing Sleep can still put the computer to sleep.** On Windows, restart geminipc afterwards to turn this back on. Windows laptops with Modern Standby also go to sleep on battery, about 5 minutes after their usual time.
- **On Linux**, it works with GNOME, or with systemd where no desktop runs. GNOME may then ask for your password or refuse when you choose Sleep. On other desktops, turn off automatic sleep in their power settings instead. In WSL it can't work, so run geminipc in Windows.

| Key | While geminipc is running in an interactive terminal |
|---|---|
| `p` | Pause or resume new tool calls. Existing commands keep running. |
| `r` | Toggle read-only mode. This blocks new shell commands and file changes through this connection. |
| `k` | Select a running job to stop. |
| `n` | Send a note with the next tool response. |
| `u` | Choose a file operation to undo on this computer. |
| `x` | Clear pending secret requests and stop passing saved values to new commands. |
| `a` / `d` | Answer the [question](#ask-me-before-the-riskiest-commands) in the window. |
| `m` | Let your phone answer questions too, or stop that. |
| `?` | Show the controls. |

Ask Gemini to show recent activity or list jobs. It can search filenames and file contents. A search looks at your own folders first, and after 20 seconds it stops and tells Gemini which ones are left. Gemini can also read the end of a log, extract text from Word, Excel and PowerPoint files, and download a folder as a ZIP. Links that lead out of the folder, blocked files, files that can't be read and names that are unsafe to unzip on Windows are left out of the ZIP, and a `LEFT OUT.txt` in it says so. A ZIP can have up to 5,000 files and 500 MB before compression. Cloudflare refuses uploads to your computer that are over 100 MB, or more on its larger paid plans. Long command results can spill into temporary files for the session.

### Checking commands

geminipc tells Gemini to check each command before running it: what you asked for, what the command changes and what could go wrong. The check appears in the geminipc window as `CHECK`.

Commands that look hard to undo are held back the first time, such as `git reset --hard`, `git push --force`, running a script straight from the internet, or deleting a folder of the project. Deleting single files of the project, folders that can be built again such as `node_modules` and `dist`, and things in the temporary folder runs at once. The window shows `HELD`. Gemini gets the reason and has to send the same command again with a one-time code before it runs. Each computer does this itself, so update your other computers too.

**This catches mistakes, not attacks.** Gemini does the checking, and it can be wrong or tricked. The list of risky commands is `risks` in [check.go](check.go), and `deleteLevels` in [deletes.go](deletes.go) says what a delete needs. Scripts or unusual commands can get past both. It doesn't cover imported MCP tools, but you can be [asked about those](#ask-before-mcp-tools). If you connected Gemini before this was added, reconnect the custom app to get the `CHECK` lines.

#### Ask me before the riskiest commands

Commands that erase or change a disk wait for you. So do deletes that hit your home folder or a main folder in it such as Documents, the top of a drive, a system folder, the whole project or any other folder outside it, and deletes where geminipc can't tell what they hit, such as `rm -rf $FOLDER`. The project is the folder the command runs in. If that is your home folder, the top of a drive or a system folder, only single files and folders that can be built again are deleted without asking. The window shows the command and its folder, and your computer shows a notification. Gemini doesn't have to send these twice, as with the [other risky commands](#checking-commands).

| Key | Answer |
|---|---|
| `a` | Allow it once |
| `d` | Refuse it |

If nobody answers within a minute of Gemini's request, it doesn't run. Keys pressed in the first second don't count, so that one you were already typing can't allow anything. Other activity appears after you answer.

- **To answer from your phone**, press `m` in the geminipc window and follow the steps. See [below](#answer-from-your-phone). Without a phone, these commands are refused when nobody is at the computer or geminipc isn't running in a terminal.
- **To turn this off**, add `"askInWindow": false` to `~/.geminipc.json`. To turn it off for one session, start geminipc with `--dangerously-skip-permissions`, which also skips the questions for MCP servers and shows a warning. A tricked Gemini could then delete your files. Gemini then only has to send these commands twice, like the other risky ones.
- **A command for another computer asks on that computer**, with its own settings.
- **This is not a lock.** geminipc recognizes these commands by their text, so scripts, programs and unusual commands can delete anything without asking. They can also get around the questions: change `~/.geminipc.json` to turn them off, or to let another phone answer after geminipc is started again, read a pairing code in the window, or press keys in it. The window shows a line when `askInWindow` or the phone changes in the settings. For an MCP server it only shows that the server started again. File tools never ask.

#### Answer from your phone

geminipc sends the notification through [ntfy](https://ntfy.sh), a free app, or through your own ntfy server. You answer on a page that comes from your computer.

- The ntfy server can see that a question is waiting and its link, but not the command. The link is not enough to answer. It only works in the browser that you paired with the code from the geminipc window.
- Anyone who learns the topic can send you fake notifications. **Before you enter the pairing code, check that the page has the address shown in the geminipc window.** Never enter the code anywhere else.
- If Gemini has stopped waiting or its connection dropped, you can still answer for 10 minutes. After you allow something, tell Gemini to try again within 5 minutes. It can do exactly that one thing, once.
- Press `m` again to pair another phone or turn it off. If you lose the phone, turn it off right away, because it can answer until a new one is paired. `geminipc reset` doesn't turn it off.
- A phone that is added or changed in `~/.geminipc.json` doesn't count until you start geminipc again. Removing it there works right away. When geminipc starts, it shows whether a phone can answer. If you didn't pair one, press `m` and type `off`. This makes such a change easier to notice, but it doesn't stop commands from [getting around the questions](#ask-me-before-the-riskiest-commands).
- The window and the log show whether an answer came from the window or the phone. A key pressed by a command counts as the window.

#### Ask before MCP tools

To be asked before each call to an MCP server's tools, add `"askInWindow": true` to that server in `~/.geminipc.json`. Tools in its `readOnlyTools` don't ask. This is separate from the setting for commands, so turning one off leaves the other on.

### Activity log

What the window shows is also saved in `~/.geminipc.log`, so you can see later what Gemini did. Selecting text can pause the window, but not Gemini's work. If too many lines wait, the window skips the oldest and says so, and the file still has them. It stays on your computer. At 5 MB it becomes `~/.geminipc.log.1`, which replaces the one before. Secrets that geminipc knows are hidden, but other private text in commands and file names is not. Gemini's file tools can't open the log, though shell commands can. To turn it off, add `"activityLog": false` to `~/.geminipc.json`.

### Recovering files

Use `u` on the computer where the change happened. Writes, edits and uploads record the previous contents for files up to 10 MiB, with a 50 MiB session budget. Undo checks that the current contents still match what geminipc wrote. Snapshots expire when the session ends. Shell commands and imported tools have no undo history.

The `trash_file` tool moves items into `~/.geminipc-trash`. They stay there after exit, so you can recover them manually or delete them to free space. A folder that a program is using stays where it is. Things on another drive are copied and then deleted. If part of the original can't be deleted, undo puts back what is missing and changes nothing that is still there.

### Providing a temporary secret

Ask Gemini to use `request_secret` instead of pasting a credential into chat. Check the target computer, variable and purpose before opening the single-use form. The link expires in five minutes. Values must be 6 to 8192 bytes.

**Every new shell command on that computer receives the value during its lifetime** (15 minutes by default, up to 60). Existing processes may keep their copy. Output filtering retains values in memory until exit to redact late results. It cannot prevent a command from saving, transforming or transmitting a credential. Use short-lived credentials with limited permissions.

## More than one computer

Gemini can use your other computers through the one you connected it to, your main computer. Install geminipc on each computer and set it up, with Google or your own domain.

1. On the other computer, run `geminipc share`. Then run `geminipc` there and keep it open.
2. On your main computer, run `geminipc add`, paste the line that `share` showed, and choose a name such as `laptop`.
3. Wait a few seconds for the main computer to reload its settings.
4. Ask Gemini to call `list_computers` to see the configured names. This lists linked computers even when they are offline.

If Gemini still reports a missing `computer` after upgrading from v2.0.0, reconnect the main computer's custom app in Gemini to refresh its tool definitions. You don't need to pair the computers again.

Gemini reaches the other computers through your main one, so don't connect Gemini to them directly. Name the computer when you ask, for example:

> @geminipc on laptop, find the PDF I downloaded yesterday and summarize it

## Projects

Run `geminipc project` in a folder, choose a name, and wait a few seconds. Gemini can then open the folder by name and follow its AGENTS.md.

To remove a project, delete it from `~/.geminipc.json`.

## MCP servers

Run `geminipc mcp` to copy the MCP servers you use in Antigravity or Gemini CLI. The running server reloads the settings automatically. Gemini can then use their tools too. It copies them once, so run it again after you change them there. The file decides how a server starts, so changes you made to its command, arguments or address in `~/.geminipc.json` are replaced. What you set there to limit it stays: `askInWindow`, `includeTools` and `excludeTools`, and `env` and `headers` that the file doesn't have, unless the command or address changed. Your `readOnlyTools` stay if the server's command, arguments, folder and address are still the same. `geminipc mcp` tells you what it kept, replaced or removed.

Local processes and Streamable HTTP servers are supported. Use HTTPS for remote servers. Plain HTTP is limited to loopback addresses. If a local server crashes, geminipc can restart it on the next call without replaying the failed operation. If a remote one was restarted, geminipc connects to it again in the same way. A server that can't start at all is only tried again when you restart geminipc or change its settings.

Gemini gets all the text of a result as one block, shortened like the output of commands. Images are passed on, but Gemini may not show them.

For large tool collections, set `"mcpMode": "search"` in `~/.geminipc.json` to expose `find_mcp_tools` and `call_mcp_tool`. Imported tools are blocked in read-only mode unless you explicitly list their original names in that server's `readOnlyTools` array. Only allow tools you trust.

Changes to computers, projects, MCP settings, denied paths, `askInWindow` and `activityLog` reload about every two seconds. So does removing the paired phone, but [not adding one](#answer-from-your-phone). Invalid JSON keeps the previous settings active. Gemini may need a reconnect to see newly advertised tools.

## Safety

Built-in file tools block the geminipc settings file, the Cloudflare configuration folder, and common places in your home folder that hold keys, tokens and browser sessions, such as `~/.ssh`, `~/.aws` and browser profiles. The full list is `sensitivePaths` in [protect.go](protect.go).

Add paths to the `denyPaths` array in `~/.geminipc.json` to block more. To let Gemini use something that is blocked by default, add it to `allowPaths`, for example `"allowPaths": ["~/.ssh/config"]`. `denyPaths` and geminipc's own files stay blocked either way. If you allow one file, the rest of its folder stays hidden, so give Gemini the full path. In this file, write every `\` in a Windows path twice, such as `"C:\\private"`. geminipc shows a warning when it doesn't know a name in the file, for example after a typo, and keeps it when it saves the settings.

Writing and editing through a symlink changes the file it leads to and keeps the link. The rules apply to that file.

Gemini sees `[REDACTED]` instead of the secrets that geminipc knows: its own, those from `request_secret`, and what looks like a secret in the `env` and `headers` of your MCP servers. This is only a precaution, because a command can show a secret in another form. When Gemini saves such a file, geminipc puts the secrets back in their place. If it can't tell where one belongs, it saves nothing and tells Gemini what to do.

**Shell commands and imported tools ignore these restrictions.** They can read anything you can.

- **The client secret is the password to your computer.** It is generated locally on your computer and never sent to the sign-in server. Don't share it, or screenshots that show it. If someone may have seen it, run `geminipc reset` and restart geminipc.
- **Cloudflare handles all traffic unencrypted**, also with your own domain. Whoever controls your Cloudflare account can send the address somewhere else.
- **Direct tunnel traffic.** The sign-in server only provisions your subdomain and Cloudflare tunnel; all MCP traffic and file links go directly between Gemini, Cloudflare, and your computer.
- **Gemini can make mistakes**, and text in a file or web page can trick it. Google says Gemini asks you before it changes anything, so read what it asks.
- **A download link opens its file or folder for anyone who has it**, for 15 minutes. geminipc tells Gemini to ask you before it creates one, but Gemini decides whether to ask. If you connected Gemini before v2.2.0, reconnect the custom app to get this change.
- **Google may keep what Gemini reads.** Custom apps need History turned on. [Google says](https://support.google.com/gemini/answer/13594961) human reviewers see some chats, and that it keeps reviewed chats for up to three years, even if you delete them. Don't use geminipc with confidential work, client or regulated data.
- **The sign-in server stores your email address, Google account ID and computer names.** This, its policy and `geminipc delete-account` only concern the Google sign-in, not your own domain. With [your own relay](#use-your-own-relay), that server stores them instead. geminipc's own server has a [privacy policy](https://api.dsashwin.dpdns.org/privacy) and [terms](https://api.dsashwin.dpdns.org/terms). To delete your data, run `geminipc delete-account`.
- **If the connection drops**, geminipc keeps running commands going and reconnects by itself. Gemini can still get the result of a command that finished meanwhile. If it sends the same command again within 10 minutes, geminipc says once that it already ran, so that it doesn't run twice by accident.
- **Closing the window** disconnects Gemini and stops its running commands. Programs it opened earlier stay open.
- **Your main computer's client secret also opens every computer you added to it.** To cut one off, run `geminipc reset` on it.
- **A project's AGENTS.md is text from its folder**, and Gemini follows it, so add only folders you trust.
- **MCP servers run as you.** Write tokens in their `env` as `$NAME`, so they are read from your environment and stay out of `~/.geminipc.json`.

## Go back to v2.2.1

v2.2.1 doesn't hold back risky commands, never asks you anything, and only knows the Google sign-in. If you use your own domain, you have to add the app in Gemini again.

1. If you use [your own relay](#use-your-own-relay), run `geminipc logout`. v2.2.1 would send that sign-in to geminipc's own server.
2. Close geminipc and copy `.geminipc.json` in your user folder, because v2.2.1 deletes the settings that it doesn't know.
3. Install it.

   **Windows:** `$env:GEMINIPC_VERSION = 'v2.2.1'; irm https://raw.githubusercontent.com/geek0609/geminipc/main/install.ps1 | iex; $env:GEMINIPC_VERSION = ''`

   **macOS and Linux:** `curl -fsSL https://raw.githubusercontent.com/geek0609/geminipc/main/install.sh | GEMINIPC_VERSION=v2.2.1 sh`

To return, run `geminipc update`, close geminipc and put your copy of `.geminipc.json` back.

## Uninstall

1. In Gemini, remove the app under **Settings > Connected Apps**. If your main computer uses this one, run `geminipc remove` there.
2. Run `geminipc logout` to delete this computer's subdomain and Cloudflare tunnel. To delete your whole account, run `geminipc delete-account` instead. With your own domain, `geminipc logout` shows the DNS record and the tunnel to delete in your Cloudflare account. [Cancel the certificate](#use-your-own-domain) there too.
3. Close geminipc and delete these files. Keep `cloudflared` if you use it for something else.
   - **Windows:** in `%LOCALAPPDATA%\Microsoft\WindowsApps`, everything that starts with `geminipc` or `cloudflared`
   - **macOS and Linux:** `geminipc` and `cloudflared` in `~/.local/bin`. The installer may have added that folder to the PATH in your shell's startup file. You can leave that line.
   - In your user folder, everything that starts with `.geminipc`. `.geminipc-trash` holds the files that Gemini moved to the trash, so look through it first.
   - In your temporary folder (`%TEMP%`, `$TMPDIR` or `/tmp`), folders that start with `geminipc-`. They can hold copies of files and command output.
4. If you set `GEMINIPC_API_URL`, remove it. If you paired a phone, remove the topic in the ntfy app.

## Build it yourself

With [Go](https://go.dev) installed, run `go build`. Every push is tested and built on GitHub, and pushing a tag such as `v1.2.0` publishes a release after the installers were tested with it.

This project is not affiliated with Google or Cloudflare.
