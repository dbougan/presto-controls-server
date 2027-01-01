# presto-controls-server

The server for phones with the lights and music screens
(`presto-os` with `presto-controls`). It has its own admin page.

- **Phones join** by asking; an admin compares the ID on the phone's screen
  and approves. The phone then has its own certificate, renewed by itself.
- **Status** every 30 s over one lasting connection, with alerts by email or
  webhook (offline, on battery, hot, crashes, certificate ending).
- **Settings**: home page title.
- **Favorites**: the playlists on a phone's Music screen, up to 30. People change
  them on the phone, admins on the page; every change is in the change log.
- **Lights** through Home Assistant. Its token stays here; a phone can only
  control the one room set for it.
- **Spotify sign-in** happens in the admin's browser. The result goes
  straight to the phone and isn't stored here.
- **System updates**: upload an OTA zip, then choose the phone. The phone
  checks the signature itself.

| Folder | What |
|---|---|
| `cmd/presto-controls-server` | start-up, configuration, admin commands |
| `internal/api`, `internal/hub` | what the phones talk to |
| `internal/web`, `internal/ops` | the admin page and what its buttons do |
| `internal/lights` | Home Assistant, rooms and presets |
| `internal/favorites` | the list of playlists and its changes |
| `internal/alerts` | when to warn, and how |
| `internal/store` | SQLite |
| `deploy` | systemd unit, example configuration, install script |

It uses `presto-shared` from the folder next to it.

## Admin page

Devices, Updates, Activity and Server are the main pages. Every phone has an
overview and `/device/ID/settings`, with `?tab=lights` and `?tab=music` for the
other tabs; old links to `#lights` and `#favorites` still work. The phone shown
beside the settings is a sample: it changes while you edit, and controls nothing.

All of it is in the program: templates in `internal/web/pages`, one stylesheet,
small scripts, the [Inter](internal/web/fonts/OFL.txt) font and
[Lucide](internal/web/icons/LICENSE.txt) icons. Nothing is loaded from elsewhere, and the pages
allow no inline styles or scripts. Without JavaScript everything but the
Spotify sign-in works; light presets are then edited as text.

To look at the pages with made-up phones, and nothing real behind them:

```bash
scripts/fixture-server.sh               # https://127.0.0.1:9443, Derek / fixture password
```

## Test server

For development phones only, at <https://127.0.0.1:8443> on the build PC:

```bash
scripts/test-server.sh run              # start; log in presto-dev/controls/server.log
scripts/test-server.sh admin-add NAME   # a login for the admin page
scripts/test-server.sh requests         # other admin commands: help
../aosp/vendor/presto-os/scripts/dev-server.sh SERIAL   # connect the phone, after every restart
```

It uses the development certificates in `presto-dev/pki`, which
only development builds trust.

## Spotify

Every installation needs a Spotify app of its own, made in Spotify's developer
dashboard, with the Web API and the Web Playback SDK. In the app, add the
redirect address `https://SERVER/music/callback`, with the server's address as
it is in the admin's browser (test server: `https://127.0.0.1:8443/music/callback`).
Put the app's client ID in `presto-site/site.conf`: `deploy/deploy.sh` adds it to a
configuration that has none. Or set `spotify_client_id` in the configuration
yourself and restart the server. The client secret isn't used. Without an ID the server runs, but
no phone can sign in to Spotify.

The Spotify part is for personal, non-commercial use only: Spotify's
[developer terms](https://developer.spotify.com/terms) and
[policy](https://developer.spotify.com/policy) apply to your app.

"Sign out of Spotify", on a phone's Music tab under Manage, stops the music and removes the sign-in from
the phone, which must be online. The server holds no copy of it.

## Install

In a container with a user `presto-controls` and `/srv/presto-controls/{bin,data,pki}`:
certificates from `presto-pki` (in `presto-shared`) in `pki`, the
example configuration as `data/config.json`, then:

```bash
CT=<number> deploy/deploy.sh --unit
```

That script is for a container on a Proxmox host (`PVE=NAME`, default `pve`).
Anywhere else, `scripts/build.sh` makes `out/presto-controls-server`; install it
and `deploy/presto-controls-server.service` by hand.

`pki/enroll-ca.key` decides who counts as an approved phone. The root key
never goes on the server.

## Room controls

The first three presets and first three favorite playlists are shortcuts on Home.
The default presets are Bright (4000 K, 100%), Relax (2700 K, 40%),
Nightlight (2000 K, 5%) and Party (magenta, orange, teal and purple, 70%).
They apply to every phone without a list of its own. An exact copy of the
former five defaults (Bright, Warm, Cozy, Party, Christmas) counts as none.

On the phone's Lights tab, select an optional Home Assistant script
for Adaptive. It runs via script.turn_on without arguments. Choose a script
that restores automatic control for just that room. The phone can ask for
Adaptive but cannot provide a script ID. Last used is remembered by the phone.

The server shares one Home Assistant WebSocket subscription to state_changed.
It sends a lights.state snapshot on the existing channel to each connected
phone assigned to that room. Only the same fields as a lights GET are sent.
Allow /api/websocket through the Home Assistant reverse proxy. REST remains
available when subscriptions fail. Upgrade the server before the controls app.

## License

Released into the public domain under the Unlicense: see `LICENSE`. The font
(SIL Open Font License) and the icons (ISC) keep their own licenses, in their folders.
