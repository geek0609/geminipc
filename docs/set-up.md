# Set up

Install or update geminipc, and choose how Gemini reaches your computer.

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
2. Run `geminipc` and [connect Gemini](README.md#connect).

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
