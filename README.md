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

This also installs [cloudflared](https://github.com/cloudflare/cloudflared), which tunnels your computer to Gemini, if you don't have it.

## Set up

### 1. Start geminipc and sign in with Google

```
geminipc
```

The first time you run `geminipc`, it opens your browser to sign in with Google and shows a short verification code in the terminal. Once you approve it, `geminipc` automatically provisions a permanent subdomain (`pc-<id>.dsashwin.dpdns.org`) and Cloudflare tunnel for this computer — no domain or Cloudflare account needed.

- Each verified Google account can link up to **3 computers**.
- Each computer keeps the same permanent address across restarts.
- Works on headless/SSH servers too: open the printed sign-in link on your phone or laptop.

### 2. Connect Gemini

On the first successful connection in a terminal, geminipc shows your MCP server URL, client ID and **client secret**. Save the secret securely now. It appears only once. If you miss it, run `geminipc reset` and restart geminipc to get a new one. You'll need to reconnect Gemini after a reset.

Keep the terminal open while you connect Gemini.

1. Go to [gemini.google.com](https://gemini.google.com) and open **Settings > Connected Apps**.
2. Under **Custom apps**, add an app and enter the **MCP server URL**.
3. Enter the **client ID** and **client secret**. If you don't see those fields, click **Show more** next to **Advanced features**.
4. Click **Next** and follow the steps. You don't need the redirect URI.

The geminipc window shows "Gemini signed in" when it worked. You only need to add it to Gemini once.

Google decides who can add custom apps. It currently [asks for](https://support.google.com/gemini/answer/17209137) a personal account, History turned on, English, and being 18 or over and in the US.

## Use

Open a terminal in the folder you want Gemini to start in, and run `geminipc`. Then ask Gemini, for example:

> @geminipc find the PDF I downloaded yesterday and summarize it

| Command | What it does |
|---|---|
| `geminipc` | Gives Gemini access until you close the window |
| `geminipc login` | Sign in with Google again or switch Google accounts |
| `geminipc logout` | Sign out and delete this computer's subdomain and tunnel |
| `geminipc update` | Installs the newest version. geminipc tells you when there is one |
| `geminipc reset` | Replaces the client secret, which disconnects Gemini |
| `geminipc share` | Shows the line that lets your main computer use this one |
| `geminipc add` | Lets Gemini use another computer through this one |
| `geminipc remove` | Stops letting Gemini use another computer |
| `geminipc project` | Lets Gemini open this folder as a project |
| `geminipc mcp` | Lets Gemini use the MCP servers you added to Antigravity or Gemini CLI |
| `geminipc version` | Shows the installed version |

## More than one computer

Gemini can use your other computers through the one you connected it to, your main computer. Install geminipc on each computer and sign in with Google.

1. On the other computer, run `geminipc share`. Then run `geminipc` there and keep it open.
2. On your main computer, run `geminipc add`, paste the line that `share` showed, and choose a name such as `laptop`.
3. Restart geminipc on your main computer.
4. Ask Gemini to call `list_computers` to see the configured names. This lists linked computers even when they are offline.

If Gemini still reports a missing `computer` after upgrading from v2.0.0, reconnect the main computer's custom app in Gemini to refresh its tool definitions. You don't need to pair the computers again.

Gemini reaches the other computers through your main one, so don't connect Gemini to them directly. Name the computer when you ask, for example:

> @geminipc on laptop, find the PDF I downloaded yesterday and summarize it

## Projects

Run `geminipc project` in a folder, choose a name, and restart geminipc. Gemini can then open the folder by name and follow its AGENTS.md.

To remove a project, delete it from `~/.geminipc.json`.

## MCP servers

Run `geminipc mcp` to copy the MCP servers you use in Antigravity or Gemini CLI, then restart geminipc. Gemini can then use their tools too. It copies them once, so run it again after you change them there.

To remove one, delete it from `~/.geminipc.json`.

## Safety

- **The client secret is the password to your computer.** It is generated locally on your computer and never sent to the sign-in server. Don't share it, or screenshots that show it. If someone may have seen it, run `geminipc reset` and restart geminipc.
- **Direct tunnel traffic.** The sign-in server only provisions your subdomain and Cloudflare tunnel; all MCP traffic and file links go directly between Gemini, Cloudflare, and your computer.
- **Gemini can make mistakes**, and text in a file or web page can trick it. Google says Gemini asks you before it changes anything, so read what it asks.
- **Closing the window** disconnects Gemini and stops its running commands. Programs it opened earlier stay open.
- **Your main computer's client secret also opens every computer you added to it.** To cut one off, run `geminipc reset` on it.
- **A project's AGENTS.md is text from its folder**, and Gemini follows it, so add only folders you trust.
- **MCP servers run as you.** Write tokens in their `env` as `$NAME`, so they are read from your environment and stay out of `~/.geminipc.json`.

## Uninstall

1. Run `geminipc logout` to delete this computer's subdomain and Cloudflare tunnel.
2. Delete these files:
   - **Windows:** `geminipc.exe` and `cloudflared.exe` in `%LOCALAPPDATA%\Microsoft\WindowsApps`
   - **macOS and Linux:** `geminipc` and `cloudflared` in `~/.local/bin`
   - `.geminipc.json` in your user folder

## Build it yourself

With [Go](https://go.dev) installed, run `go build`. Every push is tested and built on GitHub, and pushing a tag such as `v1.2.0` publishes a release.

This project is not affiliated with Google or Cloudflare.
