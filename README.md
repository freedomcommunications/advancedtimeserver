# Advanced Time Server

*Short name / commands: `advntp` (server `advntpd`, client `advntp-client`).*

Normal NTP gives time to anyone who asks. **Advanced Time Server only answers devices you have approved.**

- **Server (`advntpd`)** runs on Ubuntu Server (headless). It serves NTP on UDP 123 and web pages on HTTPS 8443:
  - `/` public clock page (live time, how far off your device is, current source)
  - `/admin` login-protected pages, opened from any browser:
    - **Dashboard:** every client's clock, offset, last sync, and whether it's **alive**
    - **Clients:** approvals, keys, master keys, blocked clients and MAC addresses
    - **GPS:** receiver choice, fix and accuracy, PPS timing, sky view and satellite list
    - **Settings:** time source (internet, optional GPS), registration, admin users, updates
- **Clients:** a desktop app for Windows, Mac and Linux, and the `advntp-client` command for headless Linux. A device registers, waits for your approval, then gets signed time and can keep the computer's clock set.
- **Relay (`advntp-relay`)** for headless Linux: registers with its own key like a client, then serves plain NTP to printers, wall clocks and other devices on its local network that can't use keys.
- **Time sources:** internet NTP servers, GPS via `gpsd` (PPS supported), or the local clock, with optional GPS → internet fallback.

**Contents:** [Install the server](#install-the-server-ubuntu-server) · [Add clients](#add-clients) · [Headless Linux](#headless-linux-servers-raspberry-pi-no-screen) · [Android](#android-phone) · [Relay for printers and clocks](#relay-for-printers-clocks-and-other-devices) · [Updating](#updating-the-server) · [Updating clients](#updating-clients-from-the-server) · [GPS](#gps) · [Useful commands](#useful-commands) · [How registration and keys work](#how-registration-and-keys-work) · [Security notes](#security-notes) · [Build from source](#build-from-source)

---

## Install the server (Ubuntu Server)

On the server, logged in as your normal user (not root):

```bash
sudo apt update && sudo apt install -y git
mkdir advanced-time-server
cd advanced-time-server
git clone https://github.com/freedomcommunications/advancedtimeserver.git .
sudo ./install.sh
```

The repo is private, so `git clone` asks for your GitHub username and a **personal access token** as the password (GitHub doesn't take your account password here). Make one on GitHub under *Settings → Developer settings → Personal access tokens → Fine-grained tokens*, limited to this repository with **Contents: Read-only** access. To save the login so `sudo advntp-update` and `install-client.sh` don't ask every time, run this once (it's stored in `~/.git-credentials`, readable only by you):

```bash
git config --global credential.helper store
```

`install.sh` does everything:

- **Dependencies:** installs `gpsd`, `gpsd-clients`, `gpsd-tools`, `pps-tools`, `setserial`, `ufw` and `ca-certificates`, sets gpsd to read the GPS all the time (`-n`) and find USB receivers by itself, loads the PPS serial driver (`pps_ldisc`), and Go 1.24+ (from go.dev into `/usr/local/go`) if it's missing.
- **Conflicts:** stops `ntp`/`ntpsec`/`openntpd`. If chrony is installed, it becomes client-only (`port 0`), so it still keeps the server's own clock but frees port 123. It stops if the web port is taken.
- **Service:** installs `/usr/local/bin/advntpd`, a locked-down `advntp` system user, and a systemd service that starts at boot.
- **Admin user:** asks for a username and password, or makes a strong one and prints it.
- **Web updates:** installs the root job that applies signed updates uploaded on Settings → Updates.
- **Firewall:** opens 123/udp and 8443/tcp. If ufw is off, it offers to turn it on, after allowing your SSH port so you can't lock yourself out.
- **Check:** starts the service, confirms both ports are listening, and prints the admin URL, login and certificate fingerprint.

Then open `https://SERVER-IP:8443/admin` (accept the certificate warning), go to **Settings → Time source**, and pick **Internet** or **GPS**.

Options: `--yes` (no questions), `--web-port 9443`, `--uninstall` (also undoes its chrony, firewall and service changes), `--uninstall --purge` (also deletes all clients and keys). Everything it did is logged in `/var/log/advntp-install.log`.

**No git on the server?** Download `install-server-X.Y.Z.tar.gz` from the [Releases page](https://github.com/freedomcommunications/advancedtimeserver/releases), copy it to the server and run `tar xzf install-server-X.Y.Z.tar.gz && cd advntp-server-vX.Y.Z && sudo ./install.sh`. That copy updates from the web page, not with `advntp-update`.

---

## Add clients

The client app is called **Advanced Time Client**. Download its installers from the newest release on the [Releases page](https://github.com/freedomcommunications/advancedtimeserver/releases). Every client registers the same way: enter the **server** (IP or name) and a **device name**, confirm the server's certificate fingerprint, then type an **admin or installer login**. The device shows **Registration pending** until you click **Approve** on the server's **Clients** page. Then its key is sent and it shows **Registration successful**. If you block it, it shows **Registration blocked** and deletes its key.

**24-hour clocks:** tick **Show clients' clocks in 24-hour (military) time** under **Settings → Time source** and every client switches its computer's clock display within a minute:

- **Windows** (system time client): the taskbar clock for every user, new users and the sign-in screen. People who are signed in see it after signing out and back in.
- **Linux desktops** (system time client): the GNOME top-bar clock for every user, locked so it can't be changed locally. Headless machines have no clock on screen.
- **Mac:** the menu-bar clock and apps for the signed-in user.
- **Android:** only the app (Android doesn't let apps change the phone's format).

Clients re-check every minute and switch it back if someone changes it. Turning the setting off, or uninstalling the client, puts each computer back the way it was.

**Updates:** after the first install, Linux and Windows clients can be updated and rebooted from the server's website. See [Updating clients from the server](#updating-clients-from-the-server).

**Keeping the clock in spec:** once a client is the system time client, it keeps the clock within about **±1 ms** of the server on a wired network (a few ms on Wi-Fi). Small differences are corrected gradually by speeding the clock up or slowing it down slightly, never by jumping it, and the client learns how fast that machine's clock drifts (saved, so a restart starts right). Only a big difference (over 128 ms, or over 25 ms right after starting) is corrected in one step. The Dashboard shows each client's current offset.

### Windows 10/11 (x64 or ARM64)

Run `Advanced-Time-Client-Setup-1.1.0.exe` (from the Releases page). SmartScreen says "unknown publisher" because the app isn't signed: click *More info → Run anyway*. Register in the app. Once registration is successful, **Install as system time client** replaces Windows Time (a startup task running as SYSTEM). Windows Time is then locked out completely: the service is stopped and set to Disabled, its automatic start triggers are removed, it's set not to sync (`NoSync`, NTP client off), the Windows *Time Synchronization* scheduled tasks are disabled, and Hyper-V time sync is turned off if present. The client re-checks this every minute and turns it off again if something (e.g. *Settings → Set time automatically* or *Sync now*) switched it back on; the Dashboard then shows *“Windows Time had been switched back on — turned it off again”*. Uninstalling puts Windows Time back the way it was. (In a Parallels/VMware VM, also turn off the host's time sync in the VM settings.)

### Mac (Intel or Apple Silicon)

Unzip `Advanced-Time-Client-1.1.0.zip` (from the Releases page) and drag **Advanced Time Client.app** to Applications. The app isn't signed, so run this once in Terminal before opening it:

```bash
xattr -cr "/Applications/Advanced Time Client.app" && codesign --force --deep --sign - "/Applications/Advanced Time Client.app"
```

Register in the app. Once registration is successful, **Install as system time client** (asks for your Mac password) makes it this Mac's time client, like on Windows and Linux:

- It runs as a background service that starts at boot, even before anyone signs in, and keeps running when the app is closed.
- Apple's **Set time and date automatically** is switched off so it can't fight it. The client re-checks this every minute and switches it off again if someone turns it back on; the Dashboard then shows a note.
- It can be updated and rebooted from the server's website, like Windows and Linux clients.
- Removing it from the app puts Apple's setting back the way it was.

Without installing it, the app only shows authenticated time; **Set Mac clock now…** corrects the clock once (asks for your password).

### Linux with a desktop (Debian/Ubuntu family, 64-bit)

```bash
chmod +x advanced-time-client-1.1.0.run
sudo ./advanced-time-client-1.1.0.run
```

(in `release/Linux`) Choose **1) Desktop app**.

Open **Advanced Time Client** from the applications menu and register. Once registration is successful, **Install as system time client** in the app makes it the only thing that sets the clock: systemd-timesyncd, chrony, ntpd, ntpsec and openntpd are stopped, disabled and *masked* (blocked, so `timedatectl set-ntp true`, a package upgrade or another service can't start them). The client re-checks every minute and blocks them again if someone unmasked one; the Dashboard then shows a note for an hour. Uninstalling unblocks them and turns back on the ones that were on before. The headless install does the same.

### Headless Linux (servers, Raspberry Pi, no screen)

Works on any distro with systemd, on x86-64, ARM64 and 32-bit ARM. The machine must be able to reach the time server on UDP 123 and TCP 8443.

On the headless machine, logged in as your normal user (not root):

```bash
sudo apt update && sudo apt install -y git
mkdir advanced-time-server
cd advanced-time-server
git clone https://github.com/freedomcommunications/advancedtimeserver.git .
sudo ./install-client.sh
```

`git clone` asks for your GitHub login (username + access token), the same as on the server. `install-client.sh` then downloads the newest Linux client from the GitHub Releases page, using that same saved login (or it asks for the token).

From there it's guided; you only answer questions, no more commands:

1. **Desktop or headless:** press Enter for headless (the default when there's no screen).
2. **Time server address:** your server's IP or name.
3. **Name for this machine:** press Enter to use its hostname.
4. **Trust this server?** Type `y` if the fingerprint matches the one the server installer printed.
5. **Admin username and password** (or an installer login).
6. It waits while you click **Approve** on the server's admin page → **Clients**, then carries on by itself.
7. **Make this machine's clock follow the time server?** Press Enter for yes. It replaces systemd-timesyncd/chrony and starts at boot.

That's it. The machine shows up on the server's Dashboard. Check it any time with `sudo advntp-client query`.

**Updating the client later** (after you publish a new release on GitHub):

```bash
cd advanced-time-server
git pull
sudo ./install-client.sh
```

It always installs the newest release from GitHub, keeps the registration and restarts the client with the new version. (Linux clients set up as the system time client can also be updated from the server's website.)

<details>
<summary>No git on that machine? Copy just the installer from your Mac</summary>

On your Mac, in the project folder (replace `USER` and `MACHINE-IP` with your login and that machine's address):

```bash
scp release/Linux/advanced-time-client-1.1.0.run USER@MACHINE-IP:~/
```

Then on the headless machine:

```bash
chmod +x advanced-time-client-1.1.0.run
sudo ./advanced-time-client-1.1.0.run
```

It asks the same questions as above.
</details>

Other commands: `sudo advntp-client status`, `sync` (set the clock once), `set-server -server NEWIP` (the server moved; the key stays the same), `forget` (delete the registration), `uninstall-service` (gives time-keeping back to the OS).

### Android (phone)

`release/Android/Advanced-Time-Client-1.0.5.apk`, for Android 10 or newer. Copy it to the phone and open it; Android asks once to allow installing apps from that source (Files, Chrome, etc.).

- **Register** works like the other clients: server address, device name (the phone's name), confirm the certificate fingerprint, admin or installer login, then **Approve** on the Clients page. The phone then shows **signed server time** (AES-256-CMAC, same keys and check-ins as the other clients) and appears on the Dashboard while the app is open. Android doesn't let apps set the clock, so the phone only shows the time.
- **Admin** (bottom of the screen, or **Admin only** on the first screen to skip registering): opens the server's admin pages in the app after the normal admin login: approve or block clients, new keys, master keys, push client updates, settings. The app only accepts your server's own certificate (the fingerprint you trusted); anything else is refused.
- **Over a VPN:** it works on any connection that can reach the server (UDP 123 and TCP 8443), e.g. your WireGuard/OpenVPN to home. If your VPN app only tunnels selected apps, add **Advanced Time Client** to that list. Using the server's IP address (e.g. `10.10.0.200`) is the most reliable; names work too.
- **Building the APK** (on your Mac): `cd android && ./build-apk.sh`. It installs Java 17 and Google's Android SDK with Homebrew if they're missing (asks first; or uses Android Studio's), builds, signs with the key in `release/signing/android/` and puts the APK in `release/Android/`. Keep that key: an update only installs over the app if it's signed with the same key. You can also open `android/` in Android Studio (run `./sync-assets.sh` first after changing `desktop/renderer`).

The Android app runs the same `advntp-client` time engine as the other clients (built for Android's processors and shipped inside the APK) with the same screens as the desktop app.

### Relay for printers, clocks and other devices

Printers, wall clocks, cameras and similar devices can only do plain NTP; they can't use keys. **Advanced Time Relay** is a separate program for a headless Linux machine (a Raspberry Pi is ideal) on the same network as those devices:

- It **registers with its own key** and only works after you **Approve** it on the server, like any client.
- It keeps its own clock with that key (it takes over the machine's clock, like the system time client).
- It answers plain NTP on port 123 **only to devices on its own local network(s)**; requests from anywhere else are ignored. If its own clock isn't synced, it tells devices so, and they won't use it.
- It shows on the Dashboard as **relay**, with how many devices it served in the last 24 hours and how many requests it answered.
- **Choose which networks it serves:** click **networks…** in its row on the Dashboard and tick only the ones it should answer (for example just the printers' and clocks' VLAN). Requests from its other networks are then ignored, and if `ufw` is on, port 123 is closed to them too. The choice is kept on the relay, so it applies from the moment it starts. Nothing ticked = all its networks.
- A machine is either a client or a relay, not both.

On the relay machine, logged in as your normal user:

```bash
sudo apt update && sudo apt install -y git
mkdir advanced-time-server
cd advanced-time-server
git clone https://github.com/freedomcommunications/advancedtimeserver.git .
sudo ./install-relay.sh
```

It downloads the newest relay installer from the Releases page and walks you through it: time server address, a name (default `<hostname>-relay`), an admin or installer login, then **Approve** it on the server. If `ufw` is on, it opens port 123/udp for its local networks. (No git? Copy `advanced-time-relay-X.Y.Z.run` from the release to the machine and run `sudo ./advanced-time-relay-X.Y.Z.run`.)

Then set each device's NTP / time server to the **relay's IP address**. Updates: run `sudo ./install-relay.sh` again, or push them from the server like other Linux clients. Remove it with `sudo advntp-relay uninstall-service`.

### chrony / ntpd / routers

For devices that can't run the app: Admin → Clients → **Add device by hand** (AES-256-CMAC is the default). It shows a config to paste in:

```
# /etc/chrony/chrony.keys
2731548839 AES256 HEX:9f2c…
# /etc/chrony/chrony.conf
keyfile /etc/chrony/chrony.keys
server 192.168.1.10 iburst key 2731548839
```

AES-256-CMAC needs chrony 4 or later (tested with chrony 4.5). SHA1 is available for old gear and is marked *weak*. For these devices you copy new keys over yourself.

### Registration settings (Settings → Registration)

- **Allow clients to register:** turn off to refuse all new requests.
- **Approve automatically:** skips the Approve click. The login typed into the client is then the only check.
- **Admin users:** give helpers their own login. The **installer** role can only register clients and can't open the admin pages.

---

## Updating the server

### With git

After you push changes to GitHub, on the server:

```bash
sudo advntp-update --check   # lists new commits, if any
sudo advntp-update           # git pull + rebuild + restart
```

Clients, keys, settings, logins and firewall stay as they are. The version (from `git describe`, e.g. `v1.0.7` or `v1.0.7-3-gabc123`) shows next to the title on the admin page; tag releases with `git tag -a v1.0.8 -m "…" && git push --tags`. If files were edited directly on the server, `advntp-update` refuses to run until you commit or `git stash` them. To roll back: `git checkout v1.0.0` in the clone, then `sudo ./install.sh`.

### From the web page (Settings → Server updates)

Click **📁 Choose update file…**, pick `server-update-X.Y.Z.advntp` (from the release on GitHub, or `release/Server` on your Mac), then **Install update**. The server checks the file is **signed with your release key** (Ed25519) and newer than what's running, installs it through a root job (which checks the signature again), and restarts. **If the new version doesn't stay running, the previous one is put back automatically.** It reboots if the update was built with `ADVNTP_REBOOT=1`. You'll need to log in again afterwards.

**Making a release (GitHub does it):** on github.com open **Actions → Release → Run workflow**, type the version (e.g. `v1.2.0`) and, if you like, what changed, then **Run workflow**. GitHub tags the newest commit, builds the server, the Windows, Mac and Linux installers, the relay and the signed update files (about 15–20 minutes), and publishes them on the **Releases** page with a guide to which file goes where. You don't change any version numbers in the code first: the version comes from the tag. Pushing a tag (e.g. from GitHub Desktop) or drafting a release with a new tag does the same. If a build fails, run it again with the same version. The steps it runs are in `ci/release.sh`; you can run them yourself on Linux with `bash ci/release.sh v1.2.0` (needs the key in `release/signing/`). The Android app isn't built there (`android/build-apk.sh` on a Mac).

**The release key** signs every server and client update, and your servers only accept updates signed with it. It is **not** in the repo: GitHub keeps a copy as the secret **ADVNTP_SIGNING_KEY** (repo **Settings → Secrets and variables → Actions → New repository secret**, value = the contents of `release/signing/advntp-update-signing.key`). Keep your own backup of `release/signing/` (it also holds the Android app's signing key), and never put it anywhere public: anyone with it can make updates your servers will accept. If it's lost or leaked: run `go run ./cmd/advntp-release keygen -out release/signing/advntp-update-signing.key`, commit the new `internal/update/signing.pub`, replace the secret, and update each server once with `advntp-update`.

Older installs (ntpauth, Advanced NTP Service) are moved over automatically by the new installers, keeping clients, keys and settings.

---

## Updating clients from the server

Linux and Windows clients installed as the **system time client** (version 1.0.2 or later), Macs installed as the system time client (1.1.0 or later), and relays can be updated from the website. Clients on 1.0.1 or older need one update by hand first: `git pull` + `sudo ./install-client.sh` on Linux, the new setup on Windows.

1. **Settings → Client updates:** choose `client-update-X.Y.Z.advntp` (in `release/Server`) and click **Upload**. The server checks it was signed with your release key.
2. **Clients page:** tick the clients and click **Update selected…**. Type the **login of those computers**: an administrator account (Linux: a user in the `sudo` group; Windows: an Administrators account, its password not a PIN; Mac: an administrator account). Click **Update**.
3. Within a minute each client picks up the job. It checks that login against its **own** accounts, downloads the update, checks the release signature itself, test-runs the new program, swaps it in (the old one is kept as `advntp-client.old`) and restarts. The **Version / updates** column shows *updating…*, then **updated vA → vB** with **reboot needed**, or **update failed** with the reason (for example a wrong password).
4. Tick the updated clients and click **Reboot selected…**. Each one reboots within a minute; *reboot needed* clears when it's back.

The login is sent to each client encrypted with that client's own key and is never stored on the server. A client that's offline picks up its update when it comes back, for up to 2 hours. Clients that only run the app (not as the system time client) are updated by hand and show *updates by hand*.

## Offset history and alerts

**History:** the server keeps the last 24 hours of every client's offset, and of its own correction to its time source. The Dashboard shows a small graph per client in **Last 24 hours**; click it for a larger chart (1, 6 or 24 hours) with the typical and worst offset. **History** under the server's clock shows the server's own. It survives a server restart.

**Alerts:** **Settings → Alerts** sends a notification when something needs you, on your phone, by email, or both:

- **Phone push:** install the free **ntfy** app (iPhone or Android), click **New topic** to get a random topic address, subscribe to that topic in the app, then **Save alerts** and **Send a test**. Anyone who knows the topic name can read the messages, so keep the random one. You can also use your own ntfy server, with an access token.
- **Email:** your mail server (port 587 or 465), login and the addresses to send to. For Gmail or Outlook use an **app password**. The password is never shown again, and it's never sent over an unencrypted connection.
- **What triggers an alert** (each one can be turned off, and the limits changed): a client stops checking in (default 10 minutes), a client's clock is off by more than a limit (default 100 ms, held for 2 minutes), the server isn't synchronized (5 minutes), the GPS has no fix while it's the time source (5 minutes), a new client asks to register, a relay can't serve time.
- Each problem sends one message, plus one when it's **back to normal** (optional). Problems also show at the top of the Dashboard, and **Recent alerts** in Settings lists what was sent and whether it got through.

## GPS

Everything GPS needs is installed by the server installer (or by the 1.0.7 server update). Plug the GPS into the server, then in **Settings → Time source**:

1. Click **↻ Refresh** next to **GPS receiver**. The dropdown shows **None — don't use GPS** and every GPS found, USB units by name (e.g. *u-blox GNSS receiver*).
2. Pick your GPS (or **None** to go back to internet time) and click **Save time settings**. The server points gpsd at that receiver, restarts it and switches to GPS time.
3. Optional, under **More GPS settings**: a PPS device if your GPS has a pulse-per-second wire, delay correction, and the internet fallback.

The same dropdown is on the **GPS** tab (**Use this**). That tab also shows everything about the receiver: fix and how long it's been held, satellites used and seen, position accuracy (HDOP/PDOP, ± metres), PPS pulses, offset and jitter, the serial (NMEA) offset, holdover, a sky view of where each satellite is, and a satellite list with signal strengths. The Dashboard keeps a short GPS summary. You can also check the fix with `cgps` on the server.

- **With PPS:** microsecond accuracy, stratum 1, ref `PPS`.
- **Without PPS (USB GPS only):** around ±10–100 ms from serial delay; trim it with *latency correction*.
- Tick **fall back to internet** so clients still get time when the GPS loses its fix.

---

## Useful commands

```bash
sudo systemctl status advntpd          # is the server running?
sudo journalctl -u advntpd -f          # live server log
# forgot the admin password:
sudo systemctl stop advntpd
sudo -u advntp advntpd set-admin -data /var/lib/advntp
sudo systemctl start advntpd
```

**Back up `/var/lib/advntp/state.json`.** It holds the master keys; losing it means every device must register again.

---

## How registration and keys work

1. **Register.** The device sends the admin/installer login once, with a one-time public key (X25519), over the pinned HTTPS connection. The login is never stored.
2. **The server answers pending, blocked or successful**, and the device keeps asking until it changes. The key is generated when you click **Approve** and arrives **encrypted to that device only** (X25519 + HKDF + AES-256-GCM).
3. **Every time request is signed** with the device's key using **AES-256-CMAC** (RFC 8573). Unsigned requests, unknown or stopped keys, and bad signatures are dropped (or answered with a Kiss-o'-Death, if you choose).

**The keys:**

- Each device's key is **256 bits, unique, and derived from a master key** with HKDF-SHA256. The server stores only master keys.
- **New key for a device** (Clients page): sent encrypted under the current key at the device's next **check-in** (every minute; signed, timestamped, replays rejected). **The old key keeps working until the device uses the new one.** Tick *stop their current keys immediately* only if a key might be stolen; app devices then have to register again.
- **New master key:** doesn't affect anyone. *Move devices to active master* gives them new keys from it. *Retire* erases an old master for good, and devices still on it stop working.
- **Block** stops all of a device's keys at once and **blocks its MAC addresses**, so it can't register again until you click **Unblock**.
- A client can only become the computer's **system time client** after its registration is successful.

The desktop app is a window on top of the `advntp-client` **agent**. When installed as the system time client, the agent runs at boot and keeps the clock with the app closed; the app finds it on `127.0.0.1:47123` using the token in `C:\ProgramData\advntp\agent.token` or `/etc/advntp/agent.token`. Otherwise the app runs its own agent while open.

---

## Security notes

- **Device keys:** 256-bit, derived per device from a 256-bit master key (HKDF-SHA256). NTP packets use AES-256-CMAC (RFC 8573), compatible with chrony.
- **Key delivery:** first key sealed to a one-time X25519 key made on the device; new keys sealed under the current key (AES-256-GCM). Keys are never sent in the clear, even inside TLS, and app devices' keys are never shown on the admin page.
- **Logins** are checked with PBKDF2-SHA256 (600k rounds). Failed logins are limited to 5 per 10 min per IP, for both registration and the admin page. Installers can only register clients; deleting a user or changing a password logs that user out everywhere.
- **Check-ins** are HMAC-SHA256-signed with a timestamp (±5 min) and nonce, and the server's reply is signed too. "Blocked" is only acted on when verified.
- **Master keys** live only in `/var/lib/advntp/state.json` (mode 0600, service user only). Retiring a master erases it.
- **TLS:** self-signed certificate, pinned by fingerprint on every client (TLS 1.2+).
- **Admin web:** HttpOnly + SameSite=Strict cookies, CSRF header check, CSP and anti-framing headers. Sessions are kept in memory, so a restart logs everyone out.
- **NTP:** each IP is rate-limited (burst 8, 2/s), so the server can't be used for amplification.
- **MAC blocking** stops a blocked machine simply registering again. A MAC can be faked, but registering still needs a login.
- **Web updates** must be signed with your release key (checked by the web process **and** the root updater). Older versions are refused and a version that won't start is rolled back. The web process never runs as root.
- **Pushed client updates** must be signed with your release key (checked by the server and again by each client). The computer login typed for an update is sent to each client sealed with that client's own key (AES-256-GCM), checked by the client against its own accounts (must be an administrator), and never stored. Only a client with an open job can download the update file, and update/reboot commands arrive in the server's signed check-in reply.
- **Not covered:** root on the server can read the master keys, and admin on a device can read that device's key. Keep both secure. NTS (RFC 8915) isn't implemented.

---

## Build from source

Needs Go 1.24+. No other dependencies.

```bash
./build.sh            # server + CLI into ./bin, dist/advntp-server-<ver>.tar.gz, signed server + client update files
desktop/build-all.sh  # Windows setup (x64+ARM64), Mac universal zip, Linux .run (needs Node, makensis, lipo)
./make-release.sh     # copy it all into release/ (Server, Windows, Mac, Linux)
go run ./cmd/advntpd -data ./dev -ntp :12300 -web :8443   # dev run, no root needed
```

**Working on it from your Mac:** edit, `git commit`, `git push`, then `sudo advntp-update` on the server. Rebuild the client installers with `desktop/build-all.sh` when the client changes.

### Code map

```
cmd/advntpd/            server entry point, flags, set-admin, root updater
cmd/advntp-client/      client CLI + background agent + install-service per OS
cmd/advntp-release/     release tool: keygen, pack, verify update files
desktop/                Electron app, Windows NSIS script, Mac/Linux packaging, build-all.sh
android/                Android app (Java + the shared screens + advntp-client as its time engine), build-apk.sh
deploy/                 install-server.sh, systemd units
internal/ntp/           NTP packets, AES-CMAC / SHA1 MACs, query()
internal/server/        UDP responder: key check, rate limit, rejected log, stats
internal/timesource/    internet / GPS (gpsd) / local sources, filtering, holdover
internal/keys/          key derivation, sealed key delivery, signed check-ins
internal/store/         JSON state: users, master keys, devices, settings
internal/update/        signed update files (.advntp)
internal/web/           HTTP API + embedded pages, sessions, self-signed TLS
```

Ideas that fit this design: client groups/tags, per-client allowed IP ranges, key expiry dates, NTS for modern chrony, email/push notification on new registration requests, Prometheus metrics, PTP output.
