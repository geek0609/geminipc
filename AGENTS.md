# Working on geminipc

A Go program that lets Gemini run commands and use files on the user's computer over MCP. It is public and people install it with one command, so a mistake here can expose someone's whole computer.

## Before you finish a change

```sh
gofmt -l .        # nothing new listed
go vet ./...
go test ./...     # add -race on Linux or macOS; CI does
```

- Build all five targets with `CGO_ENABLED=0` when you touch a file with a system in its name: windows/amd64, darwin/amd64, darwin/arm64, linux/amd64, linux/arm64.
- Test what you changed, including how it fails. Say what you did not test. "Verified" means you ran it.
- Update `docs/` when users would notice the change. docs/README.md stays short: GitHub shows it on the front page of the repo, and it is the start page of the website. Everything else goes in the page that fits, and docs/details.md lists all topics.
- GitHub Pages builds the website from `docs/` by itself. Write each thing once, in plain Markdown without front matter, so it also reads well on GitHub. A new page goes in the `nav` of docs/_config.yml. Link to files outside `docs/` with their full GitHub address.
- Have someone other than the author, a person or another model, review changes to sign-in, links, path rules, secrets, undo or updating.

## Code

- One flat `package main`. The only dependencies are `golang.org/x/sys` and `golang.org/x/mod`. Ask before adding another.
- Messages are plain English and say what to do next. Comments say why, not what.
- New settings need `omitempty`. Settings are saved whole, so read the file again right before changing it. A copy read at startup may be days old and would undo the user's later changes. Saving replaces the file in one step but takes no lock, so two windows saving at the same moment can still lose one change.

## Security rules

- Output goes: tool, redact, spill to a file, shorten, add the user's note. Never write unredacted output to a file, the log or the ledger.
- Every built-in tool that takes a path checks `pathPolicy`, and links check it again when they are used. Moving a folder counts as access to everything in it.
- `readOnly: true` means Gemini may run the tool without asking the user, and read-only mode allows it. Use it only for tools that change nothing and run nothing. Add `asks: true` when Gemini should ask anyway, as for `download_link`, which makes a file public.
- A relay token goes only to the relay that gave it out. Get that address from `tokenRelay`, not `apiBase`.
- Get the address of a relay's sign-in page from `signInPage`, because the system opens any kind of link. For geminipc's own server, the sign-in page may be on another domain, so any `https://` address without user info is accepted. For every other relay, it must have the relay's own origin.
- Never put a token on a command line, in the log or in an error. Never follow redirects with a token.
- With an own domain, geminipc never contacts the relay. Only `login`, `logout` and `delete-account` do, for a sign-in that is still saved.
- A Cloudflare certificate can manage every tunnel of the account. Keep geminipc's own one in the setup folder and delete it with it. Never write to `~/.cloudflared`, and never pass `--overwrite-dns`.
- Questions exist because Gemini can be tricked, so nothing that Gemini can see or send may answer one. Never put an approval link in a tool result.
- `logf` hides secrets and writes to the window and `~/.geminipc.log`. Don't write to either in another way.
- Only the `m` key may add or change the phone while geminipc runs. Save it with `savePhone`, so the settings watcher doesn't take it for a change from outside.
- Commands from Gemini run as the user, so they can change the settings and read or type in the window. docs/stay-in-control.md says so. Don't claim that questions or the phone stop them.
- Do not claim that path rules or redaction contain shell commands. They don't.

## Easy to break

- Gemini caches tool definitions. Every built-in tool except `list_computers` keeps a required `computer` string with no `enum`. Never send `null` where a schema needs a list.
- Cloudflare ends requests after about 100 seconds, so nothing may wait longer than `maxWait`. Pausing answers with an error at once.
- The tunnel only passes `/.well-known/`, `/oauth/`, `/mcp` and `/link/`. The relay sets that for its addresses, `tunnelRules` for own domains, and `publicPaths` in `server.go` checks it again, so a new route has to live under one of them. Change them together.
- Do not repeat a tool call after a crash or timeout, because it may already have run.
- Never hold the locks of two subsystems at once. Copy what you need and unlock. `logMu` is always taken last.
- Selecting text in the classic Windows console blocks every write to it. After `startWindow`, write only with `writeStdout` or `logf`, which return at once, so that tools never wait for the window.
- All requests come from cloudflared on this computer, so a stranger can't be told apart from the user before signing in. Keep nothing for such requests and limit their log lines.
- For anything that ends after some time, use `elapsed` and `passed`. `time.Since` and `time.Now().After` stop counting while macOS or Linux sleeps.
- `os.Exit` skips `defer`, so the terminal is restored in `stopAll`.
- Don't make `Get-Content` or Python use UTF-8 by default on Windows. Files in the old encoding would lose text without a warning when a command reads them and writes them back. `TestPowerShellEncodings` has the cases.
- Commands have no terminal on purpose, so that ones that ask a question fail instead of hanging.

## Releasing

Only when the user asks. CI has to pass on Windows, macOS and Linux first.

A published release and its tag can't be changed, moved or used again. Only its text and whether it is a prerelease or the latest version can change. So a version that turns out broken needs a new number.

1. Push a branch, open a pull request and wait for CI. It also runs the branch's installers with the current release.
2. Tag that commit: `git tag -m v1.2.3 v1.2.3`, then push the tag. CI builds, publishes a prerelease with `checksums.txt`, and installs that version on all three systems. If that works, the `promote` job makes it the latest version. Until then, nobody gets it from the installers or `geminipc update`. A tag such as `v1.2.3-rc.1` stays a prerelease.
3. If a job failed, the version before is still the latest one.
   - For a network problem, choose "Re-run failed jobs". Don't run all jobs again, because the release exists already.
   - For a real problem, leave the prerelease alone, fix it and tag the next version. Never promote it by hand to get around a failed installer job.
   - If only `promote` failed, read its message. Unless a newer version is out, check the installer jobs, then run `gh release edit v1.2.3 --prerelease=false --latest`.
4. Wait until every job of the tag has passed. Check without signing in that `releases/latest` leads to the new version, that `releases/latest/download/checksums.txt` lists all five programs and that each one downloads.
5. Fast-forward `main`. People install with the scripts on `main`, so they must not expect files that no release has yet.
6. Run `geminipc update` from the previous version, then try sign-in, a command, a file edit and undo with Gemini. Tell the user which of these you did not do.

## Not planned

Serving local web apps through the tunnel (they would share an origin with sign-in and links), typing into running commands, and a remote control page. The paired phone only answers questions: it can't start anything, and the link in its notification must never be enough to answer. Ask before starting any of these.
