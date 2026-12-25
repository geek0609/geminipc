# geminipc

Let [Gemini](https://gemini.google.com) run commands and use the files on your computer. Works on Windows, macOS and Linux.

Open geminipc when you want Gemini to have access. Its window shows what Gemini does. Close it to stop.

**Before you install:** Google decides who can add custom apps. It currently [asks for](https://support.google.com/gemini/answer/17209137) a personal Google account, History turned on, English, and being 18 or over and in the US.

> [!WARNING]
> While geminipc is open, Gemini can run any command and read, change or delete any file that you can. It can make mistakes, and text in a file or web page can trick it. geminipc catches some dangerous commands, not all of them. Keep a backup, and don't use it with confidential work.

## Install

**Windows** (in PowerShell)

```powershell
irm https://raw.githubusercontent.com/geek0609/geminipc/main/install.ps1 | iex
```

**macOS 13 or later, and Linux**

```sh
curl -fsSL https://raw.githubusercontent.com/geek0609/geminipc/main/install.sh | sh
```

This also installs [cloudflared](https://github.com/cloudflare/cloudflared), which connects your computer to Gemini, if you don't have it. If Windows blocks geminipc, see [Installing](docs/details.md#installing).

## Connect

1. Run `geminipc` in the folder you want Gemini to start in.
2. Press **Enter** to sign in with Google. Approve only if the browser shows the same code as the window. You can also use [your own domain](docs/details.md#your-own-domain).
3. In [Gemini](https://gemini.google.com) on your computer, open **Settings > Connected Apps**. Under **Custom apps**, add an app.
4. Copy the **MCP server URL** from the geminipc window. Then click **Show more** next to **Advanced features** and copy the **client ID** and **client secret**.
5. Click **Next** and follow the steps. The window shows "Gemini signed in" and two things to try.

You do this once. geminipc shows the URL, ID and secret at every start until Gemini has signed in. To see them later, run `geminipc reset`. It makes a new secret, so you have to connect Gemini again.

## Use

Keep the window open and ask Gemini, also from the Gemini app on your phone:

> @geminipc which files in my Downloads folder are the biggest?

> @geminipc sort the photos in my Pictures folder into folders by year

> @geminipc run the tests in this folder and fix what fails

Gemini asks you before it changes something. geminipc also waits for a key in its window before commands that erase a disk, or that delete your home folder, the whole project or a folder outside it. Press `a` to allow or `d` to refuse. If you are away, [answer from your phone](docs/details.md#answer-from-your-phone).

| Key | |
|---|---|
| `p` | Pause or go on |
| `r` | Read-only: no new commands and no changes |
| `u` | Undo a file change. Changes made by commands can't be undone |
| `k` | Stop a running command |
| `?` | Show all keys |

`geminipc update` installs the newest version. `geminipc help` lists the other commands.

## Safety

- **The client secret is the password to your computer.** Don't share it, or screenshots that show it. If someone saw it, run `geminipc reset`.
- **Commands can read everything you can,** including passwords and keys in files. Gemini's file tools skip common places for keys and browser data, but commands don't.
- **All traffic goes through Cloudflare,** which can read it. geminipc's sign-in server stores your email address, Google account ID and computer names, not your commands or files.
- **Google may keep what Gemini reads,** and [human reviewers see some chats](https://support.google.com/gemini/answer/13594961).
- **Download links** open a file or folder for anyone who has the link, for 15 minutes.

## More

[Details](docs/details.md): your own domain or relay, more computers, projects, MCP servers, checks and questions, phone, temporary secrets, logs, recovering files, settings, going back a version and uninstalling.

[Privacy policy](https://api.dsashwin.dpdns.org/privacy) · [Terms](https://api.dsashwin.dpdns.org/terms) · Build it yourself with [Go](https://go.dev): `go build`

This project is not affiliated with Google or Cloudflare.
