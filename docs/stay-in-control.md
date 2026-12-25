# Stay in control

What geminipc asks you, what it blocks, and what it can't stop.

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
- **To turn the questions off**, set `"askInWindow": false` in the [settings](add-more.md#settings), or use `--dangerously-skip-permissions` once. Gemini then only has to look again.

**This catches mistakes, not attacks.**

- geminipc knows these commands by their text, so scripts and unusual commands can get past it. The lists are `risks` in [check.go](https://github.com/geek0609/geminipc/blob/main/check.go) and `deleteLevels` in [deletes.go](https://github.com/geek0609/geminipc/blob/main/deletes.go).
- Commands can also get around the questions. They can change the settings, read a pairing code in the window or press keys in it. The window shows a line when `askInWindow` or the phone changes.
- Gemini's file tools never ask here. MCP tools only ask if you [turn that on](add-more.md#mcp-servers).

## Answer from your phone

Press `m` in the geminipc window and follow the steps. You need [ntfy](https://ntfy.sh), a free app. You can also use your own ntfy server.

- **Before you enter the pairing code, check that the page has the address shown in the geminipc window.** Anyone who knows the topic can send you fake notifications. Never enter the code anywhere else.
- The ntfy server sees that a question is waiting and its link, but not the command. The link only works in the browser that you paired.
- You can still answer for 10 minutes after Gemini stopped waiting. Then tell Gemini to try again within 5 minutes. It can do exactly that one thing, once.
- **If you lose the phone, press `m` and type `off`.** `geminipc reset` doesn't turn it off.
- At the start, geminipc shows whether a phone can answer. If you didn't pair one, press `m` and type `off`.

## Activity log

What the window shows is also saved in `~/.geminipc.log`. At 5 MB it becomes `~/.geminipc.log.1`, which replaces the one before. It stays on your computer. Secrets that geminipc knows are hidden, but other private text is not. Commands can read it, but Gemini's file tools can't. To turn it off, set `"activityLog": false` in the [settings](add-more.md#settings).

## What is protected

**Commands and MCP tools ignore the rules in this section.** They can read anything you can.

- **Blocked paths.** Gemini's file tools can't open geminipc's settings and log, `~/.cloudflared`, and common places for keys and browser data, such as `~/.ssh`, `~/.aws` and browser profiles. The full list is `sensitivePaths` in [protect.go](https://github.com/geek0609/geminipc/blob/main/protect.go). Change it with `denyPaths` and `allowPaths` in the [settings](add-more.md#settings).
- **Hidden secrets.** Gemini sees `[REDACTED]` instead of geminipc's own secrets, temporary secrets, and what looks like a secret in the `env` and `headers` of your MCP servers. A command can still show them in another form. When Gemini saves such a file, geminipc puts the secrets back, or saves nothing if it can't tell where they belong.

Who else can see or keep your data:

- **Cloudflare** can read all traffic, also with your own domain. Whoever controls your Cloudflare account can send your address somewhere else.
- **The sign-in server** never gets your client secret, commands or files. With your own relay, that server stores your email address, Google account ID and computer names instead. With your own domain, no server does. To delete your data, run `geminipc delete-account`.
- **Google** keeps reviewed chats for up to three years, even if you delete them. Don't use geminipc with client or regulated data.
- **Download links:** geminipc tells Gemini to ask you before it makes one, but Gemini decides whether to ask.
