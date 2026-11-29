---
title: "Connecting Music Services (Spotify & Amazon Music)"
---
This guide explains how to link your Spotify or Amazon Music account to AfterTouch so your speakers can stream music from those services.

> For Spotify, a higher-level mental model of how the integration works —
> Spotify Connect vs. AfterTouch's OAuth-intercept path, the
> `streamingoauth.bose.com` DNS gotcha, and the token lifecycle — is in
> [docs/concepts/spotify-overview.md](../concepts/spotify-overview.md).
> Read that if priming or playback isn't behaving as you'd expect.

---

> **The Local Account tab requires a login.** Authorizing a Spotify or
> Amazon account (Step 3 below) happens on the **Local Account** tab, which
> is protected by AfterTouch's Management API login (HTTP Basic Auth).
> Unless you've changed it, the default is username `admin`, password
> `change_me!` — see
> [Configuration Options](SOUNDTOUCH-SERVICE.md#configuration-options) for
> how to set your own (`MGMT_USERNAME` / `MGMT_PASSWORD`). Your browser will
> prompt for this the first time you open a protected page or click a
> management action — if nothing happens, try reloading the page.

## How it works

Connecting a music service happens in three separate steps, each done once:

1. **Register a developer app** with Spotify or Amazon (one-time setup by the person running AfterTouch).
2. **Authorize your personal account** so AfterTouch can access your music library.
3. **Prime your speaker** so the speaker itself learns about the source.

Each step is described below. If someone else is hosting AfterTouch for you, step 1 may already be done — ask them.

---

## Who registers the developer app?

The developer app is what allows AfterTouch to talk to Spotify's or Amazon's servers on behalf of users. It requires registering an account on a developer portal.

**If you run AfterTouch for yourself only:** You register one app and use it yourself.

**If you run AfterTouch for a group** (e.g., your household): You register one app, configure it in AfterTouch, and everyone who uses your AfterTouch instance shares it. They never see your app credentials — those stay on your server. However, they do need to trust you, since their music account tokens are stored by your AfterTouch installation.

**If you don't trust the AfterTouch operator:** Run your own AfterTouch instance and register your own app. That way everything stays under your control.

---

## Before you start: the speaker needs a second host name {#oauth-host-name}

When a Spotify or Amazon Music preset is pressed, the speaker fetches an access token from AfterTouch on its own. It doesn't use the AfterTouch address it was migrated to for that. Instead, it builds a second host name by adding `oauth` to the first part of that address:

| Speaker migrated to | Speaker fetches tokens from |
|---------------------|-----------------------------|
| `http://bose.local:8000` | `http://boseoauth.local:8000` |
| `https://aftertouch.lan` | `https://aftertouchoauth.lan` |
| `http://soundtouch.fritz.box:8000` | `http://soundtouchoauth.fritz.box:8000` |

**This second name must resolve to the same machine as AfterTouch.** If it doesn't, presets and playback still look fine in the app and in AfterTouch, but a Spotify or Amazon Music preset doesn't play. The speaker's log (`logread`, over SSH) then shows a line like this, where CURL error 6 means "host name not found":

```
URL Fetch ('http://boseoauth.local:8000/oauth/device/.../token/cs3') failed with CURL ErrorCode 6
```

(`cs3` is Spotify, `cs1` is Amazon Music.)

**The AfterTouch address must be a host name, not an IP address.** For `http://192.0.2.100:8000` the speaker would build `192oauth.0.2.100`, which no DNS server can answer. The Health tab warns about this case.

Ways to make the second name resolvable, pick one:

1. **AfterTouch's own DNS server.** With the DNS Discovery Server enabled, AfterTouch derives the `oauth` name from its Target Domain and answers for it automatically. This only helps when the speakers actually use AfterTouch as their DNS server (via your router's DHCP settings, or the `resolv` migration method). Nothing else to do in that case.
2. **A DNS entry in your network.** In your router or local DNS server (Pi-hole, AdGuard Home, OPNsense, ...), add the `oauth` name with the same IP address as the AfterTouch host name. For a FRITZ!Box with AdGuard, see [DNS-FRITZBOX-ADGUARD.md](DNS-FRITZBOX-ADGUARD.md).
3. **An extra mDNS name** (for `.local` names). If the AfterTouch machine announces its `.local` name itself via Avahi (as a Raspberry Pi does), it can announce the `oauth` name too, for example `avahi-publish -a -R boseoauth.local 192.0.2.100` (from the `avahi-utils` package). That command only runs as long as it's running, so start it as a service, for example with a systemd unit:

   ```ini
   # /etc/systemd/system/aftertouch-oauth-alias.service
   [Unit]
   Description=mDNS name boseoauth.local for AfterTouch
   Requires=avahi-daemon.service
   After=avahi-daemon.service network-online.target

   [Service]
   ExecStart=/usr/bin/avahi-publish -a -R boseoauth.local 192.0.2.100
   Restart=on-failure

   [Install]
   WantedBy=multi-user.target
   ```

   then `sudo systemctl enable --now aftertouch-oauth-alias`. Use the machine's fixed LAN address (a DHCP reservation in your router helps here).
4. **The speaker's `/etc/hosts`** (last resort). Over SSH, add a line `192.0.2.100 boseoauth.local` on each speaker. It has to be repeated for every speaker and is lost on a factory reset.

The background, including how AfterTouch's DNS server derives the name, is in [spotify-overview.md](../concepts/spotify-overview.md#the-dns-rewrite--easy-to-miss-breaks-everything).

---

## Spotify

### Step 1: Register a Spotify developer app

1. Go to [developer.spotify.com/dashboard](https://developer.spotify.com/dashboard) and log in with your Spotify account.
2. Click **Create app**.
3. Give it any name and description (e.g., "My AfterTouch").
4. Under **Redirect URIs**, add AfterTouch's **HTTPS** address:
   ```
   https://<your-aftertouch-host>:8443/mgmt/spotify/callback
   ```
   Replace `<your-aftertouch-host>:8443` with the name and HTTPS port of your AfterTouch server, for example `https://aftertouch.local:8443/mgmt/spotify/callback`.

   Spotify refuses plain `http://` redirect URIs and reports `redirect_uri: Insecure`. The only exception is a loopback IP literal such as `http://127.0.0.1:8000/mgmt/spotify/callback`, which works only when the browser runs on the AfterTouch machine itself. `localhost` is not accepted at all. See [Spotify's redirect URI rules](https://developer.spotify.com/documentation/web-api/concepts/redirect_uri).

   Prefer a name that resolves on your LAN over a raw IP address. It survives an address change, and the certificate AfterTouch serves on port 8443 has to match what you type into the browser.
5. Save the app.
6. Open the app's settings and note down the **Client ID** and **Client Secret**.

### Step 2: Enter credentials in AfterTouch

1. Open the AfterTouch web interface and go to the **Settings** tab.
2. Scroll to **Spotify Integration**.
3. Enter your **Client ID**, **Client Secret**, and the **Redirect URI** you registered above, character for character. AfterTouch sends this value to Spotify; the address you opened the web interface with doesn't change it.
4. Click **Save Settings**.

The status should change to **Active**.

### Step 3: Authorize your Spotify account

1. Go to the **Local Account** tab (tab 6).
2. Click **Connect Spotify to this Account**.
3. A Spotify login window opens. Log in and grant permission. Spotify then sends the browser to the HTTPS redirect URI. If the browser doesn't trust AfterTouch's certificate yet, it shows a warning first: import AfterTouch's CA certificate, or accept the warning for this page.
4. When the window closes, your account is linked. You should see your Spotify username appear.

### Step 4: Prime your speaker

After authorizing, each speaker needs to be told about the Spotify source.

1. Go to the **Devices** tab (tab 2).
2. Find your speaker and click **Prime Spotify**.
3. The speaker will now show Spotify as an available source.

Repeat step 4 for each speaker.

---

## Amazon Music

> **Current status: account linking works, streaming does not.**
>
> The OAuth flow and token storage are fully functional. However, the speaker's `AmazonClient` contacts `music-api.amazon.com` directly with the access token and receives a 401. Amazon Music's streaming API requires scopes that are only available to registered Amazon Music partners — a standard Login with Amazon app does not qualify. The infrastructure is in place and will work if those scopes ever become available, but following these steps will not result in working Amazon Music playback today.

### Step 1: Register an Amazon developer app (LWA)

1. Go to [developer.amazon.com/loginwithamazon/console/site/lwa/overview.html](https://developer.amazon.com/loginwithamazon/console/site/lwa/overview.html) and log in with your Amazon account.
2. Click **Create a New Security Profile**.
3. Give it any name and description (e.g., "My AfterTouch").
4. In the security profile's **Web Settings**, add under **Allowed Return URLs**:
   ```
   http://<your-aftertouch-ip>:8000/mgmt/amazon/callback
   ```
   Replace `<your-aftertouch-ip>:8000` with the address of your AfterTouch server.
5. Save and note down the **Client ID** and **Client Secret**.

### Step 2: Enter credentials in AfterTouch

1. Open the AfterTouch web interface and go to the **Settings** tab.
2. Scroll to **Amazon Music Integration**.
3. Enter your **Client ID**, **Client Secret**, and the **Redirect URI** you registered above.
4. Click **Save Settings**.

The status should change to **Active**.

### Step 3: Authorize your Amazon account

1. Go to the **Local Account** tab (tab 6).
2. Click **Connect Amazon Music to this Account**.
3. An Amazon login window opens. Log in and grant permission.
4. When the window closes, your account is linked.

### Step 4: Prime your speaker

1. Go to the **Devices** tab (tab 2).
2. Find your speaker and click **Prime Amazon**.
3. The speaker will now show Amazon Music as an available source.

Repeat step 4 for each speaker.

---

## Troubleshooting

**"Failed to initialize" when clicking Connect:**
The app credentials in Settings are missing or incorrect. Double-check the Client ID, Client Secret, and Redirect URI. The Redirect URI in AfterTouch must exactly match the one registered in the developer portal.

**Spotify shows `redirect_uri: Insecure`:**
The registered Redirect URI uses plain `http://`. Register and enter the HTTPS form from Step 1 instead; see [TROUBLESHOOTING.md](TROUBLESHOOTING.md#spotify-redirect-uri-insecure).

**The login window opens but redirects to an error page:**
The Redirect URI registered with Spotify/Amazon does not match what AfterTouch is sending. Make sure the address (including the port) is identical in both places.

**A Spotify or Amazon Music preset shows its name on the button but doesn't play:**
Check that the speaker can resolve the second, `oauth` host name, see [Before you start: the speaker needs a second host name](#oauth-host-name). The speaker's `logread` shows `CURL ErrorCode 6` for a URL containing `oauth` and `/token/` when it can't.

**The speaker doesn't show the new source after priming:**
Try rebooting the speaker. It may take a minute to update its source list after priming.

**Spotify presets worked for weeks, then stopped (`INVALID_SOURCE`):**
Spotify no longer accepts the stored refresh token. AfterTouch's log shows `Failed to refresh token ... "Refresh token revoked"`. Connect the account again from the **Local Account** tab; no priming is needed afterwards. Details: [TROUBLESHOOTING.md](TROUBLESHOOTING.md#spotify-refresh-token-revoked).

**The login window doesn't open (popup blocked):**
Allow popups from the AfterTouch address in your browser settings, then try again. Alternatively, the status message will show a direct link you can click.
