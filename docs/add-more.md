# Add more

More computers, folders that Gemini opens by name, tools from other programs, and the settings.

## More than one computer

Gemini reaches your other computers through the one you connected it to, your main computer. Don't connect Gemini to the others.

1. Install geminipc on the other computer and choose [how to connect](set-up.md#ways-to-connect).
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
| `askInWindow` | `false` turns [questions about commands](stay-in-control.md#checks-and-questions) off. MCP servers have their own setting |
| `activityLog` | `false` turns the [log](stay-in-control.md#activity-log) off |
| `denyPaths` | More paths that Gemini's file tools can't use |
| `allowPaths` | Lets them use a path that is blocked by default. `denyPaths` and geminipc's own files stay blocked. If you allow one file, give Gemini its full path |
| `mcpServers`, `mcpMode` | See [MCP servers](#mcp-servers) |
| `projects`, `computers`, `phone` | Delete an entry to remove it |

- Add these to what is in the file, and keep the rest. Write every `\` in a Windows path twice.
- geminipc uses changes after about two seconds. A new or changed phone only counts after a restart.
- If the file has a mistake, geminipc says so and keeps the settings from before.
