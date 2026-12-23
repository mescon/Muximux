# Changelog

All notable changes to Muximux are documented in this file.

## [3.7.7] - 2026-12-23

### Security
- **The proxy's content rewriter could turn escaped text into script**
  (GHSA-65r7-gcq8-2fqw, high). For apps with `proxy: true`, the rewriter
  removed or replaced text with patterns that also matched inside text a
  user of the app wrote and the app escaped correctly. That could remove
  the quotation mark that ends an attribute or a script string, so the
  rest of the text became markup or code on the Muximux origin. A user of
  a proxied app could run script as whoever read their text through the
  dashboard, and create an admin account if that reader was a Muximux
  admin. The rewriter now only inserts text: `integrity`, `crossorigin`
  and CSP `http-equiv` attributes are renamed to `data-muximux-*` and not
  removed, webpack's runtime SRI is disabled in place, import maps are no
  longer encoded again, and the interceptor script goes only after the
  document's own `<head>` tag. Thanks to @Misha-N for the report.
- **Gateway sites kept the role and groups from sign-in**
  (GHSA-qh54-82m2-43p9, medium). The gateway gate for `require_auth`
  sites decided from the copy of the role and groups that the session took
  at sign-in. A built-in user who was demoted or removed from a group
  kept access to sites limited by `min_role` or `allowed_groups`, and the
  backend kept receiving the old `X-Muximux-Role`, until the session
  expired. The gate now reads the user record on each request, like the
  dashboard. Thanks to @Yusufbek10 for the report.

### Changed
- **Proxied pages keep the tags the rewriter used to remove** -- a page
  through `proxy: true` now contains `data-muximux-integrity`,
  `data-muximux-crossorigin` and `data-muximux-http-equiv` attributes
  where the proxy used to delete the attribute or the CSP `<meta>` tag.
  Browsers ignore them.
- **Dependencies updated** -- Svelte 5.62.0, Vite 8.4.4, DOMPurify 3.5.2,
  marked 18.4.2, `golang.org/x/crypto` 0.61.0 and `golang.org/x/net`
  0.64.0, which fixes GO-2026-7051.

## [3.7.6] - 2026-12-09

### Fixed
- **Expired Forward Auth session left a dead dashboard** -- when the proxy
  session ended while Muximux was open, the proxy answered the session
  check with a redirect or a 401 and Muximux ignored it. Muximux now
  reloads the page so that the proxy can show its sign-in page, and opens
  the same app again after sign-in. A proxy outage (502, network error)
  still leaves the dashboard open (#585, thanks @Wheemer).

## [3.7.5] - 2026-12-09

### Fixed
- **Back from the first app returns to the overview** -- the first app
  opened from the overview replaced the overview's history entry, so Back
  skipped the overview and could leave Muximux. The startup app and app
  bookmarks still add no extra entry (#576, thanks @Wheemer).
- **No sign-in page behind the dashboard after OIDC** -- starting SSO
  replaces the Muximux login page in the browser history, so Back from the
  overview no longer returns to it (#576, thanks @Wheemer).
- **Back from Settings or Logs returns to the overview** -- opening either
  from the overview had the same problem as the first app.
- **Back no longer reopens Settings or Logs** -- closing either added a
  history entry. It now steps back to the entry below it.
- **The Logs button returns to the open app** -- opening Logs from an app
  dropped the app, so closing Logs showed the overview. Logs now keeps the
  app (or the split view) underneath and returns to it.
- **Overview icons respect Show Icon Background** -- the overview always
  drew the icon background. It now follows the navigation setting and the
  per-app `force_icon_background` override, like the navigation bar
  (#577, thanks @Wheemer).
- **Divergence warning with an unreachable Docker daemon** -- the discovery
  status dropped the divergence counter on a probe that could not reach
  the daemon, so the warning in Settings went away until the next cached
  read.

### Changed
- Dependencies updated, including Svelte 5.60.2, Vite 8.4.2, marked
  18.4.1, DOMPurify 3.5.1, go-oidc 3.22.0 and golang.org/x/crypto 0.60.0.
  The cross-spawn and minimatch updates clear two advisories in build
  tooling; neither package is part of the shipped binary.

## [3.7.4] - 2026-11-24

### Security
- **gorilla/websocket updated for GO-2026-6278** (GHSA-w67g-5rqw-f597) --
  v1.5.3 generated the WebSocket mask key with a weak random number
  generator. Only WebSocket clients create mask keys, and Muximux uses the
  library on the server side only, so the practical impact is low. No
  tagged release has the fix yet, so the module is pinned to a commit on
  its master branch that has it.

### Fixed
- **Docker discovery with Podman** -- a socket owned by group root (the
  default for rootful Podman) failed with `permission denied`, and setting
  `DOCKER_GID=0` did not help. `DOCKER_GID=0` now adds the runtime user to
  the root group, and the entrypoint prints a warning with both fixes when
  it finds such a socket. The Docker Discovery guide has a new Podman
  section (#569).
- **Startup line shows the real group** -- when `PUID` names a user that
  already exists in the image, the entrypoint printed the `PGID` group
  instead of the group the process runs with, and compared the socket
  group with the wrong one.

### Changed
- Dependencies updated, including DOMPurify 3.5.0, Svelte 5.59.1, marked
  18.3.0 and the OpenTelemetry log SDK 1.47.0.

## [3.7.3] - 2026-11-13

A security release. It fixes two privately reported vulnerabilities, both
rated high: dashboard icon requests could read any file Muximux can read,
including the setup token before setup and `config.yaml` after it, and a
WebSocket upgrade through `/proxy/` could smuggle a second request to the
backend past `auth_bypass` rules. Upgrade as soon as you can. Thanks to
Shxsu1x for reporting both.

Upgrade notes:
- **Icon names must be plain names.** Dashboard and Lucide icon names may
  contain only letters, digits, `-` and `_`. Every icon in both libraries
  fits, so configured icons keep working; a name with a dot or a slash
  now gets 400 instead of 404.

### Security
- **Dashboard icon requests could read any file Muximux can read**
  (GHSA-hmxg-x42v-gfgq, high). The `variant` query parameter of
  `/icons/dashboard/{name}` and `/api/icons/dashboard/{name}` went
  unchecked into the icon cache path, so `variant=/../../../<file>`
  returned any readable file changed within the cache TTL (7 days by
  default). Before setup, anyone who could reach the instance could read
  the setup token and create the first admin; after setup, any signed-in
  user could read `config.yaml` with every password hash and stored
  secret. Variants other than `svg`, `png` and `webp` now fall back to
  `svg`, and dashboard and Lucide icon names must be plain names (letters,
  digits, `-`, `_`); anything else gets 400.
- **WebSocket upgrades through `/proxy/` could inject headers and a second
  request** (GHSA-v2x3-5q4j-25fj, high). The upgrade request to the
  backend is written by hand, and it used the decoded path, so `%0d%0a` in
  the URL became a line break. An anonymous client allowed onto an
  `auth_bypass` path could add headers and send a request of any method to
  any path of the backend. The path is now re-encoded as on ordinary
  proxied requests.
- **A proxied path could step above the app's base path.** The proxy
  strips a doubled `/proxy/{slug}` prefix for apps that build URLs that
  way, and it did so on a bare string, so `/proxy/app/proxy/app../x`
  became `../x` and reached the backend as `<base>/../x`. The prefix is now
  stripped only at a path segment boundary.
- **go-jose v3 is no longer in the build.** Caddy's internal CA library
  (`smallstep/certificates`) is moved to an untagged upstream commit that
  switches to go-jose v4. That clears GHSA-mgcc-cww5-fp2q (JWK parsing
  DoS), GHSA-4w3g-jfj2-cw2q and GHSA-vvm8-gf78-28g4 (panics), which have
  no fixed v3 release. Muximux never called the affected code (Muximux's
  own OIDC code already used go-jose v4), so this removes the dependency
  rather than a live risk. It moves to a tagged release once smallstep
  publishes v0.30.3.

### Changed
- Dependencies updated: golang.org/x/crypto 0.59.0, vite 8.3.8, the npm
  patch releases, and the grpc, OpenTelemetry and Google API modules that
  come with the smallstep update.

## [3.7.2] - 2026-11-10

An open dashboard now notices when its session has ended, whether through
a logout elsewhere, a back-channel logout, an expiry or a night of sleep.
It then signs in again in the main window instead of letting an app's
next page load end in a sign-in inside the app's frame, where passkeys
fail. For providers that do not always send a back-channel logout, an
optional setting rechecks the provider session. This release also closes
several session and proxy weaknesses found along the way, keeps gateway
certificates across container recreation, and corrects more of the wiki.

Upgrade notes:
- **OIDC sign-in must finish in the browser that started it.** Muximux now
  ties each sign-in to the browser with a short-lived cookie. A sign-in
  that starts on another host than `redirect_url` names (a LAN address,
  say) first moves to that host, once.
- **Gateway certificates move into the data volume** (`/app/data/caddy`).
  Caddy requests new certificates once after the upgrade. A volume you
  mounted at `/app/.local/share/caddy` is copied over on first start. If
  that copy fails, the container stops with a message instead of starting
  a new internal CA.

### Added
- **The dashboard rechecks its session** before it opens an app (unless a
  check passed in the last minute), when you return to the tab after a
  minute or more, and after a lost connection. When the session has
  ended, it closes every app and shows the sign-in screen in the main
  window. After you sign in, the same app opens, also across an SSO round
  trip. An unreachable server is never taken as a logout. (#554)
- **`auth.oidc.revalidate_after`** (off by default, at least `1m`; also in
  Settings and `MUXIMUX_OIDC_REVALIDATE_AFTER`). Once an OIDC session has
  gone that long without the provider vouching for it, page load or
  return to the tab sends the browser through a silent `prompt=none`
  round trip. A live provider session continues without a prompt. An
  ended one (`login_required` and similar) ends the Muximux session and
  starts a normal sign-in. Any other provider error keeps the session.
  (#554)
- An embedded app's page load without a session gets a short "session
  ended" page that tells the dashboard, instead of the login page inside
  the app's frame.

### Security
- **WebSocket connections end with their session.** After a logout, a
  back-channel logout or an expiry, an open connection kept receiving
  updates, for an admin including config changes and raw log lines. It is
  now closed with code 4401.
- **A role change reaches open connections.** A demoted admin's
  connection kept receiving admin-only events until it reconnected.
- **OIDC sign-ins are bound to the browser that started them.** A callback
  URL from someone else's sign-in could sign a browser in as that person
  (login CSRF).
- **The proxy rewrites only a `Referer` from the dashboard itself.** It
  rewrote any `Referer`, including one from another site, to the
  backend's host, which then passed a backend's Referer-based CSRF check,
  for example on paths in `auth_bypass`. (#557)

### Fixed
- **Gateway certificates survive container recreation.** Caddy kept its
  certificates, ACME account and internal CA in
  `/app/.local/share/caddy`, outside the data volume, so each recreate
  requested new certificates (with the risk of rate limits) and created a
  new internal CA. (#555)
- After an SSO sign-in the address no longer keeps `/login`.
- More wiki pages corrected where they did not match the code: API key
  hashing (SHA-256), gateway reloads and the auth gate with forward auth,
  health check status codes, the proxy's handling of module imports and
  `Referer`, custom icon formats, and certificate storage. (#556)

### Changed
- The wiki and README got a second pass for simpler English. The README
  copy is plainer. (#556)
- Dependencies updated to their latest minor and patch releases.

## [3.7.1] - 2026-11-06

Links can now open a page inside an app, not just switch to it, so a
Homarr tile or widget can open the exact movie, request or dashboard. This
release also makes several security settings that were documented but
never enforced actually work, adds optional verification of Cloudflare
Access tokens, and corrects much of the wiki, whose guides now use simpler
English.

Setup and examples for deep links are on the
[Deep links in links](https://github.com/mescon/Muximux/wiki/apps#deep-links-in-links)
wiki page.

Upgrade notes:
- **Per-app `auth_bypass` rules and `access` lists now take effect.** If
  your config has either, review them before upgrading: bypass rules will
  open their paths without a login, and access lists will hide apps from
  users they leave out.
- **Apps without an `enabled` key are now enabled.** Only hand-written
  YAML is affected; Settings always writes the key.
- **Cloudflare Access users:** add `auth.cloudflare_access` (see the
  [Cloudflare Access guide](https://github.com/mescon/Muximux/wiki/forward-auth-cloudflare-access)).
  Without it, also add a Cloudflare rule that removes the `Remote-Groups`
  request header, because a signed-in user could otherwise send
  `Remote-Groups: admin`.
- **If your compose file is based on the example** and drops all
  capabilities, add `cap_add: [CHOWN, SETUID, SETGID]`; without them the
  container cannot start.

### Added
- **Deep links in Muximux links.** A link can open a page inside the target
  app: `#emby?path=%2Fweb%2Findex.html%23!%2Fitem%3Fid%3D123`, or one path
  per app in split view (`#emby+radarr?emby=...&radarr=...`). This works
  from Homarr tiles and Custom JSX widgets, bookmarks and the address bar,
  where the `muximux:navigate` message is not available. The target app
  opts in with the new "Allow deep links" setting (`allow_deep_links`,
  label `muximux.app.allow_deep_links`), and the path must stay inside the
  app, the same rule as the message API. Without it the link only switches
  apps. (#545)
- **Cloudflare Access token verification.** Set
  `auth.cloudflare_access.team_domain` and `.audience`, and forward auth
  checks the signed `Cf-Access-Jwt-Assertion` on every request
  (signature, issuer, audience, expiry) and takes the user's email, name
  and groups from it. Headers, which Cloudflare passes through from the
  browser, then no longer decide who the user is or whether they are an
  admin.

### Security
- **Per-app `access` lists (`access.roles`, `access.users`) are
  enforced.** They were read from the config but never checked. They now
  apply wherever `min_role` and `allowed_groups` do (the menu and apps
  API, the reverse proxy, HTTP actions, health status and Docker
  controls), on top of those two. Usernames must match exactly; admins
  always pass. A gateway site linked with `app_name` keeps its own
  `require_auth`, `min_role` and `allowed_groups`.
- **An OIDC sign-in no longer takes over a local account with the same
  name.** The session's ID is the provider's username claim, so a
  provider user named like a local user (such as a kept break-glass
  `admin`) signed in with that account's role.
- **HTTP actions no longer expose their URL.** A failed action's error, in
  the audit log and the response, quoted the full target URL, including
  any secret in its query string. The app list also sent the full URL to
  every user who could see the action. Relay and health check errors now
  never quote a URL, non-admins get only an action's scheme and host, and
  non-admins no longer receive an app's `health_url`.
- **A disabled HTTP action can no longer be fired** by POSTing to
  `/api/app-action/{name}`. It was only hidden from the menu.
- The HTTP action and Docker lifecycle endpoints answer 404, not 403,
  for an app the caller may not see, so they no longer reveal which
  hidden apps exist.
- **Gateway migration from a Caddyfile refuses a site that uses TLS
  client authentication** (`client_auth`), which `gateway_sites` cannot
  express, instead of migrating it without the certificate check.
- Docs: a `:ro` Docker socket mount does not limit Docker API calls, so
  it is no protection against a compromised Muximux. The guides now
  recommend a socket proxy that filters by endpoint. The Cloudflare
  Access guide now covers spoofed groups headers and unprotected routes.
- `klauspost/compress` 1.20.2 (GO-2026-6865).

### Fixed
- **Per-app `auth_bypass` rules take effect.** They were read from the
  config but never handed to the auth middleware, so an allowlisted path on
  a proxied app (an API called with the Muximux API key, an RSS feed, a
  webhook) still redirected to the login page. Rule paths are relative to
  the app (`/api/*` covers `/proxy/sonarr/api/*`); the full path also
  works. A rule that could reach outside its app (an empty path, another
  app's prefix, `..`, or a slug two apps share) is ignored with a warning,
  and changes apply on save. When a rule passes a request on the Muximux
  API key, the key is removed before the request reaches the backend.
- **The example `docker-compose.yml` starts.** It dropped all Linux
  capabilities, so the entrypoint could not switch to the `PUID`/`PGID`
  user and the container exited with `su-exec: setgroups: Operation not
  permitted`. It now adds back `CHOWN`, `SETUID` and `SETGID`.
- Health checks follow three redirects, as documented, instead of two.
- A proxied app's plain `fetch('/api/appearance')` reaches Muximux; the
  proxy's interceptor used to send it to the app's backend.
- Docker discovery import refuses an app whose name maps to the same
  `/proxy/<slug>/` path as an existing app, as Settings already did.
- Many wiki pages corrected where they did not match the code, from the
  OIDC and forward-auth guides to CSRF, gateway and health details.

### Changed
- **Apps without an `enabled` key are enabled.** They loaded as disabled,
  although the wiki always described apps as enabled by default and its
  minimal examples left the key out. Typos inside app entries are still
  rejected. Two apps without the key whose names map to the same
  `/proxy/<slug>/` path now stop startup with an error.
- The wiki's step-by-step guides and explainers use simpler English: one
  action per step, short sentences, terms explained on first use.
- Dependencies updated to their latest releases, including Caddy 2.11.9,
  Paraglide 3 and jsdom 31.

## [3.7.0] - 2026-10-29

Embedded apps can drive Muximux: a dashboard such as Homarr can switch
apps from its tiles and links, and open a specific page inside another app
from a widget, without touching the pane next to it. Split view in
Chromium-based browsers follows your clicks again, and go-jose is updated
for a denial-of-service fix.

Some things this makes possible:
- **A dashboard as your start page.** Homarr tiles pointing at
  `https://muximux.example.com/#sonarr` switch Muximux to Sonarr, menu,
  health status and shortcuts included, instead of opening a second Sonarr
  inside the dashboard.
- **One-click layouts.** A tile linking to `#sonarr+sabnzbd` or
  `#grafana+uptime-kuma` opens both apps side by side in split view, so a
  dashboard can double as a set of workspaces.
- **Straight to the item.** A "recently added" widget that opens the movie
  in Emby or Jellyfin, or an alert list that opens the matching Grafana
  dashboard, with no searching in the target app.
- **Runbooks that link to the tool.** A notes or wiki app whose instructions
  link to `#portainer` or `#proxmox`.

Setup, more ideas and the full message API are on the
[Navigation from Embedded Apps](https://github.com/mescon/Muximux/wiki/apps#navigation-from-embedded-apps)
wiki page.

Upgrade notes:
- Nothing changes until you turn on "Allow navigating Muximux"
  (`allow_navigation`) for an app. Turn it on only for apps you trust: a
  `target="_top"` link in that app can send the whole tab to any website.

### Added
- **Embedded apps can navigate Muximux.** A new per-app setting, "Allow
  navigating Muximux" (`allow_navigation`, label
  `muximux.app.allow_navigation`), lets an embedded app such as a Homarr
  dashboard switch apps through `target="_top"` links to `#app` and `#a+b`
  hash routes, or open a specific page inside another app with a
  `muximux:navigate` message. Split view keeps working: the pane already
  showing the target is reused, otherwise the sender's pane is replaced, and
  the other pane is never touched. Off by default; an opted-in app can send
  the tab to any website through a `_top` link, so enable it only for apps you
  trust. (#529)
- **Links without `target="_top"` work too.** A Homarr app tile set to open in
  the current tab, or any plain link to `https://muximux.example.com/#emby`,
  used to load Muximux inside the app's frame and leave it blank. In an app
  with `allow_navigation`, that copy now hands the link to the Muximux window,
  which puts the app back and switches. The link must be on a page at one of
  your apps' addresses; proxied apps still need `target="_top"`. (#529)
- **Widgets inside an app can send `muximux:navigate`.** A page in a frame
  inside an opted-in app (a Homarr iframe widget, for example) can post to
  `window.top` and counts as that app, if it is served from the address of one
  of your Muximux apps. (#529)

### Fixed
- **Clicking into an app in split view makes its pane the active one again.**
  Chromium-based browsers never reported the click, so the menu kept opening
  apps in whichever pane was active before.

### Security
- **`github.com/go-jose/go-jose/v4` v4.1.6** -- fixes GHSA-mgcc-cww5-fp2q, a
  denial of service when parsing JWKs with crafted RSA keys. Muximux parses
  the OIDC provider's signing keys with it, so a malicious or compromised
  provider could tie up the CPU. The copy of go-jose v3 that Caddy's PKI
  module pulls in has no fixed release yet; govulncheck finds no reachable
  use of it.
- **`golang.org/x/net` v0.62.0** -- fixes GO-2026-6860 and GO-2026-6866 in
  the HTML parser; govulncheck reports neither as reachable from Muximux.

## [3.6.2] - 2026-10-14

Sidebar fixes and safer parsing: groups in the icon-only sidebar can be
expanded and collapsed again, the health tooltip no longer pops up when you
click an app, and a misspelt or empty boolean Docker label or environment
variable no longer changes anything behind your back.

Upgrade notes:
- A misspelt or empty boolean label (for example `muximux.app.enabled=tru`
  or `muximux.gateway.require_auth=`) is now ignored instead of reading as
  false; an existing app or site keeps its current value, and the Discover
  modal notes the label. Boolean labels accept `true`/`1`/`yes`/`on` and
  `false`/`0`/`no`/`off`.
- An empty `MUXIMUX_*` override variable (for example
  `MUXIMUX_DISCOVERY_AUTO_IMPORT=` from a Compose `${VAR}` that is not
  defined) no longer forces a value; the config file value stays.

### Fixed
- **Boolean labels are strict.** Every boolean `muximux.app.*` and
  `muximux.gateway.*` label takes `true`/`1`/`yes`/`on` or
  `false`/`0`/`no`/`off` (case-insensitive); any other value is ignored with
  a note in the Discover modal and one warning in the log. A misspelt or
  empty value keeps the current setting on update and sync, so
  `require_auth=ture` or `require_auth=` never makes a protected gateway site
  public; on first import the default applies.
- **An empty environment override counts as unset.** `MUXIMUX_DISCOVERY_AUTO_IMPORT`,
  `MUXIMUX_DISCOVERY_REQUIRE_EXPLICIT_ENABLE`, `MUXIMUX_LISTEN`,
  `MUXIMUX_BASE_PATH`, `MUXIMUX_LOG_LEVEL`, `MUXIMUX_LOG_FORMAT`,
  `MUXIMUX_DATA` and `MUXIMUX_CONFIG` now treat an empty or whitespace-only
  value as unset, as the auth and OIDC variables already did.
- **Sidebar groups expand and collapse with Show Labels off.** The group
  icon in the icon-only left and right sidebars is now a button with
  `aria-expanded` and the group name as its accessible name; it was inert,
  so apps in a collapsed group could not be reached. (#523)
- **The health tooltip opens only from the indicator.** Clicking an app no
  longer opens it (a mouse click focused the link and opened it, and it
  could stay until the next click). It now needs hover on the dot or
  keyboard focus, and closes on leave, click elsewhere, Escape, scroll or
  app switch. (#522)

### Security
- **Theme deletion is confined to the themes directory.** Removing a custom
  theme now goes through `os.Root`, so the path cannot leave the themes
  directory even if the name check were loosened. A missing themes
  directory still answers "Theme not found"; any other failure to open it
  returns a server error instead.

## [3.6.1] - 2026-10-12

Muximux can now be deployed entirely from the environment: the auth method
and every OIDC setting come from `MUXIMUX_*` variables, with the client
secret in a Docker secret, so a fresh container starts on single sign-on
without a config file or setup wizard. Docker icon labels accept Lucide
icons and image URLs, the Docker badge can be hidden, and the Lucide icon
categories load again.

Upgrade notes:
- The Docker whale on discovered apps is now shown to admins only.
- Environment overrides now apply on a first start without `config.yaml`;
  a container that relied on them being ignored there will see them take
  effect.
- A `muximux.app.health` value starting with `//` or `/\` is now ignored.
- A bare `muximux.app.icon` value containing `:`, `/` or spaces is no
  longer stored as a Dashboard Icons slug; use the `dashboard:`, `lucide:`
  or URL forms.

### Added
- **Option to hide the Docker whale in the navigation and overview.** The new
  `navigation.show_docker_badge` setting (Settings, General, "Show Docker
  Badge"; default `true`) hides the whale on Docker-discovered apps in every
  navigation position and on the overview page. The whale is now shown to
  admins only. Display only: discovery, tracking and sync are unaffected. (#515)
- **Docker icon labels accept Lucide icons and URLs.** `muximux.app.icon` and
  `muximux.group.icon` take `lucide:<name>`, an `https` URL (or
  `url:<url>`) and `dashboard:<slug>` as well as a bare Dashboard Icons slug,
  which behaves as before -- on import, on label re-sync and for group labels.
  Only `https` URLs are accepted, and an invalid value is ignored
  with a warning while the stored icon stays (#514).
- **Auth and OIDC from environment variables.** `MUXIMUX_AUTH_METHOD` and
  `MUXIMUX_OIDC_*` configure the auth method and every OIDC setting, with
  `MUXIMUX_OIDC_CLIENT_ID_FILE` and `MUXIMUX_OIDC_CLIENT_SECRET_FILE` for
  Docker secrets. A fresh container with only these variables starts on OIDC
  and skips the setup wizard. Values stay in memory and do not reach
  `config.yaml`, except the method a completed setup wizard saves. Settings
  shows each of them as locked, and the API refuses or ignores changes to
  them. Invalid auth variables, and OIDC variables without
  `MUXIMUX_AUTH_METHOD` on an instance not already on OIDC, stop startup
  instead of leaving it open. Unknown `MUXIMUX_OIDC_*` names, and OIDC
  variables the chosen method does not use, are logged. (#513)

### Fixed
- **Environment overrides apply when `config.yaml` is missing.** A first
  start without a config file ignored every direct override, including
  `MUXIMUX_DISCOVERY_AUTO_IMPORT` and
  `MUXIMUX_DISCOVERY_REQUIRE_EXPLICIT_ENABLE`. (#513)
- **Lucide icon categories load again.** Upstream removed `categories.json`
  from the Lucide repository, so the icon picker's category metadata had been
  failing with a 404. Categories now come from one request to the
  `lucide.dev/api/categories` endpoint, and when that fails the icon names are
  still served and the warning is logged once per process rather than on every
  refresh.
- **Health labels starting with `//` or `/\` are rejected.** A root-relative
  `muximux.app.health` value is resolved against the container's address only
  when it is a single-slash path; protocol-relative values are treated as
  invalid and ignored (CodeQL go/bad-redirect-check).
- **Aborted proxy streams are no longer logged as panics.** When a client
  goes away mid-stream the reverse proxy aborts the response the way net/http
  documents; the recovery middleware now lets that through instead of logging
  an ERROR "Panic recovered" with a stack trace.

## [3.6.0] - 2026-10-10

Docker discovery becomes predictable: auto-import only touches containers
that carry a `muximux.*` label, it can never write an app without a URL or
leave a config that refuses to start, Swarm and Compose apps keep one
identity across redeploys, and labels you set (name, icon, group, order,
health check, group style) stay applied while an app is tracked. Settings
now merges onto the live config instead of overwriting it, every open
browser follows config changes, and every bundled theme meets WCAG AA
contrast, with focus kept inside dialogs and much better keyboard support.

Upgrade notes:
- Auto-import imports only labelled containers. An auto-imported app whose
  container has no labels is detached from auto-import (the app is kept) on
  the first refresh under `update`/`sync`.
- Swarm and Compose apps get new tracking keys (`swarm:<service>`,
  `compose:<project>:<service>`), migrated in place on the first refresh.
- Labels that are set now re-sync onto apps you imported by hand, so an
  edit to those fields in Settings is reset while the label is set; remove
  the label or detach the app to keep your edit. (#500)
- Restore refuses legacy `server.gateway` backups and explains how to
  convert them; a saved theme cannot use a bundled theme's name;
  `lifecycle_allowed_groups` accepts any group names.
- API scripts that `PUT /api/config` without `base` keep the old two-way
  behaviour; the gateway site PUT accepts an optional `base_backend_url`;
  `GET /api/discovery/docker/config` is new.

### Added
- **Explicit opt-in for auto-import.** `discovery.docker.require_explicit_enable`
  and `MUXIMUX_DISCOVERY_REQUIRE_EXPLICIT_ENABLE` limit auto-import to
  containers labelled `muximux.app.enabled=true`. The environment override
  stays in memory and shows as locked in Settings. (#496)
- **`muximux.app.health_check` label** enables or disables health monitoring
  for an imported app; it is re-synced like the other label fields and shown
  locked in the app's settings. (#497)
- **Docker Swarm.** Services are tracked as `swarm:<service>` (and Compose
  services as `compose:<project>:<service>`), ingress-published ports and
  `deploy.labels` are read from the service, `container_dns` uses the
  service name, and one app is imported per service. Existing `name:` keys
  are migrated on the first refresh. A socket proxy must allow `/services`
  (`SERVICES=1`). (#499)
- **The Discover modal says why a container is not auto-imported**, and
  Settings -> Discovery lists invalid auto-imported entries that were not
  loaded and tracked containers that are missing. (#499)
- **`GET /api/discovery/docker/config`** returns the stored discovery
  config, and `PUT` merges onto it. (#494)
- **`base` on `PUT /api/config`** enables a three-way merge, and apps and
  groups accept `original_name`; the admin config response lists
  `env_overrides`. A save that would create two apps or groups with the same
  name is refused with 409 and Settings blocks Save until one is renamed.
  (#494)
- **`base_backend_url` on the gateway site PUT** keeps Docker tracking when
  the backend address was refreshed while the site was being edited. (#494)
- **Docker group labels.** `muximux.group.icon`, `muximux.group.color` and
  `muximux.group.order` set the look and order of a group Docker discovery
  created; the container with the lowest tracking key wins a conflict, and
  editing the group in Settings hands it back. (#500)
- **The Discover modal marks containers that are already tracked** with a
  "Tracked" chip naming the app, gateway site or quarantined entry, and warns
  when an import name is already taken. (#500)

### Changed
- **Auto-import considers only labelled containers.** A container needs at
  least one `muximux.*` label; `muximux.app.enabled=false` opts out (under
  `sync` the app is removed). Upgrade note: an auto-imported app whose
  container has no labels is detached from auto-import on the first refresh
  under `update`/`sync`: it stays, its URL keeps refreshing, and `sync` no
  longer removes it. (#499)
- **Tracking keys for Swarm and Compose containers change** to
  `swarm:<service>` and `compose:<project>:<service>`; existing `name:` keys
  are migrated automatically on the first refresh. (#499)
- **Swarm apps take their name from the service.** Under `update`/`sync` an
  auto-imported Swarm app without a `muximux.app.name` label is re-synced
  from the task name to the service name on the first refresh, which can
  change its slug and its `/proxy/<slug>/` path. (#499)
- Images whose last path segment is generic (`server`, `app`, `web`, `api`
  and similar) no longer match a catalog entry by that segment. (#499)
- **Live updates.** Every open browser receives a `config_updated` event
  after any config change and refetches the config (the page reloads only
  when the language changed); an open Settings dialog keeps unsaved edits
  and rebases them onto the new state. (#494)
- **Settings closes only after a successful save.** On failure it stays open
  with the server's message; every close path asks about unsaved changes and
  is blocked while a save runs. Discard also reverts keybinding and theme
  previews. (#494)
- **Docker tracking is server-owned on every endpoint.** `POST /api/apps`
  and `POST /api/gateway/sites` ignore `docker_*` fields in the payload, as
  the PUTs already do; only discovery's import attaches an app or site to a
  container. (#494)
- **`lifecycle_allowed_groups`** are user and identity-provider group names;
  renaming or deleting a dashboard group no longer touches them. (#494)
- **Restore uses the startup load path.** `${VAR}` expansion, defaults and
  validation apply, and users, auth, OIDC, discovery and proxy routes reload
  at once. Listen address, TLS, base-path routing and session cookie
  settings still need a restart. A backup with the legacy `server.gateway`
  setting is refused with 400. (#494)
- **Status colours come from theme tokens.** Warnings, errors, success and
  info notices, pills and the danger button read `--success-*`,
  `--warning-*`, `--danger-*`, `--info-*`, `--accent-text`,
  `--accent-on-primary` and `--danger-solid` instead of fixed Tailwind
  shades, so themes can set them; omitted tokens fall back to the defaults.
  The theme editor writes the text colour for accent fills when a custom
  theme is saved (pure white or black, whichever reads better on the
  accent). Visible shifts that come with this: status text, tints and
  borders move to one shade per status; the Login and onboarding primary
  buttons use the theme accent instead of a fixed brand shade; buttons
  share the standard button style; accent-coloured text and links are one
  shade off in some themes and links underline on hover; focus is a uniform
  2px outline; the unknown health dot is a hollow ring and the tooltip's
  uptime badge uses the status badge colours.
- **Theme colours adjusted for contrast.** Every bundled theme now meets
  WCAG 2.1 AA for text (4.5:1) and for control borders and focus outlines
  (3:1), light and dark. Muted and secondary text moved a step towards the
  foreground; the elevated and overlay surfaces of Catppuccin, Cineplex Dark,
  Gruvbox, Nord and Solarized Dark are a step darker; buttons use dark text
  on most accents; accent-coloured text moved a step away from the
  background so accent badges reach 4.5:1 on their tint. Accent and status
  base colours are unchanged. Custom themes that omit the new tokens get
  values derived from their own colours, switched by `@theme-is-dark`.
- **Form controls have a visible boundary.** Inputs, selects, textareas,
  checkboxes and the locale picker use a new `--border-input` token that
  meets 3:1 on every surface; card and divider borders are unchanged.
- **Toasts follow the theme** instead of always being dark.
- **Primary buttons keep their colour on hover.** The primary button and
  the floating navigation button signal hover with their glow and shadow
  instead of switching to the secondary accent, which fell below AA in
  several light themes. A custom theme that omits `--accent-on-primary`
  gets a readable text colour derived from its own accent.
- **Linux in the update instructions** shows Tux in his own colours.

### Fixed
- **Label re-sync for tracked apps.** `muximux.app.name`, `icon`, `group` and
  `order` are re-synced onto every tracked app that auto-import does not own
  (apps imported by hand), in every mode including `off`, instead of only on
  first import. Auto-imported apps follow `auto_import` `update`/`sync` and
  are left alone under `off` and `add`. (#500)
- **Auto-created groups appear in the sidebar.** A group an import needs is
  created in the same save, and an app whose group is missing is listed
  under Ungrouped instead of disappearing. (#500)
- **`network_filter` is applied consistently.** The refresh tick lists
  containers through the same filtered path as the scan, so a multi-network
  container gets its URL from the filtered network, and Swarm services are
  read once per tick. (#500)
- **Docker auto-import can no longer break the config.** A container without
  a usable port is skipped (and shown as not importable) instead of written
  without a URL; an update never blanks an existing URL; the poller validates
  before saving. An invalid auto-imported entry already in `config.yaml` is
  quarantined at startup with a warning instead of stopping Muximux, is kept
  in the file, and no longer blocks saving from Settings. Swarm redeploys and
  scaled Compose services no longer duplicate or re-create apps. Names that
  differ only by case or punctuation are deduplicated. "Tracked docker
  container not found" is logged once per outage instead of every refresh.
  `sync` removes only auto-imported apps, and only after the container has
  been absent for three consecutive scans. (#499)
- **Custom apps added in the onboarding wizard appear on the dashboard.**
  An app added through the wizard's custom app form was saved in an "Other"
  group that was never created, so it stayed hidden until the group was
  added by hand. Finishing the wizard now also creates any group an app
  refers to.
- **Settings keeps what you changed and nothing else.** Saving from Settings
  merges your edits onto the current server config instead of replacing it,
  so apps added by Docker auto-import or an import, URLs refreshed by the
  poller, a cookie scope set in the Gateway tab, and edits from another tab
  are no longer reverted or deleted. Renaming an app keeps its access rules,
  Docker tracking and forwarded-headers setting. Imports no longer show a
  false "Unsaved changes" or an empty Apps list. (#494)
- **Discovery tab shows and keeps its stored values.** Host IP, network
  filter, refresh interval, auto-import mode and badge placement are read
  from the config and preserved on save, including fields the tab does not
  show (auto_import, TLS paths); `npipe://` endpoints are accepted on
  Windows and an enabled config with an empty endpoint gets the platform
  default. (#494)
- **Environment overrides stay in the environment.** `MUXIMUX_LOG_LEVEL`,
  `MUXIMUX_LOG_FORMAT`, `--listen`/`MUXIMUX_LISTEN`,
  `--base-path`/`MUXIMUX_BASE_PATH` and `MUXIMUX_DISCOVERY_AUTO_IMPORT` are
  no longer written into `config.yaml` by a save; Settings shows them as
  locked. (#494)
- Forward-auth saves keep `forward_auth_admin_groups`; a failed user change
  no longer lingers in memory. (#494)
- Gateway site saves are validated like startup, so a gated site without a
  cookie scope can no longer break the next restart; the forward-headers
  checkbox shows the real value; sites imported from the Gateway tab appear
  at once. (#494)
- The onboarding wizard opens only on a new install and never for a
  non-admin; finishing it keeps existing groups, navigation, theme and
  discovery settings; a retry after a failed save no longer hits 409. (#494)
- Custom theme delete works again; a theme cannot shadow a bundled one;
  theme editor previews are cleaned up. (#494)
- Health settings reach the client with snake_case keys and polling follows
  them right after a save; floating navigation position from the config is
  honoured; Docker state loads under a base path; the http_action method no
  longer flips to GET when the form opens; `proxy_timeout` can be cleared;
  replacing a custom icon in another format shows at once. (#494)
- Restoring a backup with the legacy `server.gateway` setting (string or
  map) explains how to convert it instead of reporting invalid YAML. (#494)
- **Accessibility groundwork.** Every focusable element shows the same
  visible focus outline, and a field with an error keeps its danger border
  while focused. The health indicator has a name, a distinct shape per
  status and a tooltip that opens with the keyboard ("Check now" in it is
  still mouse-only). Errors are announced as alerts and confirmations as
  status messages, the onboarding wizard announces step changes, the log
  level filters report on or off, and form controls and icon-only buttons
  have names, including per-row actions. Transitions, spinners and pulses
  calm down when the operating system asks for reduced motion.
- **Focus stays inside dialogs.** Settings and every other dialog trap Tab
  and Shift+Tab, make the page behind them inert and return focus to the
  control that opened them; pickers opened over a dialog keep their own
  focus, and Escape closes each sub-dialog. Theme and onboarding cards no
  longer nest controls inside each other, links in running text are
  underlined, and the log view scrolls with the keyboard.
- **Status text is legible on light themes.** "Unsaved changes", failed
  saves (previously pink on pink), warnings, success notices, pills, the
  Logs level colours and the keyboard-conflict notice use per-theme colours
  with AA contrast; disabled-looking grey is no longer used for real
  content or placeholders.

### Security
- **`golang.org/x/net` v0.60.0** -- fixes GO-2026-6603, GO-2026-6610,
  GO-2026-6611, GO-2026-6612 and GO-2026-6617 in the HTTP/2 code reached by
  the reverse proxy.
- **Restore drops all sessions and refuses racing logins.** Restoring a
  backup reloads users and auth immediately, ends every session, and refuses
  a login that was in progress during the restore, so credentials from before
  the restore cannot survive it. An unreachable OIDC provider in a backup is
  switched off instead of kept. (#494)
- **Admin auth endpoints wait for setup.** Before setup completes, only auth
  status, setup, login, logout, `me` and the OIDC sign-in routes answer
  without the setup token; creating users or an API key, changing the auth
  method and the OIDC settings return 503 `setup_required` instead of
  running as the pre-setup admin. (#494)
- **Setup token no longer readable from the log viewer.** Before setup, an
  anonymous caller could read the setup token from `GET /api/logs/recent`
  and use it to claim the instance. The token is now printed only to the
  console (container/console output) and is never written to the log
  buffer or `muximux.log`; the log viewer, `/api/system/updates` and
  `/api/system/info`, the `/ws` live stream and the `/proxy/` app routes
  return 503 `setup_required` until setup completes -- only the theme list,
  icon routes and static assets the wizard uses stay open. A setup
  token found in a log file written by an earlier release is replaced with
  a new one at startup, and newly created log files are mode 0600. (#494)


## [3.5.0] - 2026-10-08

Single sign-on grows up: OIDC can be set up from Settings -> Security,
logging out can end the session at the identity provider, sign-in can be
SSO-only, and providers can end Muximux sessions through back-channel
logout. Docker discovery gains a `muximux.app.url` label for apps behind
your own reverse proxy. Proxied apps that fetch from Web Workers, such as
Dispatcharr's live stream player, work again, and `${VAR}` secrets are no
longer written to `config.yaml` in plain text. Two upgrade notes: OIDC
with an invalid `redirect_url` now refuses to start, and auto-import only
creates gateway sites for containers that ask for one (see below).

### Added
- **OIDC in Settings.** Single sign-on can be set up and changed in
  Settings -> Security, with a connection test and copyable callback and
  back-channel URLs. The client secret is never shown, and values that
  come from environment variables stay in the environment. (#480)
- **OIDC sign-out at the identity provider.** With `auth.oidc.provider_logout`
  on, logging out of Muximux also ends the session at the provider through
  its end-session endpoint, with a configurable return address. (#480)
- **SSO-only sign-in.** `auth.oidc.auto_redirect` skips the login page and
  `auth.oidc.disable_local_login` refuses username/password sign-in. (#480)
- **OIDC back-channel logout** at `/api/auth/oidc/backchannel-logout`:
  signing out at the provider ends the user's Muximux sessions. (#480)
- **`muximux.app.url` Docker label** -- open a discovered app at a fixed
  URL, such as its public name behind your own reverse proxy, without the
  built-in gateway. The app stays tracked and its health check follows the
  container as its IP changes. (#479)

### Fixed
- **`${VAR}` references in `config.yaml` survive saving from Settings.**
  They were written back as their expanded values, putting secrets kept in
  the environment into the file in plain text.
- **No false "client_secret is stored in plaintext" warning** at startup
  when `auth.oidc.client_secret` is written as `${VAR}`. The check looked
  at the already-expanded value, so it fired for every configured secret.
- **Auto-import no longer publishes every container on a gateway
  subdomain** when `server.tls.domain` is set. Only containers with
  `muximux.app.gateway.domain` get a gateway site; the derived default
  only pre-fills the import modal. If you relied on those
  derived subdomains, add `muximux.app.gateway.domain=<name>.<your domain>`
  to those containers before upgrading -- otherwise the sites are removed
  on the first refresh and the apps point at their container URLs.
- **Auto-import updates keep per-app settings.** A label change or
  container IP change under the `update`/`sync` modes replaced the whole
  app, dropping health check, auth bypass, access, scale, pinned and proxy
  headers. Only label-managed fields change now.
- **`muximux.app.path` is applied** to discovered app URLs, and a relative
  `muximux.app.health` such as `/api/v3/health` is resolved against the
  container. Both were parsed but never used.
- `muximux.gateway.skip_tls_verify` is no longer reported as an unknown
  label.
- **Requests made from Web Workers in a proxied app now reach that app.**
  The runtime interceptor only ran in the app's pages, so a worker's
  `fetch`, XHR, WebSocket or `importScripts` went to the Muximux origin
  without the `/proxy/<slug>` prefix. Dispatcharr's built-in player hit
  this: mpegts.js loads `/proxy/ts/stream/<uuid>` from a `blob:` worker,
  Muximux read `ts` as an app slug and answered 404, and the player retried
  forever. Workers now run a small prelude that applies the same routing --
  prepended by the proxy to worker scripts, and injected into `blob:`
  workers by the page interceptor.
- **Detaching a Docker-tracked app now sticks.** Detach under Settings ->
  Discovery is a server-side change, but the open Settings dialog kept its
  own copy of the app with the old `docker_key`, and saving wrote that key
  back -- the app was tracked again and its URL stayed locked. Saves now
  never create or restore tracking (only Discover, auto-import and Re-link
  do), and the dialog unlocks the app's URL as soon as it is detached.
  (#479)
- **Custom SVG icons that open with a comment or an SVG DOCTYPE upload.**
  Illustrator and older tools write a comment or `<!DOCTYPE svg ...>`
  ahead of the root element, and the upload sniff rejected those files as
  an unsupported type. HTML in an SVG label is still refused.
- Changing the sign-in method in Settings no longer leaves the dialog
  showing unsaved changes, and the confirmation now appears next to the
  Update Method button. Errors in the Security tab show the server's
  message without an "API error: 400" prefix.

### Changed
- **Upgrade note:** with OIDC enabled, `auth.oidc.redirect_url` must now be
  empty or an absolute http(s) URL. Otherwise Muximux refuses to start with
  a clear error. `redirect_url` is not checked while OIDC is disabled. (#480)
- A failed or cancelled OIDC sign-in now returns to the login page with a
  message instead of a plain "Authentication failed" page. (#480)
- Dependencies: OpenTelemetry modules moved to the 1.45 and 0.21 trains
  (GHSA-8wmf-6v46-5gfg, GHSA-w34q-cm8f-9c5x; reached only through the
  embedded Caddy and not called by Muximux); Svelte 5.57.2, Vite 8.3.3,
  `marked` 18.1.0 and Paraglide 2.26; plus routine frontend and GitHub
  Actions updates.
- The release workflow uploads the SBOM once instead of twice.

## [3.4.3] - 2026-09-17

A fix release for the built-in reverse proxy. Apps whose router first
navigates after an auth check (Dispatcharr is the reported case) looped on
their login page and never rendered; a reload of such a frame, or an app
assigning `location.href`, silently did nothing. Drop-in.

### Fixed
- **Proxied apps that route after an auth check no longer loop on their login
  page.** The runtime interceptor kept the frame's address free of the
  `/proxy/<slug>` prefix only until the window `load` event, then restored
  it. An app whose router first navigates after a network round trip
  (Dispatcharr's auth check, for one) then read `/proxy/<slug>/login` back
  from the browser, matched no route and redirected to `/login?next=...`
  again, until the URL was megabytes long and the frame stayed blank. The
  address now stays clean for the life of the document.
- **Reloading a proxied frame, or an app assigning `location.href`, no longer
  freezes the frame.** The Navigation API handler that redirects such loads
  through the proxy read `assign` and `replace` from `Location.prototype`,
  where no browser defines them, so it cancelled the navigation and then
  threw. It now uses the instance methods and leaves same-document
  navigations alone. Browsers without the Navigation API get the same
  result from the shell, which recognises an app frame by its `window.name`
  and sends it back to the proxied path.

### Changed
- Dependencies: `marked` 18.0.13 and `zod` 4.6.4.

## [3.4.2] - 2026-09-12

A fix release for OIDC users. Sign-in through Keycloak, Authentik and any
other provider that enforces the PKCE verifier length has failed at the code
exchange since 3.0.29; providers that skip the check were unaffected, which
is how it went unnoticed. Drop-in.

### Fixed
- **OIDC login works against providers that enforce PKCE verifier length.**
  Keycloak, Authentik and any other provider that checks RFC 7636 rejected
  the code exchange with `invalid_grant: Invalid code verifier`, so sign-in
  ended in a 500 after the identity provider redirected back. The
  `code_verifier` was 32 characters; the RFC requires 43 to 128. It is now
  64 characters from the unreserved alphabet, and a test exchanges against
  a token endpoint that validates length, charset and the S256 challenge
  the way those providers do. Present since 3.0.29. (#456)

### Changed
- Dependencies: `grpc` 1.83.2 (clears GHSA-2v4p-qf9q-27wj, an xDS-server
  crash that Muximux does not reach), `x/crypto` 0.57.0, `x/term` 0.46.0,
  `brotli` 1.2.4 and `dompurify` 3.4.15.

## [3.4.1] - 2026-09-04

A security release. Every 3.x install with non-admin accounts should update:
a signed-in user could read any app's administrative fields through the
single-app endpoint. No configuration changes; drop-in.

### Security
- **A non-admin user could read any app's full configuration.** `GET
  /api/app/{name}` used the administrative projection for every caller and
  skipped the visibility rules the list endpoint applies, so any signed-in
  user could retrieve `proxy_headers`, `http_action_headers`,
  `docker_endpoint` and credentials embedded in an app's URL, and could
  fetch apps hidden from them by `min_role` or `allowed_groups`. The
  endpoint now projects for the caller's role through the same rule as
  `/api/apps` and answers 404 for anything the caller could not list.
  Reported privately by zjh777. (GHSA-44h2-562r-3m67)
- **A `base_path` beginning with `//` can no longer turn the trailing-slash
  redirect into an open redirect.** Only an administrator could set one, so
  this was a hardening rather than an exposure. `base_path` is now validated
  at load (no leading `//`, backslashes, dot segments, whitespace, `?` or
  `#`) and the normaliser collapses leading slashes regardless.

## [3.4.0] - 2026-09-03

A security release with one feature. The 3.3.x binaries were built on a Go
standard library with two published vulnerabilities, one of them in the URL
path resolution the embedding proxy relies on; this release is built on a
patched toolchain and CI's vulnerability scan gates again. Alongside it:
apps can be pinned straight into the navigation bar, proxied backends get
correct forwarding headers, and custom icons work everywhere they are
offered. Drop-in.

### Security
- **Built on Go 1.27; 3.3.x shipped on a vulnerable standard library.** The
  release binaries and images for 3.3.0 through 3.3.3 were compiled with Go
  1.26.1, which carries CVE-2026-56860 (quadratic path resolution in
  `net/url`, reachable through the embedding proxy) and CVE-2026-56858
  (`html/template` JavaScript context tracking), both fixed in Go 1.26.6.
  `go.mod` pinned that exact old patch and CI installed it verbatim, so
  fixes never reached a build. The toolchain now floats on the newest 1.27
  patch, and the container build uses the same major.
- **govulncheck gates CI again.** Its step had been `continue-on-error`
  since a disputed bbolt report that the Go vulnerability database withdrew
  in April, and it had been reporting both CVEs above on every run since
  13 August while the workflow stayed green. The exemption is gone and the
  scanner is v1.7.0.
- **A security policy and private reporting channel.** `SECURITY.md` at the
  repository root covers supported versions, what to include, scope, and
  artifact verification, and GitHub's private vulnerability reporting is
  enabled so the policy points at a channel that exists.
- `dompurify` 3.4.12 to 3.4.14, which fixes DOM clobbering via
  `ownerDocument` and a clone-guard bypass in the sanitiser used for the
  changelog view.

### Added
- **Pin apps to the bar.** A pinned app gets its own button in the top or
  bottom bar, ahead of the group dropdowns, so it opens in one click while
  the rest of its group stays tucked away. Sidebars and the floating panel
  show pinned apps in a Pinned section above the groups. Set it under
  Display in the app form or with `pinned: true` in `config.yaml`. (#444)

### Fixed
- **Mealie 3.24+ (Nuxt 4.5) loads through the proxy again.** Nuxt 4.5 boots
  its entry module from an inline import map
  (`{"imports":{"#entry":"/_nuxt/....js"}}`) and loads it with
  `import("#entry")`, which the browser's module loader resolves without ever
  touching the runtime interceptor. The rewriter deliberately leaves JSON in
  HTML alone, so the entry URL stayed root-relative, 404ed at the dashboard,
  and the proxied page rendered blank. Import maps are now the one JSON
  block that is rewritten: root-relative `imports` and `scopes` values get
  the proxy prefix, everything else is left as is. (#270)
- **Mealie 3.25 login works inside the proxied frame.** Mealie's new auth
  sends `X-Mealie-Embedded: true` from any frame and then asks for a
  `Partitioned` cookie, which its Python 3.12 image cannot produce, so every
  login from a frame over HTTPS answered 500. A proxied frame is same-origin
  with the dashboard and needs no cross-site cookie handling, so the proxy
  now drops that hint and Mealie issues an ordinary `SameSite=Lax` cookie.
  Loaded directly in an iframe without the proxy, the 500 is Mealie's to fix.
  (#270)
- **Proxied backends no longer see the client IP twice, and
  `forwarded_headers: false` now really withholds `X-Forwarded-For`.** The
  embedding proxy set `X-Forwarded-For` itself and then Go's reverse proxy
  appended the client address again, so backends received it duplicated;
  with forwarding switched off the second append still happened, which is
  exactly the header that made Traefik answer 400. The proxy now uses the
  reverse proxy's `Rewrite` hook, which adds nothing on its own: the address
  appears once, an upstream `X-Forwarded-Proto` is preserved, and with
  forwarding off none of the `X-Forwarded-*` or `X-Real-IP` headers are sent.
- **Custom uploads work as the overview button icon.** Selecting a custom
  icon for the overview button in General settings appeared to do nothing:
  the card stayed unhighlighted and the navigation kept showing the logo.
  Custom icons are identified by `file` rather than `name`, and every
  overview-button check tested `name`, so custom and URL icons were never
  recognised. The checks now go through the same resolver that renders
  icons. (#437)
- **Custom icons render for groups too, and the pickers say what is set.**
  The same `name` check guarded group icons in all five navigation layouts
  and the Apps tab, so a custom upload chosen for a group never appeared;
  and the app and group forms showed an empty label for a custom or URL
  icon as if none had been chosen.
- **The PWA installs under a base path.** The manifest's `start_url` was
  the absolute `/` while everything else in it was relative, so served under
  a `base_path` it resolved outside the manifest's scope and browsers
  silently refused to install. `start_url`, `scope` and `id` are now all
  relative. Install prompts still require HTTPS. (#436)
- **The documented development build works.** A binary built without
  `embed_web` served static files from `web/dist`, a directory Vite does not
  write to; it now serves from `internal/server/dist`, where the build lands.
- **Tests compile messages with the same locale strategy as the build.**
  The paraglide script omitted `--strategy`, so `check`, `lint` and `test`
  ran against cookie-based locale resolution while the build ships
  localStorage, and left the generated runtime modified in the working tree.

### Changed
- CI tests on Node 26 and Go 1.27, the same versions the container build
  uses; it had been validating on Node 20 (end of life) and an older Go
  major than the one producing releases.
- CodeQL's `init` and `analyze` actions are grouped for Dependabot, since
  they share one version and cannot be bumped separately.
- `CONTRIBUTING.md` reflects the current tree: Node and Go prerequisites,
  the golangci-lint v2 install path, the real project structure, how to run
  the proxy fuzz targets, and where to report a vulnerability.
- Dependencies: Svelte 5.57, Vite 8.2.2, jsdom 30, `@testing-library/jest-dom`
  7, `marked` 18.0.11, `zod` 4.5.4, `svelte-sonner` 1.2.1, `grpc` 1.83.1,
  `go-oidc` 3.21.0, `x/crypto` 0.56.0, `x/net` 0.57.0, `brotli` 1.2.3, and the release
  workflow's `attest-build-provenance` 4.2.2, `sbom-action` 0.24.2,
  `action-gh-release` 3.0.3, `setup-buildx-action` 4.3.0 and `login-action`
  4.6.0.

## [3.3.3] - 2026-07-29

A first-run release: the setup step every new install begins with was
English-only, and the quick start did not say where to find the token it
asks for. Drop-in.

### Fixed
- **The setup-token step is translated.** Its label, placeholder and hint
  were hardcoded English while everything around them was localised, so in
  36 of the 37 supported languages the very first screen a new install shows
  was untranslated. The token path is passed as a parameter, so translators
  control where it falls in the sentence.
- **The Docker quick start now says where the setup token is.** The command
  runs detached, so nothing is printed, and the onboarding wizard then asks
  for a token the reader has never seen. The README now shows both ways to
  retrieve it (`docker logs muximux | grep token`, or `cat
  data/.setup-token`).

### Changed
- Container images report the same version metadata as the binaries. An
  image built from a tag previously reported `v3.3.2` with the full 40-char
  commit while a binary from that same tag reported `3.3.2` with a short
  one; both now use the short form without the leading `v`, and the build
  date comes from build time rather than the commit timestamp.

## [3.3.2] - 2026-07-28

Closes a path-traversal bypass, fixes two layout bugs from 3.3.1, and adds
an escape hatch for backends that sit behind a strict reverse proxy.
Release artifacts now carry signed provenance. Drop-in, but worth taking
promptly if you use `auth_bypass` on a proxied app.

### Added
- **`forwarded_headers` on apps.** Set it to `false` when a proxied backend
  is fronted by a reverse proxy that only trusts `X-Forwarded-*` from
  specific sources. Traefik and nginx answer `400 Bad Request` in that
  situation, which made such a backend impossible to embed at all. The
  option already existed for gateway sites; it now covers the embedding
  proxy too, on both the HTTP and WebSocket paths. Defaults to `true`, so
  nothing changes unless you set it.
- Clicking a group marker in a flat top or bottom bar now scrolls that
  group's apps into view. Flat mode has no collapsible sections, so the
  markers were previously decorative.
- **Release artifacts now carry signed build provenance and an SBOM.** Every
  published binary and the container image are attested to the workflow,
  commit and runner that produced them, and an SPDX SBOM ships as a release
  asset. Verify a download without trusting the registry:

  ```
  gh attestation verify muximux-linux-amd64 --repo mescon/Muximux \
    --signer-workflow mescon/Muximux/.github/workflows/release.yml
  ```

  Naming the signing workflow asserts *which* workflow built the artifact;
  bare `--repo` only asserts that some workflow in the repository did. See
  [Verifying a Download](https://github.com/mescon/Muximux/wiki/installation#verifying-a-download).

### Changed
- The app catalog now lists **Seerr**, the project Overseerr and Jellyseerr
  are merging into, and Docker discovery recognises the `seerr/seerr` and
  `ghcr.io/seerr/seerr` images. The `linuxserver/overseerr` and
  `fallenbagel/jellyseerr` mappings are unchanged and still report their own
  names -- those tags remain the pre-merge projects.
- Screenshots throughout the README and wiki have been retaken, and the
  mobile view is now documented.

### Security
- **Rejected percent-encoded path traversal.** `http.ServeMux` compares the
  escaped path when deciding whether to redirect, so `..%2f` reached the
  handler with `r.URL.Path` already decoded to contain `../`. Auth bypass
  rules are prefix-matched against that value and the proxy joins it onto
  the app's base path, so an encoded traversal could satisfy an
  `auth_bypass` rule for `/api/*` and still reach a backend path outside
  `/api`. Requests whose decoded path contains a `.` or `..` segment are now
  refused with 400 before authentication runs. Found by a new fuzz target.
- Added fuzz coverage for the content rewriter, script rewriter, identity
  header expansion and backend path join -- the parts of the proxy that
  consume bytes Muximux does not control.
- Added ID token rejection tests for issuer, audience, expiry, signature,
  `alg=none` and nonce, none of which were previously asserted.

### Fixed
- **Dashboard tiles were sized to their labels.** A tile for "Home
  Assistant" came out wider than one for "Pi-hole", so the overview grid was
  visibly ragged and rows failed to line up. Tiles now fill their grid cell.
- **The log viewer's message column collapsed to one character wide**,
  rendering "HTTP request" vertically down the page, one letter per line.
  Any entry carrying a wide attribute list triggered it, which is most HTTP
  entries.
- The mobile navigation button honours `floating_position`; the wiki
  incorrectly stated it was always bottom-right.

## [3.3.1] - 2026-07-28

A discoverability and localisation release. The mouse and link shortcuts
added in 3.3.0 are now documented in the interface itself, and every
remaining English-only string has been translated. Drop-in.

### Added
- **The help modal is now a Quick Reference** (press `?`). Renamed from
  "Keyboard Shortcuts" because it no longer covers only the keyboard: a new
  Mouse & Links section documents right-clicking an app icon to edit it,
  Ctrl/Cmd+Click or middle-click to open an app in a new browser tab, and the
  `/#app` and `/#app1+app2` link forms. These worked in 3.3.0 but were
  invisible unless you read the wiki.

### Changed
- The Quick Reference is wider and its Mouse & Links section spans the full
  width, so rows that previously wrapped across three lines now fit on one.
  The dialog also describes itself to screen readers via its subtitle.

### Fixed
- **The interface is fully translated again.** Every string that was
  English-only is now translated in all 36 other languages: the Quick
  Reference, the keyboard-reordering announcements and slug-conflict warning
  from 3.2.3, and the dynamic tab branding from 3.3.0. All 37 locales carry
  every key.
- The identity-forwarding sentence in the custom-headers help (added in
  3.2.2) had never been translated; it is now present in every language.
- The command palette and keybindings settings still called the help modal
  "Keyboard Shortcuts" in every language, sending anyone looking for the
  mouse shortcuts past the entry that documents them.

## [3.3.0] - 2026-07-27

Three quality-of-life features for getting at your apps faster, plus a
dependency refresh carrying several upstream security fixes. Drop-in: no
config changes required; the new tab branding is opt-in.

### Added
- **Ctrl+Click (Cmd on macOS) or middle-click opens an app in a new browser
  tab**, whatever its open mode. Proxied apps open their `/proxy/` path so
  the Muximux session carries over; direct apps open their configured URL.
- **Right-click an app icon to edit it.** The Edit App modal opens directly,
  pre-filled -- no digging through the settings list to tweak a URL or icon.
  Admin-only; everyone else keeps the browser's native context menu.
- **Dynamic tab title and icon** (Settings -> General, off by default): while
  an app is open, the browser tab shows that app's name and icon instead of
  the dashboard's, so a Muximux tab is recognisable among many. In split
  view the focused panel drives the tab; the overview, logs, and settings
  views restore the defaults.

### Security
- **Dependency refresh with upstream security fixes**: grpc 1.82.1 (xDS
  RBAC / HTTP2 advisories), opentelemetry 1.44.0 (uncapped baggage-header
  parsing, reachable from the HTTP server), dompurify 3.4.12 (sanitizer
  bypass), and brace-expansion 5.0.8 (expansion DoS), plus current minor and
  patch versions across the Go and frontend dependency trees.

Also includes internal release tooling: a release tag is now refused while
dependencies are behind their latest minor/patch, and
`scripts/update-deps.sh` applies the refresh in one verified step.

## [3.2.4] - 2026-07-15

A small release: proxy-header identity forwarding no longer collides with
environment variables, OIDC group-to-admin mapping now works with more
providers (Zitadel project roles, Microsoft Entra), and the interface gains a
Korean translation. Drop-in, no config changes.

### Added
- **Korean (ko) translation**, bringing the interface to 37 languages.
- **`muximux hash --api-key`** generates the SHA-256 `api_key_hash` form
  directly. Plain `muximux hash` still produces a bcrypt hash for a user
  `password_hash`; a bcrypt `api_key_hash` remains accepted and auto-upgrades
  to SHA-256 on first use.

### Fixed
- **Identity-forwarding placeholders no longer collide with environment
  variables.** The `${user}` / `${role}` / `${email}` / `${display_name}` /
  `${groups}` placeholders in a proxy header value are now reserved from the
  config loader's `${VAR}` environment-variable expansion. Previously an
  environment variable that happened to share one of those names was
  substituted at startup and then forwarded for every user, and each startup
  logged a misleading "missing environment variable" warning for the
  placeholders. Both are fixed.
- **OIDC group claims returned as an object are now read (Zitadel).** A
  groups/roles claim shaped as a JSON object -- notably Zitadel's
  `urn:zitadel:iam:org:project:roles` -- had its keys ignored, so
  `admin_groups` never matched. Its keys are now used as the group list.
- **OIDC group claims that appear only in the ID token are now honored
  (Microsoft Entra).** Muximux read user claims only from the userinfo
  endpoint; Entra returns groups only in the ID token, so `admin_groups`
  could never match. The verified ID token's claims are now merged with
  userinfo (userinfo takes precedence).

## [3.2.3] - 2026-07-06

A small, drop-in release. It adds keyboard-accessible reordering for your
apps and groups, fixes a proxy-routing collision that could silently hide an
app, and tightens container-control rate limiting and audit logging. No
config changes required.

### Added
- **Reorder apps and groups from the keyboard.** Every app row and group
  header -- in Settings and in the setup wizard -- now has up and down
  buttons beside the drag handle, so lists can be reordered without a pointer
  drag. Each move is announced to screen readers, and a button is disabled at
  the end of its list.

### Changed
- The gateway backend-URL help text now spells out the address forms it
  accepts (a Docker service name, a LAN / VPN / Tailscale IP, or a public
  host). The README also renames the built-in per-app proxy the "embedding
  proxy", to distinguish it from the optional gateway that can front other
  services on their own subdomains.

### Fixed
- **Two apps that resolve to the same proxy path no longer silently break
  each other.** When two enabled apps produced the same `/proxy/<slug>/`
  path, one route was quietly overwritten and that app became unreachable
  through the proxy. Muximux now rejects the collision when you save and
  flags it in the app form as you type, so you can rename one first.
- App name and URL validation now behaves identically in the add/edit form
  and on the server, so the two can no longer disagree about which values
  are accepted.

### Security
- **Container start/stop/restart is now rate-limited** to 30 actions per
  minute per client, so a script cannot flood the Docker daemon with
  lifecycle calls. Normal use through the dashboard is unaffected.
- **Audit-log entries for discovery configuration changes and Docker imports
  now record the acting user**, not just what changed.

## [3.2.2] - 2026-07-03

A security-focused release. It hardens authentication, the reverse proxy,
and file uploads, and fixes several cases where a proxied backend rendered
incorrectly through Muximux. One small new capability -- identity forwarding
to proxied backends. Drop-in: no config changes required, and existing API
keys migrate themselves.

### Added
- **Forward the signed-in user's identity to proxied backends.** A custom
  proxy header value can now include `${user}`, `${role}`, `${email}`,
  `${display_name}`, or `${groups}`, and Muximux substitutes the current
  user's values before forwarding the request. A backend behind Muximux can
  use this to trust the dashboard's login instead of running its own. Opt-in:
  only headers you configure with these placeholders are affected. See the
  reverse-proxy wiki page.

### Changed (behaviour worth noting)
- **Built-in users are now accepted at gateway sites with a group
  allowlist.** A gateway site with `allowed_groups` previously admitted only
  OIDC users; a built-in user's group memberships are now honoured too. If
  you use `allowed_groups`, built-in users in those groups will start getting
  access.
- **Docker start/stop/restart now respect per-app visibility.** A user who
  cannot see an app (because of its `min_role` or `allowed_groups`) can no
  longer start, stop, or restart its container.
- **`http_action` no longer follows HTTP redirects.** If you configured an
  action whose endpoint responded with a redirect, only the original URL is
  now requested (this closes a server-side request forgery vector). Direct
  webhook targets are unaffected.
- **The app add/edit and Docker-discovery dialogs are now keyboard-
  accessible** -- focus is moved into the dialog and trapped while it is
  open, restored on close, and Escape closes it.
- **The Docker start/stop/restart confirmation shows progress** and stays
  open until the action finishes, instead of closing immediately.

### Security
- **API keys are now hashed with SHA-256 instead of bcrypt.** Verifying an
  API key ran bcrypt before authentication on every request bearing an
  `X-Api-Key`, an unauthenticated CPU-amplification (DoS) vector. Keys are
  high-entropy tokens, so a fast hash is equally brute-force-resistant.
  Existing keys keep working and auto-upgrade on first use -- no rotation
  needed.
- **Uploaded icons are validated by their actual bytes, not the browser's
  declared type**, closing a path where an upload claiming `image/svg+xml`
  but carrying HTML/JS became stored XSS on the dashboard.
- **The About-tab changelog is sanitized** (DOMPurify) before rendering the
  remote update notes.
- **Icon uploads require the `X-Requested-With` header** (`multipart/form-data`
  alone is no longer accepted as a CSRF marker).
- **Container status and health are no longer exposed for apps a user cannot
  see.** The docker-state and app-health endpoints (and their live updates)
  returned the status, image, uptime, and up/down state of every tracked app
  to any signed-in user; they now respect the same `min_role` /
  `allowed_groups` visibility as the rest of the app.
- App, group, and icon colours are validated before being written into an
  inline style, so a colour set via a Docker label can no longer inject
  extra CSS declarations into the dashboard.
- Deleting a user now revokes their active sessions immediately; enabling
  built-in auth no longer briefly stores your password in the browser; and
  `strip_frame_blockers` now scopes framing to the dashboard origin instead
  of removing the protection entirely.

### Fixed
- **Auto-import `sync` no longer removes your apps when a Docker scan fails
  or comes back empty.** A transient daemon error or a momentary empty scan
  could previously delete every auto-imported app and gateway site.
- **Proxied backends that send Brotli, Zstandard, or layered (`gzip, br`)
  compressed responses now render correctly** instead of showing garbled
  content, and legacy `x-gzip` backends keep working.
- **Large proxied responses (over 50 MB) are delivered in full** instead of
  being cut off.
- **Modern single-page apps (Nuxt / Next / SvelteKit) that broke when
  proxied now work** -- Muximux no longer rewrites paths inside a page's
  inline scripts.
- A newly added app starts being health-checked without a restart; colliding
  auto-imported app names are de-duplicated; an invalid `http_action` is
  rejected before it is saved (so it can't block startup); and a Docker
  status indicator no longer briefly reverts after a start/stop/restart.

Also includes internal hardening not visible in normal use: a config-export
data race, resource-cleanup and shutdown-logging fixes, and discovery
internals.

## [3.2.1] - 2026-07-01

A follow-up to 3.2.0's automatic Docker import: auto-import now keeps
gateway-only labels in sync, and the embedded gateway can front self-signed
HTTPS backends. Plus routine dependency maintenance. Upgrading is a drop-in:
no config changes.

### Added
- **Gateway sites can skip backend TLS verification** via a new
  `backend_skip_tls_verify` field (label: `muximux.gateway.skip_tls_verify`,
  or the "Skip backend TLS verification" toggle in Settings -> Gateway). It
  only takes effect when the backend URL is https, and lets the embedded
  gateway front backends that serve a self-signed or otherwise untrusted
  certificate -- Proxmox on `:8006`, for example -- which previously had to
  be reached through an external proxy. The public-facing certificate is
  unaffected.

### Fixed
- Auto-import `update`/`sync` now re-syncs a container's **gateway site**, not
  only its app. Gateway-only label changes -- `muximux.gateway.require_auth`,
  `min_role`, `allowed_groups`, `streaming`, `strip_frame_blockers`,
  `forwarded_headers`, and `skip_tls_verify` -- propagate on the next tick
  without an app field also having to change (the 3.2.0 known limitation).
  Removing a container's `muximux.app.gateway.domain` label reverts its app to
  the direct container URL and drops the now-orphaned gateway site.

### Changed
- Bump npm group (`vite` 8.1.2, `eslint` 10.6.0, `eslint-plugin-svelte` 3.20.0,
  `typescript-eslint` 8.62.1, `tailwindcss` 4.3.2, `@tailwindcss/vite` 4.3.2,
  `@inlang/paraglide-js` 2.20.2)
- Bump `github.com/andybalholm/brotli` from 1.2.1 to 1.2.2
- Bump `docker/build-push-action` from 7.2.0 to 7.3.0
- Bump `docker/setup-qemu-action` from 4.1.0 to 4.2.0
- Bump `golangci/golangci-lint-action` from 9.2.1 to 9.3.0
- Bump `alpine` from 3.23 to 3.24

## [3.2.0] - 2026-06-30

Hands-off Docker discovery. 3.1.0 taught Muximux to read your daemon and import containers as apps with one click; 3.2.0 can do it automatically. Label a container with the `muximux.*` keys you already use, set one flag, and Muximux imports it (and optionally its gateway subdomain) with no manual step. A GitOps-friendly addition that stays off by default.

### Added
- **Automatic import of `muximux.*`-labeled Docker containers**, opt-in via
  `discovery.docker.auto_import` (or the `MUXIMUX_DISCOVERY_AUTO_IMPORT`
  environment variable). Four modes:
  - `off` (default) -- labeled containers stay manual-import suggestions,
    exactly as today.
  - `add` -- auto-import a newly labeled container once; never touch it after.
  - `update` -- add, plus re-sync the app's fields from labels when they change.
  - `sync` -- add and update, plus remove the app (and its gateway site) when
    the container disappears. A full GitOps mirror.
  Enabling any non-`off` mode imports every `muximux.*`-labeled container with
  no review step, including gateway labels that publish a public HTTPS
  subdomain, so it is off by default and only the host operator can turn it on.
  Auto-imported apps are tracked separately from manual ones: the reconciler
  only ever updates or removes what it created. Hand-editing an auto-imported
  app's URL (or removing its labels) detaches it from auto-management so local
  edits win, and `muximux.app.enabled=false` opts a single container out. A
  known limitation: in `update`/`sync`, gateway-only label changes
  (`require_auth`, `min_role`, streaming flags) propagate only when an app
  field also changes. See the Docker discovery wiki page for the full
  reference and the security note.

### Changed
- CI derives `sonar.projectVersion` from the latest git tag so the SonarCloud
  new-code analysis tracks releases instead of a pinned, stale value.

## [3.1.4] - 2026-06-29

A reverse-proxy fix plus routine dependency maintenance. Upgrading is a
drop-in: no config changes.

### Fixed
- Apps whose JavaScript contains the literal text `integrity="..."` or
  `crossorigin="..."` rendered blank when accessed through the built-in proxy.
  Bazarr is one example: its bundle builds a CSS selector
  `'[crossorigin="' + a + '"]'`. The proxy's HTML integrity/crossorigin
  attribute stripper was being applied to JavaScript as well as HTML, where it
  matched those words inside string literals and deleted bytes, corrupting the
  bundle so the browser could not parse it. The script path now neutralises
  only webpack's runtime SRI and never the HTML attribute form; HTML rewriting
  is unchanged. Thanks to @paulo-roger for the detailed report (#371).

### Changed
- Bump npm group (`svelte` 5.56.4, `vite` 8.1.0, `@inlang/paraglide-js` 2.20.1,
  `typescript-eslint` 8.62.0, `eslint` 10.5.0, `svelte-check` 4.7.1,
  `@vitest/coverage-v8` 4.1.9, `@testing-library/svelte` 5.4.2, `globals` 17.7.0,
  `@tailwindcss/vite` 4.3.1, `svelte-dnd-action` 0.9.70, `undici` 7.28.0)
- Bump `github.com/coreos/go-oidc/v3` from 3.18.0 to 3.19.0
- Bump `actions/checkout` from v6 to v7
- Bump `actions/setup-go` from 6.4.0 to 6.5.0
- Bump `softprops/action-gh-release` from 3.0.0 to 3.0.1
- Bump `codecov/codecov-action` from 6.0.1 to 7.0.0
- Bump `SonarSource/sonarqube-scan-action` from 8.1.0 to 8.2.0
- Bump `github/codeql-action` from 4.36.1 to 4.36.2

## [3.1.3] - 2026-06-11

A correctness release for the reverse proxy, with documentation and tooling
fixes surfaced by an internal audit. Upgrading is a drop-in: no config changes.

### Fixed
- Streaming responses (Server-Sent Events, live logs, slow downloads) were
  severed once `proxy_timeout` elapsed, even while data was still flowing. The
  proxy write deadline now resets on every write, so it bounds idle time
  between writes rather than total response duration -- a backend that keeps
  streaming within the timeout is no longer cut off.
- Apps served from a subpath (an app whose URL ends in e.g. `/admin`) had their
  `/api` requests routed to the backend root instead of under the mount prefix,
  returning 404. `/api` paths are now prefixed with the app's path like every
  other request. Root-mounted apps are unaffected.
- The runtime interceptor's injected `<base>` tag was anchored at the proxy
  root on every page, so relative asset paths (e.g. `img.png`) on a non-root
  page resolved against the wrong directory. The base is now anchored at the
  document's own directory.
- The config import/preview validator rejected `session_max_age` and
  `proxy_timeout` values using the documented day suffix (e.g. `7d`), even
  though the running server accepts them. Both paths now share one duration
  parser, so an exported config round-trips through import.

### Changed
- Removed the `icons.dashboard_icons.enabled` and `mode`
  (`on_demand`/`prefetch`/`offline`) keys from the configuration reference and
  the icons page. They were never read by the code; only `cache_dir` and
  `cache_ttl` take effect.
- The frontend coverage figure is now explicitly scoped to the unit-tested
  `src/lib` and `src/components` surface, with the app shell (`App.svelte`,
  `main.ts`, `src/routes`) excluded and documented as such in
  `web/vitest.config.ts`. README and CONTRIBUTING wording updated to match, and
  CONTRIBUTING now notes the one-time `git config core.hooksPath .githooks` step.
- Bumped the Go and npm dependency groups, the frontend build image to
  `node:26-alpine`, and several GitHub Actions to current versions.

## [3.1.2] - 2026-05-28

A packaging fix for ARM users. The `linux/arm64` Docker image published for 3.1.0 and 3.1.1 actually contained an amd64 binary, which runs only under QEMU emulation on a real arm64 host (Raspberry Pi, Apple Silicon, ARM servers) and can crash on startup. If you run Muximux on amd64 you were unaffected. This release republishes a correct arm64 image and adds a release-time guard so the problem cannot recur silently. There are no application changes -- upgrading is a drop-in image pull.

### Fixed
- The `linux/arm64` Docker image shipped an amd64 binary (a regression in
  3.1.0, also present in 3.1.1). A default value on the predefined
  `TARGETARCH` build argument shadowed BuildKit's per-target value, so the
  cross-compile produced an amd64 binary for every platform while the image
  metadata still reported `arm64` -- which is what made it easy to miss. The
  arm64 image now contains a native arm64 (AArch64) binary. Thanks to
  @jaredjxyz for the diagnosis and fix (#355).

### Changed
- The release workflow now verifies, after building, that each platform
  image embeds a binary whose architecture matches the image platform
  (amd64 -> x86-64, arm64 -> AArch64) and fails the release if they ever
  diverge again.

## [3.1.1] - 2026-05-27

A refinement release for the Docker story that headlined 3.1.0. Discovery already imported your containers; now Muximux can show their live state and **start / stop / restart them right from the overview**. There's also a new **webhook-style button** (`http_action`) for apps that should fire a request instead of opening a page, plus a few discovery and behaviour fixes.

### Start, stop, and restart your containers from the dashboard

3.1.0 read your daemon and imported containers as apps. 3.1.1 lets you act on them. Docker-tracked apps on the overview now carry a small status dot -- red when stopped, amber when unhealthy or paused, blue when restarting, and nothing at all when a container is running happily, so the page stays quiet. Hover a card and the controls slide in below it: **Start** when the container is stopped, **Stop** and **Restart** when it's running. On a phone the buttons are always visible. They sit below the card, outside the area that opens the app, so you can't fat-finger "stop" when you meant to open something.

This is **off by default** and takes two deliberate steps to turn on, so a read-only dashboard can never mutate your containers by accident:

1. Mount the Docker socket read-write -- in `docker-compose.yml`, change the socket line to `- /var/run/docker.sock:/var/run/docker.sock:rw` (the default ships `:ro`).
2. Set `discovery.docker.lifecycle_enabled: true` in `config.yaml`, or tick "Enable container lifecycle controls" under **Settings -> Discovery** (the checkbox stays disabled until the socket is writable).

By default only **admins** see the controls. Widen that with `discovery.docker.lifecycle_min_role` (`admin` / `power-user` / `user`) and optionally restrict to groups with `discovery.docker.lifecycle_allowed_groups`. Even fully enabled, Muximux only starts, stops, and restarts the containers it already tracks -- it never pulls or builds images, creates or destroys containers, execs into them, or touches networks and volumes. Every action, and every denied attempt, lands in the audit log. Want the state dots in the sidebar too? Set `discovery.docker.health_badge_placement: overview_and_nav` (default `overview`; `off` hides them everywhere).

### Webhook-style app buttons (`http_action`)

Some "apps" are really just an action -- trigger a backup, kick off a CI job, poke a webhook. Give an app `open_mode: http_action` and clicking it fires an HTTP request (configurable method + headers) through a server-side relay instead of opening a page. Optionally prompt for confirmation first (`http_action_confirm`), or silence the result toast for fire-and-forget actions (`http_action_show_toast`). Every fire is audit-logged. The same settings are available as Docker discovery labels (`muximux.app.http_action_method`, `...headers`, `...confirm`, `...show_toast`) for GitOps setups.

### Added
- New `open_mode: http_action` for app entries -- click fires a configurable
  HTTP request (method + headers) against the app's URL instead of opening
  a page. Server-side relay, audit-logged, per-app confirmation flag,
  per-app silent fire-and-forget flag.
- Four GitOps labels for http_action apps: `muximux.app.http_action_method`,
  `muximux.app.http_action_headers`, `muximux.app.http_action_confirm`,
  `muximux.app.http_action_show_toast`.
- Container lifecycle controls on the overview page. Permitted users can
  start, stop, and restart Docker-tracked containers. Disabled by default;
  requires a writable Docker socket mount (`:rw`) plus
  `discovery.docker.lifecycle_enabled: true`. Who may use the controls is
  set via `discovery.docker.lifecycle_min_role` (default `admin`) and
  `discovery.docker.lifecycle_allowed_groups`. Every action and every
  denied attempt is audit-logged.
- Live Docker state shown as a quiet status dot on Docker-tracked apps
  (red stopped, amber unhealthy/paused, blue restarting; none when
  running-and-healthy), propagated over the WebSocket (`docker_state_changed`
  event). Placement is configurable via
  `discovery.docker.health_badge_placement` (off / overview / overview_and_nav).
- Translations: the new 3.1.1 interface strings are localized across all 35
  supported languages (previously many fell back to English). Russian (`ru`)
  is a full community translation contributed by @fgor09, reviewed and
  corrected.

### Changed
- The Docker socket mount stays `:ro` by default. Container lifecycle
  controls are strictly opt-in: they require switching the mount to `:rw`
  and setting `discovery.docker.lifecycle_enabled: true`. The 3.1.0 contract
  that the default configuration only reads container metadata still holds.
- **Docker discovery is lenient about container-name prefixes.** A container named `homelab-sonarr`, `homelab_radarr`, or `prod.plex` now picks up the matching catalog entry just like a bare `sonarr` / `radarr` / `plex` container would. The matcher tokenises the container name on `-`, `_`, `.` and looks for any token that exactly matches a known app key (with an adjacent-pair fallback for multi-word images like `home-assistant`). Exact-token comparison prevents false-positives like `transmissionic` reading as `transmission`.
- **Muximux's own container is filtered out of the Discover suggestions.** Any container whose image or name contains `muximux` is skipped at scan time, so importing-yourself-as-an-app (and the resulting iframe loop) is no longer something an operator can accidentally do.
- `open_mode: redirect` now actually navigates the window to the app URL.
  Previously it was an unintentional alias for `iframe` -- the badge said
  redirect but the behavior was identical. Operators using `redirect` and
  expecting iframe behavior should change to `iframe`.

### Fixed
- With `navigation.auto_hide` enabled, the navigation now starts collapsed
  on page load instead of staying expanded until the cursor entered and
  left it (it still reveals immediately if the cursor is already over the
  navigation on load). Thanks @jaredjxyz (#347).

## [3.1.0] - 2026-05-17

The big one. Two new features that probably matter more than any single 3.0.x point release: Muximux can now **discover Docker containers** and import them as apps with one click, and it can act as a **single-sign-on gate** in front of gateway-hosted subdomains. Plus a healthy round of catalog updates, hardening, and dependency bumps.

### Stop hand-typing your homelab into config.yaml

If you run your apps in Docker (and let's be honest, you do), v3.1.0 will read your daemon and offer to do the boring part for you.

Open **Settings -> Discovery**, hit "Discover apps", and Muximux enumerates every running container, matches them against a curated catalog of ~30 self-hosted apps (Sonarr, Radarr, Plex, Jellyfin, qBittorrent, SABnzbd, Grafana, Portainer, Uptime Kuma, Seerr, the works), and shows you a list with sensible defaults: name, icon, port, URL. Tick the ones you want, hit Import, done.

Containers that *aren't* in the catalog still show up. They land with a "low confidence" chip, a name auto-derived from the container's name, and a per-row icon picker so you can finish the job without leaving the modal. No more "what did I name that thing again" while flipping between `docker ps` and the settings panel.

Each row lets you pick **how** the app gets exposed:

- **Direct** -- the menu link goes straight to the container's URL. Works when the dashboard machine can reach the container's IP and the app doesn't set `X-Frame-Options`.
- **Proxy** -- Muximux's built-in reverse proxy serves the app at `/proxy/<slug>`, rewriting paths and stripping iframe-busting headers. The "it just works" option for stubborn apps.
- **Gateway** -- registered as a Caddy gateway site on a subdomain (e.g. `sonarr.example.com`), with automatic Let's Encrypt. Useful when you also want the app reachable from outside Muximux.

A background **refresh poller** keeps imported URLs current. If a container's IP shifts (compose restart, network rotation, ESXi migration), Muximux re-resolves it and updates `config.yaml`. If the new shape would break Caddy, Muximux rolls back to the working one and shows a divergence banner in the UI with the actual error so you can see what happened. No more "where did my Sonarr go?"

```yaml
# Minimal opt-in (Docker socket mounted into the muximux container):
discovery:
  docker:
    enabled: true
    endpoint: unix:///var/run/docker.sock   # or tcp://host:2376 for remote daemon
    network_strategy: container_ip          # or "container_dns" / "host_port" / "host_docker_internal"
    refresh_interval: 60s
```

Socket permissions are handled automatically. The container entrypoint stats the bind-mounted socket at boot, picks up its group ownership from the host, and adds the runtime user to a matching group inside the container before dropping privileges - so the non-root muximux process can actually read the socket. No `DOCKER_GID` env var, no `group_add`, no hunting for the right number. Just mount the socket and the discovery panel works. (Rootless Docker / socket-proxy setups: `DOCKER_SOCKET` and `DOCKER_GID` overrides are available, see the wiki.)

Apps that ship `muximux.*` labels on the container get a green "high confidence" badge, and a fully-labelled container now drops straight into a fully-configured app with no post-import editing - the "GitOps your apps" pattern. 27 labels in total span four groups:

- *Tracking:* `muximux.discovery.id` keeps the tracking key stable across `docker-compose --force-recreate` and swarm task reschedules.
- *App fields* (the menu entry): name, icon, group, port, scheme, path, health, color, order, default, open_mode, proxy, proxy_skip_tls_verify, min_role, allowed_groups, permissions, allow_notifications, shortcut, enabled.
- *Gateway routing:* `muximux.app.gateway.domain` opts the service into a subdomain entry; `muximux.gateway.{tls,streaming,strip_frame_blockers,forwarded_headers,require_auth,min_role,allowed_groups}` configures the gateway site, including the new 3.1.0 auth gate.

Full reference + per-platform setup is on the [Docker Discovery wiki page](https://github.com/mescon/Muximux/wiki/docker-discovery#labels-on-your-containers). Unknown `muximux.*` labels are surfaced in the modal's per-row notes so typos are visible rather than silently ignored.

Multi-platform parity: Linux and macOS use the conventional `/var/run/docker.sock` endpoint (auto-filled if blank); Windows uses `npipe:////./pipe/docker_engine` via native named-pipe support added in 3.1.0. Operators don't need to set `endpoint:` at all in `config.yaml`.

Discovered entries show up with a "managed by discovery" badge on the App / Gateway-site edit forms. The source-of-truth fields (URL, container ID, image) are read-only by default -- click **Detach** to take ownership manually. The next scan offers a one-click re-link if you change your mind.

### Single sign-on across all your gateway subdomains

Until now, gateway sites in Muximux were a pure reverse proxy: open `sonarr.example.com` and you hit Sonarr directly. v3.1.0 lets you optionally put **Muximux's login** in front of any gateway site, turning Muximux into a forward-auth gate.

Useful when:

- You're exposing apps that lack their own auth (Plex's web admin, Grafana with anonymous access, a custom Flask thing).
- You want one login to authorise access to N gated subdomains -- Muximux's session cookie does the SSO.
- You want defence in depth in front of an app that *has* auth but you'd rather not test that surface from the public internet.

Enable per site with two new fields:

```yaml
server:
  session_cookie_domain: ".example.com"   # required for cookie scope across subdomains
  tls:
    domain: "muximux.example.com"
  gateway_sites:
    - domain: sonarr.example.com
      backend_url: http://10.0.0.5:8989
      tls: auto
      require_auth: true                  # gate this site
      min_role: user                      # optional; "user" / "power-user" / "admin"
      allowed_groups: [family, admins]    # optional; case-insensitive; admins bypass
```

The flow: a request hits `sonarr.example.com`, Caddy asks Muximux "is this visitor allowed?", and Muximux checks the session cookie plus the per-site permission rules. Allowed visitors get forwarded to the backend with `X-Muximux-User` and `X-Muximux-Role` headers attached, in case the backend wants to honour them. Anonymous visitors are redirected to the Muximux login page and bounced back to the original URL after signing in. Signed-in visitors who don't meet the role / group bar get a small "you're signed in but lack permission" page that names which check they failed. Every decision is audit-logged so you can review who reached what.

Logout (`/logout` on Muximux) invalidates the cookie across **all** gated subdomains at once -- one click, fully signed out everywhere.

Topology requirement: every gated site needs to be a subdomain of `session_cookie_domain`, otherwise the browser won't send the cookie across to it. Muximux's config validator enforces this at startup and refuses to start with a specific error pointing at the offending site, so misconfigurations fail loudly instead of silently looping visitors between the gate and the login page.

Full topology, troubleshooting matrix, and audit log format on the new [Gateway Auth Gate](https://github.com/mescon/Muximux/wiki/gateway-auth) wiki page.

You don't have to hand-edit `config.yaml` to bootstrap any of this either. The Gateway tab notices when you tick **Require Muximux login** without a cookie scope configured and surfaces an inline editor right in the warning -- type the parent domain (placeholder is auto-derived from the site you're editing), click **Set cookie scope**, and Muximux saves it for you. The warning then becomes a green "restart to take effect" nudge.

### One more thing: running on :80 / :443 without root

If you've wanted to put Muximux directly on the public internet without running it as root or stacking a second reverse proxy in front, you now have two clean paths:

- Grant the binary the Linux capability to bind privileged ports (`setcap CAP_NET_BIND_SERVICE+eip /path/to/muximux`). Recommended for production - least privilege.
- Set `server.gateway_listen: ":8443"` (or any other unprivileged port). All gateway sites now serve over plain HTTP on that port, and you put your existing reverse proxy (Cloudflare Tunnel, an upstream Traefik, an external Caddy) in front to terminate TLS. Sites with `tls: custom` still serve their own HTTPS on the high port if you prefer to keep TLS at Muximux's Caddy.

If you try to bind 80/443 without either being in place, Muximux exits at startup with a clear error naming both fixes - no more digging through stack traces to figure out what went wrong.

### Catalog updates

- **Readarr** -- now annotated as EOL. The upstream project was archived; the catalog entry points users at active alternatives (Calibre-Web, Kavita) so new imports don't land on a dead app. Existing apps keep working; the annotation is informational.
- **Seerr** -- `sct/overseerr-telegram-bot`, `sct/overseerr`, `linuxserver/overseerr`, and `fallenbagel/jellyseerr` are now merged under a single **Seerr** catalog entry, reflecting the upstream project merger. One icon, one name, one set of defaults regardless of which image you're running.
- **Huntarr** -- removed from the onboarding catalog after an upstream supply-chain compromise (see the security advisories referenced in #333). Existing apps named "Huntarr" in your `config.yaml` keep working as a generic custom app, but the catalog will no longer suggest it as a one-click add. If you currently run Huntarr, the upstream guidance is to remove the container.
- **Tracearr** added to the **Media** group: real-time stream monitoring for Plex / Jellyfin / Emby with import from Tautulli or Jellystat.
- **Catalog breadth expansion.** 25 new entries across the onboarding picker reflecting commonly-deployed homelab apps:
  - *Media:* Jackett, Maintainerr, Wizarr.
  - *Downloads:* Notifiarr.
  - *System:* Dockge, Loki, InfluxDB, Gatus, Cloudflared, Headscale, Zigbee2MQTT, Mosquitto, Node-RED, OctoPrint.
  - *Utilities:* Forgejo, Firefly III, Actual, Linkwarden, Memos, Karakeep, Tandoor, Filebrowser, SearXNG, LLDAP, Pocket ID, CyberChef.
  - *AI:* AnythingLLM, LibreChat.

Resolves #333.

### Breaking changes

- **`server.gateway:` (the Caddyfile path) is no longer supported.** On first boot under 3.1.0 Muximux converts your existing Caddyfile to the new `server.gateway_sites:` YAML automatically and saves backups of both files with a `.pre-3.1.0.bak` suffix. Subsequent boots are clean. If your Caddyfile uses something the structured form can't represent (custom matchers, third-party plugins), Muximux won't silently rewrite it - run `muximux migrate-gateway /path/to/sites.Caddyfile > sites.yaml` to see what's blocking the auto path and finish the migration by hand. You can also rebuild your sites visually in **Settings → Gateway**.

### Migration notes

Drop-in upgrade from 3.0.x. The legacy `server.gateway:` Caddyfile is auto-converted on first boot (see Breaking changes); both new big features (Docker discovery, auth gate) are strictly opt-in.

- **Docker discovery** stays dormant unless you set `discovery.docker.enabled: true` and reachable `endpoint:` in `config.yaml`. Existing apps are untouched and never get a "managed by discovery" badge until you import them through the modal.
- **Gateway auth gate** only activates on sites that set `require_auth: true`. Existing `gateway_sites:` entries keep their pure reverse-proxy behaviour. The new top-level `server.session_cookie_domain:` field is optional; setting it has no effect on non-gated sites or on the dashboard itself.
- **`server.gateway_listen:`** is optional. Leave it unset to keep the previous behaviour (gateway sites bind to `:443` / `:80` and need either root or `CAP_NET_BIND_SERVICE`).
- **Readarr / Seerr catalog renames** only affect *new* discovery imports. Existing apps named "Overseerr", "Jellyseerr", or "Readarr" keep their names, icons, and URLs; the catalog rename is metadata-only.
- **Config validation** is now run on every `PUT /api/config` (Settings save), not just at startup. A bad `session_cookie_domain` / gated-site pairing is now rejected with HTTP 400 instead of being persisted and failing the next boot. This is strictly more defensive; configurations that loaded successfully before will continue to save successfully.

### Added
- **Gateway sites are now declarative YAML.** Define them under `server.gateway_sites:` in `config.yaml` with per-site TLS mode, proxy headers, streaming flag, iframe-blocker stripping, and (new in 3.1.0) the auth-gate fields. Edit them from **Settings -> Gateway** without dropping into a Caddyfile. The legacy `server.gateway:` Caddyfile path is gone in this release; clean Caddyfiles are auto-migrated on boot (with `.pre-3.1.0.bak` backups), and `muximux migrate-gateway <caddyfile>` is available for the lossy cases the auto path refuses to silently rewrite.
- **Onboarding wizard now configures Docker discovery.** The apps step gained a "Have Docker?" opt-in card with endpoint and network-strategy fields. Ticking the box and finishing onboarding writes the discovery config so **Settings -> Discovery** lands ready to scan; the actual import still happens there.
- **`govulncheck` and `golangci-lint`** now run as part of the local pre-push hook. Skipped cleanly if you don't have them installed; block the push if either reports something when you do.

### Changed
- **All dependencies refreshed.** Caddy 2.11.3, latest `golang.org/x/crypto` and `x/term`, the npm group (Vite, vitest, tailwindcss, svelte-sonner, eslint, kysely and others), and the GitHub CodeQL action all bumped to current latest. Seven Dependabot PRs absorbed locally before the tag so the post-release inbox stays quiet.

### Security
- **Caddy 2.11.3 ships upstream security patches.** A fastcgi-execution bypass (PHP / FrankenPHP issue), a more thorough fix for the [vars module advisory](https://github.com/advisories/GHSA-m2w3-8f23-hxxf), and two admin-socket auth-bypass fixes all land in this release because we follow Caddy's stable line.
- **Forward-auth endpoint is now loopback-only.** `/api/auth/forward` (the receive side of Caddy's `forward_auth` directive) checks the caller's `RemoteAddr` and rejects anything that isn't a loopback address. This prevents a public visitor from probing session validity or gateway-site configuration by hitting the endpoint directly. Caddy's in-process forward_auth call always arrives over `127.0.0.1` so the change is transparent for normal use.
- **Hardened login-redirect URL construction.** The `next=` parameter on the auth-gate's login redirect is now rebuilt from the config-validated `gateway_sites[].domain` rather than the raw `X-Forwarded-Host` header. Only the port suffix (legitimate when `gateway_listen` is set) is inherited from the request. Defence in depth against any future regression that might widen the upstream host-validation check.
- **Config-API validation** is now strict-equivalent to startup: a malformed `session_cookie_domain` or gated-site pairing PUT through the Settings API is rejected with HTTP 400 and rolled back in memory before it can be persisted.

## [3.0.32] - 2026-04-30

Per-app group-based access control. Apps can now declare an `allowed_groups: [...]` allowlist; only users in at least one of those groups see and reach the app. Resolves #326.

### Added
- New `allowed_groups: []string` field on each app config. Empty or missing means no group gate (current behavior). When set, a non-admin user must belong to at least one matching group; matching is case-insensitive. Stacks with `min_role`: both gates must pass.
- Built-in user records gained an optional `groups: []string` field, editable in **Settings -> Security -> Users** next to the role selector. The change persists on blur.
- New **Allowed groups** input on the App edit form (comma-separated), so admins can wire up filtering without touching `config.yaml`.
- OIDC users now carry their `groups_claim` value through the session so per-app filtering can match against it. Forward-auth users similarly carry their `Remote-Groups` header value through. Admins still bypass the group gate the same way they bypass `min_role`.
- Authentication wiki gained a "Per-App Group Filtering" section explaining the rules, the source-of-truth for each auth method, and how a misconfigured IdP fails closed (invisible) rather than open.

API Key management UI plus per-provider OIDC and forward-auth setup guides covering Microsoft Entra ID, Keycloak, Authentik, Pocket ID, Zitadel, Google, Authelia, and Cloudflare Access.

### Added
- **Settings > Security > API Key** lets admins generate, rotate, and delete the instance-wide API key from the dashboard. The plaintext is shown exactly once after generation; afterwards only the bcrypt hash lives on disk. The previous flow (write `api_key_hash` to `config.yaml` by hand or via `muximux hash`) still works and the UI surfaces the result of either path. Resolves the comment from #321 about the missing UI.
- Authentication wiki gained a second worked example showing how to expose a proxied app's webhook endpoint (for example a CI tool's GitHub receiver) to an external service via `auth_bypass` + `require_api_key: true`, with notes on how the proxied app's own `X-Api-Key` header semantics interact with Muximux's.
- Step-by-step setup guides for eight identity providers, each with the IdP-side configuration, matching `config.yaml`, validation steps, and a troubleshooting table: Microsoft Entra ID, Keycloak, Authentik, Pocket ID, Zitadel, Google, Authelia (forward auth or OIDC), Cloudflare Access (forward auth). Linked from the wiki sidebar, the README, and the central authentication page.

## [3.0.30] - 2026-04-20

Notification bridge fixes for mobile and HTTP-origin Muximux installs (follow-up to #320 test results).

### Fixed
- Notifications from embedded apps now work on Android Chrome, Samsung Browser, and mobile Firefox. The bridge renders through `ServiceWorkerRegistration.showNotification()` instead of the `Notification` constructor, which mobile browsers don't implement.
- Notification clicks on mobile route back to the right app. The service worker posts the target app name to the active window client and the bridge calls `selectApp` on receipt.
- The proxy-injected `Notification` shim no longer lies about permission. It starts at `"default"`, queries the parent via `postMessage`, and forwards `requestPermission()` to the top-level window so the real browser prompt appears at Muximux's origin. Apps that read `Notification.permission` before sending see the actual state instead of a hardcoded `"granted"`.

### Changed
- Apps wiki documents the HTTPS requirement and the iOS Safari PWA-install caveat for notifications.
- `golangci-lint run` on the repo now reports zero issues -- eleven pre-existing false positives (test fixtures, ASCII-range byte conversions, trusted-content writes) got narrow `//nolint` comments with actual reasons so new contributions start from a clean baseline.

## [3.0.29] - 2026-04-19

A security-heavy release plus an appearance API for embedded apps.

### Appearance API for embedded apps
New `GET /api/appearance` returns active language, theme id, and a curated palette of CSS variables so embedded apps can style themselves to match Muximux. Proxied apps inherit the session cookie; external apps authenticate with `X-Api-Key`. Resolves #321.

### Built-in theme renamed to "Muximux"
`dark` / `light` theme ids are now `muximux` / `muximux-light` to match the `<family>` / `<family>-light` pattern used by every other theme. `config.theme.family` stays `default` -- existing configs load unchanged. If you have hand-written selectors targeting `[data-theme="dark"]`, update them.

### First-run setup is no longer a race
The onboarding wizard and "Restore from Backup" flow now require a one-time setup token generated on first boot. Find it in server logs (`Generated new setup token`) or at `<dataDir>/.setup-token`. Doesn't affect upgrades.

### Security audit
Full review between v3.0.28 and this release. Highlights: session cookies stripped from proxied backends, 7-day absolute session lifetime, admin-scoped WebSocket events no longer leak to regular users, login timing equalized + rate-limiter hardened against `X-Forwarded-For` spoofing, OIDC requires `id_token` + PKCE by default, SVG icons download instead of rendering, CR/LF blocked in proxy headers, gzip bombs capped, tighter CSP (`frame-ancestors`, `form-action`), HSTS on TLS. See the [security wiki](https://github.com/mescon/Muximux/wiki/security) for the full posture.

### Fixed
- Pull-to-refresh on mobile waits for the real iframe `load` event (capped at 10s) instead of a hard-coded 1s timeout.
- Frontend no longer loops on "Unexpected token '<'" when the backend returns HTML error pages.
- Toast messages no longer show raw reverse-proxy 502 HTML.
- Theme files are written atomically; a crash mid-write no longer leaves a truncated `.css`.
- Setup and restore are transactional: disk-write failures roll back in-memory config.
- Admin cannot demote the last remaining admin.
- Config imports reject unknown fields and validate durations / auth methods / `open_mode` / `min_role` up front.

### Changed
- API key docs rewritten -- it's only useful on allowlisted paths (`/api/appearance` + per-app `auth_bypass`). Mutating `/api/*` still requires a session cookie. See [authentication wiki](https://github.com/mescon/Muximux/wiki/authentication#api-key-authentication).
- WebSocket upgrades require a matching `Origin` header.
- Forward-auth admin-group matching is case-insensitive (matches OIDC).
- Bcrypt target cost 10 → 12. Accounts silently re-hash on next login.
- Forward-auth and OIDC providers shut down cleanly on restart.

## [3.0.28] - 2026-04-18

Your embedded apps can finally do the things they couldn't before.

### Let your apps actually use the camera, microphone, and friends

If you've ever tried embedding a video meeting app, a scanner, a passkey login, or anything that wants access to the camera, microphone, or geolocation, you've probably been greeted with "Permission denied". That's the browser being cautious: by default, sensitive features are off-limits to anything running inside an iframe, no matter what.

v3.0.28 adds a per-app `permissions` setting. Pick what the app is allowed to use (camera, microphone, geolocation, fullscreen, screen capture, clipboard, audio autoplay, MIDI, payments, passkeys, picture-in-picture, wake lock, USB, serial, HID) and Muximux delegates that permission to the iframe. There's a settings panel with a checkbox for every supported feature, each with a hover tooltip that explains what it does and a link to full MDN docs.

If you just want the embedded app to have everything, set `permissions: [all]` in your YAML (or click "Allow all permissions" in the settings). New permissions Muximux adds in future releases automatically get included.

### Notifications from embedded apps, finally

Browsers block the Web Notifications API in cross-origin iframes. Your self-hosted app might have notifications working perfectly when you open it directly, then go completely silent the moment it's embedded in Muximux.

There's now a notification bridge that fixes this. Enable `allow_notifications: true` on an app and it can trigger real browser notifications that appear under Muximux's own origin.

Two tiers, depending on whether the app is proxied:

- **Proxied apps (`proxy: true`):** transparent. No code changes needed. Muximux intercepts calls to the standard `new Notification(...)` API inside the iframe and routes them through the bridge. Most apps that already support notifications when opened directly will start working.
- **Non-proxied apps:** the app needs to explicitly post a message to Muximux with `window.parent.postMessage({ type: 'muximux:notify', title, body, tag }, '*')`. This is a small code change but unavoidable: browsers block cross-origin code injection, so Muximux can't reach into the iframe to install the shim.

Click a notification and Muximux switches to the app that sent it. There's a short rate limit (one notification per app every 2 seconds) and some anti-spoofing guardrails: the notification icon always comes from the app's configured icon, and clicks always go to the app in Muximux. An embedded app can't dress its notification up as another app, or use a notification click to redirect you somewhere unexpected.

Resolves #320.

### Changed
- Document-level `Permissions-Policy` header now permits delegatable features for iframe delegation (was `camera=(), microphone=(), geolocation=()`). Muximux's own JS does not call these APIs, so widening the policy does not broaden Muximux's attack surface. Per-app iframe `allow` attributes remain the effective gate.
- Bump `github.com/jackc/pgx/v5` from 5.8.0 to 5.9.0 to fix a memory-safety vulnerability (critical)
- Bump npm group (svelte 5.55.4, vite 8.0.8, vitest 4.1.4, @vitest/coverage-v8 4.1.4, @inlang/paraglide-js 2.16.0, globals 17.5.0, typescript-eslint 8.58.2)
- Bump `actions/upload-artifact` from 7.0.0 to 7.0.1
- Bump `softprops/action-gh-release` from 2.6.1 to 3.0.0
- Bump `github/codeql-action` from 4.35.1 to 4.35.2
- Bump `docker/build-push-action` from 7.0.0 to 7.1.0
- Bump go-dependencies group (2 updates)

## [3.0.27] - 2026-04-12

### Security
- Bump OpenTelemetry OTLP HTTP exporters to v1.43.0 -- fixes unbounded HTTP response body reads in `otlptracehttp` and `otlpmetrichttp`

### Changed
- Bump `github.com/coreos/go-oidc/v3` from 3.17.0 to 3.18.0
- Bump `go.opentelemetry.io/otel/sdk` from 1.40.0 to 1.43.0
- Bump `go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp` from 0.16.0 to 0.19.0
- Bump `go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp` from 1.40.0 to 1.43.0
- Bump `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp` from 1.40.0 to 1.43.0
- Bump `docker/login-action` from 4.0.0 to 4.1.0
- Bump npm dependencies (svelte, vite, vitest, eslint, tailwindcss, and others)

## [3.0.26] - 2026-04-07

### Security
- Bump `vite` from 8.0.1 to 8.0.5 -- fixes path traversal in optimized deps `.map` handling, `server.fs.deny` bypass with queries, and arbitrary file read via dev server WebSocket
- Bump `github.com/go-jose/go-jose/v3` from 3.0.4 to 3.0.5 -- fixes panic in JWE decryption
- Bump `github.com/go-jose/go-jose/v4` from 4.1.3 to 4.1.4 -- fixes panic in JWE decryption
- Bump `picomatch` from 4.0.3 to 4.0.4 -- fixes method injection in POSIX character classes
- Fix `brace-expansion` and `yaml` moderate vulnerabilities via npm audit fix

### Changed
- Bump `typescript` from 5.9.3 to 6.0.2
- Bump `svelte` from 5.54.0 to 5.55.1
- Bump `eslint` from 10.0.3 to 10.1.0
- Bump `eslint-plugin-svelte` from 3.15.2 to 3.16.0
- Bump `jsdom` from 29.0.0 to 29.0.1
- Bump `svelte-check` from 4.4.5 to 4.4.6
- Bump `marked` from 17.0.4 to 17.0.5
- Bump `@inlang/paraglide-js` from 2.15.0 to 2.15.1
- Bump `@vitest/coverage-v8` from 4.1.0 to 4.1.2
- Bump `typescript-eslint` from 8.57.1 to 8.58.0
- Bump `actions/setup-go` from 6.3.0 to 6.4.0
- Bump `github/codeql-action` from 4.33.0 to 4.35.1
- Bump `codecov/codecov-action` from 5.5.2 to 6.0.0
- Bump `SonarSource/sonarqube-scan-action` from 7.0.0 to 7.1.0

## [3.0.25] - 2026-03-22

### Added
- Configurable overview button -- choose between hidden, Muximux logo, house icon, or any custom icon via a visual selector in Settings > Navigation
- Collapsible toolbar for top and bottom navigation -- utility buttons (logs, refresh, split view) collapse behind a cogwheel that reveals on hover, matching the existing sidebar footer drawer pattern; controlled by the "Collapsible Toolbar" toggle in settings

### Changed
- Bump `vite` from 8.0.0 to 8.0.1
- Bump `@tailwindcss/vite` from 4.2.1 to 4.2.2
- Bump `vitest` from 4.0.18 to 4.1.0
- Bump `@inlang/paraglide-js` from 2.14.0 to 2.15.0
- Bump `@sveltejs/vite-plugin-svelte` from 6.2.4 to 7.0.0
- Bump `jsdom` from 28.1.0 to 29.0.0
- Bump `svelte` from 5.53.10 to 5.54.0
- Bump `typescript-eslint` from 8.57.0 to 8.57.1
- Bump `@vitest/coverage-v8` from 4.0.18 to 4.1.0
- Bump `actions/upload-artifact` from 6.0.0 to 7.0.0
- Bump `softprops/action-gh-release` from 2.5.0 to 2.6.1
- Bump `github/codeql-action` from 4.32.6 to 4.33.0
- Bump `golang.org/x/crypto` from 0.48.0 to 0.49.0
- Bump `google.golang.org/grpc` from 1.79.1 to 1.79.3
- Bump `github.com/smallstep/certificates` from 0.30.0-rc3 to 0.30.0
- Bump `flatted` from 3.3.3 to 3.4.2
- Bump `kysely` and `@inlang/sdk`
- Bump `undici` from 7.21.0 to 7.24.1
- Bump `devalue` from 5.6.3 to 5.6.4

## [3.0.24] - 2026-03-17

### Fixed
- Proxied apps with Spring Security (CyberPower PowerPanel Business) no longer return 403 on POST/PUT/DELETE requests -- the `Origin` header is now stripped from all proxied requests, not just safe methods; Spring Security's CorsFilter rejects any request with an `Origin` header when no CORS config is defined, including login and API endpoints

## [3.0.23] - 2026-03-16

### Fixed
- Proxied Angular apps no longer get `SyntaxError: Unexpected token ':'` from corrupted JavaScript -- the base path rewriter was matching `_baseHref` as a substring of `baseHref` in minified code and replacing `=` with `:`, producing invalid syntax; the rewriter now requires the variable name to be standalone

## [3.0.22] - 2026-03-15

### Fixed
- OIDC authentication with Keycloak (and other providers) no longer returns 401 after a successful login -- the auth middleware was looking up OIDC users in the config-based user store, which only contains builtin users; the middleware now reconstructs the user from session data when the store lookup fails
- Proxied Angular apps (CyberPower PowerPanel Business) no longer return 403 Forbidden for module scripts -- the `Origin` header is now stripped from safe (GET/HEAD/OPTIONS) requests forwarded to backends, preventing Spring Security CORS rejection on apps with no CORS configuration; unsafe methods (POST/PUT/DELETE/PATCH) continue to send the rewritten `Origin` for CSRF compatibility

### Changed
- Bump `undici` from 7.21.0 to 7.24.1

## [3.0.21] - 2026-03-13

### Fixed
- Proxied Nuxt/Vue apps (Mealie) no longer show "Page not found" 404 errors on Chrome -- the Navigation API handler introduced in v3.0.20 was blocking internal `replaceState` calls that strip the proxy prefix during initialization; added a skip flag so the handler does not interfere with the interceptor's own prefix management
- Proxied apps using relative resource paths (e.g. qBittorrent's `css/style.css`) no longer fail to load stylesheets and scripts on Chrome -- a `<base>` tag is now injected into HTML responses that lack one, anchoring relative URL resolution to the proxy prefix before any resources load

### Changed
- Bump `devalue` from 5.6.3 to 5.6.4

## [3.0.20] - 2026-03-12

### Fixed
- Proxied apps using relative API paths (e.g. `api/v2/sync/maindata`) no longer 404 with double-prefixed URLs -- the interceptor's restore-prefix function now preserves the trailing slash in `document.baseURI`, so the browser resolves relative URLs against `/proxy/slug/` instead of `/proxy/`
- Interceptor script is no longer injected into `<head>` tags that appear inside `<script>` blocks -- apps like qBittorrent whose HTML fragments contain `<head>` in JavaScript template literals (e.g. `srcdoc`) no longer get a `SyntaxError: Octal escape sequences are not allowed in template strings` at load time
- Interceptor injection now correctly distinguishes `<head>` from `<header>` tags

## [3.0.19] - 2026-03-11

### Fixed
- Browser back button no longer exits Muximux entirely -- app navigation now creates proper history entries so back/forward moves between previously viewed apps
- Browser back from within a proxied app no longer loads Muximux inside its own iframe -- the interceptor now restores the proxy prefix in the URL after initialization completes, so back/forward navigates to the correct proxied URL instead of "/"
- Added safety net: Muximux detects when it is loaded inside an iframe and renders nothing, preventing nested dashboard UI if back/forward edge cases are missed
- Proxied apps that navigate via `location.href` assignment (e.g. Pi-hole after saving settings) no longer break out of the proxy on Chrome -- the interceptor now uses the Navigation API to catch these navigations when the native `href` setter can't be patched

## [3.0.18] - 2026-03-11

### Fixed
- Proxied SSR apps (Nuxt, Next.js) that read `location.pathname` during initialization in Chrome no longer get "Page not found" errors -- Chrome's `Location.prototype.pathname` is non-configurable so the getter patch fails, and framework routers calling `replaceState` during setup re-added the proxy prefix; the interceptor now re-strips the prefix after each `pushState`/`replaceState` until the page finishes loading

### Changed
- Bump `actions/download-artifact` from 8.0.0 to 8.0.1
- Bump `docker/setup-buildx-action` from 3.12.0 to 4.0.0
- Bump `docker/build-push-action` from 6.19.2 to 7.0.0
- Bump `docker/metadata-action` from 5.10.0 to 6.0.0
- Bump `github/codeql-action` from 4.32.4 to 4.32.6
- Bump `golang.org/x/term` from 0.40.0 to 0.41.0
- Bump npm dependencies (svelte, vite, vitest, @sveltejs/kit, @sveltejs/vite-plugin-svelte)

## [3.0.17] - 2026-03-10

### Fixed
- `<meta http-equiv="Content-Security-Policy">` tags are now stripped from proxied HTML responses -- apps like Mealie (Nuxt) that embed CSP with nonces in the HTML body no longer block the injected interceptor script
- `Permissions-Policy` response header is now stripped from proxied responses -- prevents apps from restricting features like clipboard, fullscreen, and autoplay inside the iframe
- Iframe sandbox now includes `allow-popups-to-escape-sandbox` -- OAuth and login popups opened by proxied apps can function without sandbox restrictions

## [3.0.16] - 2026-03-10

### Fixed
- App names with trailing spaces or dashes (e.g. "qBittorrent - ") no longer produce malformed URL slugs with consecutive dashes -- the slugifier now collapses separators and trims edges
- `setAttribute('src', url)` in proxied apps is now intercepted synchronously -- fixes apps using MooTools or similar libraries that set URL attributes via setAttribute instead of property assignment
- `HTMLImageElement.srcset` property setter in proxied apps is now intercepted -- responsive image libraries setting srcset via JS no longer 404
- `<base href>` set via JS in proxied apps is now intercepted -- prevents relative URL resolution from breaking when the base element is modified programmatically
- `new Audio(url)` in proxied apps now routes through the proxy -- previously only subsequent `.src` assignments were caught
- `CSSStyleSheet.insertRule()` with `url()` references in proxied apps now rewrites paths through the proxy -- fixes CSS-in-JS libraries injecting background images and font sources
- `insertAdjacentHTML()` in proxied apps now synchronously rewrites URLs -- closes the same async MutationObserver timing gap that affected setAttribute
- `Origin` and `Referer` request headers are now rewritten to match the backend host when proxying -- fixes CSRF validation failures in apps like Django, Rails, and .NET that check these headers
- `Set-Cookie` `Domain` attribute is now stripped from proxied responses -- cookies default to the proxy host instead of being scoped to the unreachable backend host
- `Set-Cookie` `Secure` flag is now stripped when Muximux serves over HTTP -- prevents cookies from being silently dropped by browsers on non-HTTPS connections
- `Set-Cookie` `SameSite=Strict` is now downgraded to `Lax` in proxied responses -- `Strict` is too restrictive when the app is embedded through a proxy
- `ETag` and `Last-Modified` headers are now stripped from rewritten proxy responses -- prevents stale caching after the interceptor script is injected
- `Access-Control-Allow-Origin` headers from proxied backends are now rewritten to match the request origin -- fixes CORS failures when the backend returns its own host instead of the proxy host

## [3.0.15] - 2026-03-09

### Fixed
- Proxied apps using relative URLs (e.g. `css/style.css`) now load correctly -- the interceptor rewrites relative paths through the proxy prefix, fixing CSS/JS/image loading in apps like qBittorrent
- `location.pathname`, `location.href`, `location.toString()`, `document.URL`, and `document.documentURI` in proxied apps now transparently strip the proxy prefix -- SPA code always sees clean paths without `replaceState` altering the real browser URL, so F5 refresh works correctly
- `location.href = "/path"` assignments in proxied apps now route through the proxy
- Inline SSR payloads (e.g. Nuxt 3 `fullPath` fields) are no longer rewritten -- prevents hydration route mismatches that caused 404s on page refresh in frameworks like Mealie
- Code-split chunks in proxied apps now load correctly -- the proxy rewrites ES module `import()` and `import`/`export...from` specifiers since the browser's module loader bypasses the runtime fetch interceptor
- `Worker` and `SharedWorker` constructors in proxied apps are now intercepted so worker scripts load through the proxy
- Protocol-relative URLs (`//cdn.example.com/lib.js`) in proxied apps are no longer incorrectly prefixed with the proxy path
- `<meta http-equiv="refresh">` URLs are now rewritten through the proxy -- previously only the `Refresh` response header was handled
- `<object data>`, `<button formaction>`, and `<input formaction>` attributes are now covered by the proxy URL rewriter
- `localStorage` and `sessionStorage` in proxied apps are now isolated per app -- keys are transparently namespaced so apps sharing the same origin no longer collide with each other or with Muximux
- Opening an app's settings no longer shows "unsaved changes" without making changes -- optional fields are now normalised with defaults on load
- Icon background colour picker now works on existing apps -- factory functions deep-merge icon fields so `background` is always present

## [3.0.14] - 2026-03-08

### Fixed
- Proxied SPAs (Mealie, Immich, etc.) no longer show a 404 on page refresh -- the proxy interceptor now strips the `/proxy/slug/` prefix from `location.pathname` before the SPA router reads it, and patches `history.pushState`/`replaceState` to maintain correct proxy URLs in the browser history
- Back/forward navigation within proxied SPAs now works correctly -- a `popstate` capture-phase listener strips the proxy prefix before the app's router handler fires
- `location.assign()`, `location.replace()`, and `window.open()` inside proxied apps are now rewritten to go through the proxy
- `navigator.sendBeacon()` inside proxied apps is now rewritten to go through the proxy
- Anchor `href` and form `action` property setters are now intercepted by the proxy rewriter -- previously only the MutationObserver fallback caught these, missing programmatic `a.href = "/page"` assignments
- Empty app color no longer produces invalid `color-mix()` CSS in icon backgrounds -- falls back to default grey when color is blank
- App color field now shows a reset button and placeholder, matching the icon background field pattern

## [3.0.13] - 2026-03-08

### Fixed
- Adding an app from the gallery that has a preset group no longer crashes with "missing 'id' property" -- the auto-created group now gets the DnD identifier that Svelte's keyed `{#each}` requires
- Adding the first app from the gallery no longer silently marks it as the default homepage app -- `default` is only set explicitly during onboarding
- Edit/delete buttons on app rows, keybinding combos, custom themes, and custom icons are now always visible -- previously hidden behind hover, making them inaccessible on touch devices

### Changed
- App and Group object construction consolidated into shared `makeApp()`/`makeGroup()` factory functions and `stampAppId()`/`stampGroupId()` helpers -- eliminates duplicated defaults across 4 creation paths and prevents field-omission bugs

## [3.0.12] - 2026-03-08

### Fixed
- Changing an app icon in Settings no longer silently breaks the Save button -- the icon property is now mutated in-place instead of replacing the object, preserving Svelte 5 reactivity references
- `manifest.json` no longer triggers a CORS error behind forward-auth proxies (Authelia, Authentik) -- the manifest link now sends credentials with the request
- Proxied apps that stream large responses or have slow backends no longer get killed after 15 seconds -- the reverse proxy now extends the server's write deadline per request
- RTL sidebar auto-hide positioning uses CSS logical properties (`inset-inline-start`/`inset-inline-end`) instead of physical `left`/`right`
- RTL sidebar resize drag and edge-swipe gesture direction are now correct in right-to-left layouts
- Rate limiter now extracts the real client IP via `X-Forwarded-For` / `X-Real-IP` from trusted proxies instead of using the raw upstream address
- Health check `CheckNow()` now uses a proper timeout context instead of an unbounded `context.Background()`
- Empty proxy path (`/proxy/`) now returns 400 Bad Request instead of silently falling through
- Closing the Edit App, Edit Group, or Import Config modal no longer crashes with "Cannot read properties of null (reading 'icon')" -- out-transitions were keeping the DOM alive while the backing variable was already null

### Changed
- Config saves use atomic write-to-temp + rename to prevent corruption on crash or power loss
- Session store cleanup goroutine can now be stopped cleanly on shutdown
- Paraglide generated files excluded from ESLint and SonarCloud analysis

### Security
- Bump svelte-check 4.4.4 → 4.4.5

## [3.0.11] - 2026-03-07

### Added
- Multi-language support -- 36 languages with native translations for every UI string, selectable in Settings > General > Language
- Language selector on the onboarding welcome screen -- new installations can choose their language before setup
- RTL layout support for Arabic
- Translation contributor guide in the wiki

## [3.0.10] - 2026-03-06

### Fixed
- Settings popup now always closes after saving -- if a render error occurred during the config update, the popup would remain stuck open requiring a page reload

## [3.0.9] - 2026-03-05

### Fixed
- WebSocket connections no longer fail with `response does not implement http.Hijacker` -- the request logging wrapper now delegates `Hijack()` and `Flush()` to the underlying `ResponseWriter`
- PWA manifest no longer triggers a CSP violation when behind a forward-auth proxy (Authelia, Authentik) -- the `<link rel="manifest">` is now injected after authentication instead of being present in the static HTML
- Request logs now show the real client IP instead of the upstream proxy IP when running behind a trusted reverse proxy (Traefik, nginx, etc.)
- Proxied apps can no longer register service workers under Muximux's origin -- the proxy interceptor now blocks `navigator.serviceWorker.register()` and cleans up any previously leaked registrations
- White flash eliminated when loading a new app on dark themes -- the iframe is kept invisible behind the loading overlay until the page has painted, then fades in smoothly
- PWA icon updates now take effect without clearing browser cache -- bumped service worker cache version and added revalidation headers for root-level static files (icons, manifest, browserconfig)

## [3.0.8] - 2026-03-05

### Fixed
- PWA "Add to Home Screen" icons now use the correct teal accent color (`#2dd4bf`) on a solid dark background (`#09090b`) instead of appearing with wrong colors on a transparent background
- PWA icons are no longer visually distorted -- the logo is properly centered within the maskable icon safe zone
- Added 512×512 icon for high-density Android home screen launchers
- Corrected `theme-color` and `background-color` meta tags and manifest to match the default dark theme

## [3.0.7] - 2026-03-05

### Added
- Log rotation -- `muximux.log` is automatically rotated at 10 MB with up to 3 archived copies; no external tooling needed
- Log persistence across restarts -- the `/logs` page now shows entries from before the last restart by replaying the log file on startup
- Icon cache cleanup -- expired dashboard and Lucide icon cache files are automatically pruned every 24 hours
- Centralized request logging -- API and page requests are logged at INFO with method, path, status, latency, bytes written, remote IP, and user agent (`source=http`); static asset requests are logged at DEBUG only to avoid noise
- Request ID correlation -- `X-Request-ID` header on every response; incoming IDs from upstream proxies are honored
- Context-aware logging -- all log entries within a request carry `request_id` and authenticated `user` for correlation
- Panic recovery middleware -- handler panics are caught, logged with stack trace, and return 500 with request ID
- `MUXIMUX_LOG_LEVEL` and `MUXIMUX_LOG_FORMAT` environment variables for runtime log configuration
- `server.log_format` config option (`text` or `json`; default: `text`)

### Changed
- All HTTP error responses now log at appropriate severity (5xx at ERROR, 401/403 at WARN, 4xx at DEBUG)
- Simplified frontend API layer with shared request helper

### Fixed
- Proxied apps with internal sub-iframes (e.g. qBittorrent search download dialog) no longer lose access to parent window state -- the proxy interceptor now distinguishes between internal frames and the Muximux host
- Proxy runtime interceptor now handles `URL` objects passed to `fetch()` and `XMLHttpRequest` -- previously only string URLs were rewritten
- Proxy runtime interceptor now rewrites URLs in dynamically created `<iframe>`, `<link>`, `<a>`, and `<img srcset>` elements -- previously only `<img>`, `<script>`, `<source>`, `<video>` were covered

### Removed
- Unused error helper functions (internal cleanup, no user-facing impact)

## [3.0.6] - 2026-03-04

### Fixed
- Proxied apps that access `window.parent` (e.g. qBittorrent's MochaUI/MooTools) no longer crash by calling methods on the Muximux host window -- the proxy interceptor now overrides `window.parent` and `window.top` so embedded apps behave as if running in a standalone tab
- Service worker no longer attempts to cache cross-origin requests
- Settings group editor no longer crashes after Svelte 5.53.7 effect scheduling changes

### Security
- Bump Svelte 5.53.5 → 5.53.7, svelte-check 4.4.2 → 4.4.4, svelte-sonner 1.0.5 → 1.0.8, globals 16.0.0 → 17.4.0
- Bump CI actions: actions/download-artifact v7 → v8, actions/setup-go 6.2.0 → 6.3.0, actions/setup-node 6.2.0 → 6.3.0, docker/setup-qemu-action 3.7.0 → 4.0.0, docker/login-action 3.7.0 → 4.0.0

## [3.0.5] - 2026-03-03

### Fixed
- White flash when switching between app iframes on dark themes -- iframe container now uses theme background instead of hardcoded white

## [3.0.4] - 2026-02-27

### Changed
- Service worker cache now updates automatically on each deployment -- previously, stale cached assets could persist until a hard refresh

### Fixed
- Proxied apps (like Pi-hole) no longer break due to Muximux's Content Security Policy blocking their inline scripts and styles
- Apps configured with `base_path` no longer trigger CSP violations on page load
- Rare proxy routing bug where an app named "app" could corrupt URLs containing `/proxy/application/` or similar substrings

### Security
- Bump `golang.org/x/net` to v0.51.0 -- fixes a denial-of-service vulnerability where malformed HTTP/2 frames could crash the server (CVE-2026-27141)
- Bump Svelte 5.53.3 → 5.53.5, Rollup 4.57.1 → 4.59.0

## [3.0.3] - 2026-02-26

### Added
- Configurable iframe cache limit (`navigation.max_open_tabs`) -- set the number of app tabs kept alive in memory, with LRU eviction for the oldest unused tabs (0 = unlimited, default)
- Iframe load error handling -- loading spinner, 30-second timeout, and error overlay with retry button when an embedded app fails to load
- WebSocket disconnect/reconnect toast notifications -- "Connection lost" warning when the server goes down, "Connection restored" when it comes back
- Collapsible groups on the splash page -- click a group header to collapse/expand, state persisted across reloads
- PWA service worker for static asset caching -- cache-first for hashed JS/CSS/fonts, network-first for HTML
- Accessibility labels on 70+ icon-only navigation buttons for screen reader support

### Changed
- Lazy-load Settings, CommandPalette, Logs, ShortcutsHelp, and OnboardingWizard -- initial bundle reduced from ~500kB to ~266kB
- Frontend performance improvements: rAF-gated scroll throttling, debounced resize listeners, cached getComputedStyle during drag, single-pass command palette grouping, fix healthStore subscription leak
- Global CSS transition rule replaced with targeted theme-switch-only class -- eliminates 150ms transition overhead on every hover
- "Shortcuts" hint on splash page changed to "All shortcuts" for clarity

### Fixed
- WebSocket reconnection no longer causes DOM flickering (state transitions suppressed during retry loop)

## [3.0.2] - 2026-02-26

### Added
- Logout action in the command palette -- visible when authenticated
- Reserved URL hashes: `#settings`, `#logs`, and `#overview` -- navigate directly to settings, logs, or the overview screen via URL
- URL hash now reflects the current view at all times (`#plex`, `#settings`, `#logs`, or `/` for overview)

### Changed
- Add App modal now exposes all settings (health check, proxy options, keyboard shortcut, min role, etc.) -- no longer requires a second trip to Edit

### Fixed
- Keyboard shortcut `?` (Show Shortcuts) now works on keyboards where `?` requires Shift
- URL hash not cleared when navigating home via logo click, command palette, or keyboard shortcut
- Collapsed sidebar cogwheel flyout now shows all footer actions including split view controls (orientation toggle, panel arrows, close)
- Open-mode icons (↗ ⧉) now have proper spacing from app names in all navigation layouts
- Search shortcut labels in navigation bars and splash screen now reflect custom keybindings instead of being hardcoded

## [3.0.1] - 2026-02-25

### Added
- Fetch icons from URL in the Custom tab -- paste an image URL and the server downloads, validates, and stores it locally as a custom icon, avoiding hotlinking issues
- `POST /api/icons/custom/fetch` API endpoint for downloading remote icons server-side
- Refresh button in the navigation bar (all 5 layout positions) -- visible when an app is active
- Auto-switch active split panel when clicking inside an iframe, so refresh and other actions target the correct panel

### Changed
- Number keys 1-9 now require explicit `shortcut` assignment -- positional fallback removed for clarity
- Onboarding wizard auto-assigns shortcuts 1-9 to the first 9 apps
- Splash tile badges only appear on apps with an explicit shortcut

### Security
- SSRF protection on `POST /api/icons/custom/fetch` -- rejects private, loopback, and link-local addresses

### Fixed
- Refresh action (command palette / `R` key) now targets the correct iframe in split view instead of always refreshing the first panel
- Gallery apps with preset group names that don't exist in the config now auto-create the group on add
- Collapsed sidebars (`show_labels: false`) now use the footer drawer pattern (cogwheel + hover-to-expand) so all footer actions remain accessible
- Fixed horizontal scrolling in collapsed left/right sidebars
- Logout URL not persisting in the settings security tab
- Forward-auth fields (`trusted_proxies`, `headers`, `logout_url`) now cleared from config when switching to a different auth method
- App rename/reorder no longer risks inheriting auth bypass rules from the wrong app due to positional matching
- CSP `manifest-src` directive added to allow dynamically generated blob manifests

## [3.0.0] - 2026-02-23

### Ground-Up Rewrite

Muximux v3 is a complete rewrite. The original PHP bookmark portal has been replaced with a Go backend and Svelte frontend, shipped as a single binary with no runtime dependencies.

### New Features

**Core**
- Single binary deployment with embedded frontend -- no PHP, no web server, no database
- YAML-based configuration with braced `${VAR}` environment variable expansion (literal `$` signs in values like bcrypt hashes are safe)
- Guided onboarding wizard for first-run setup with live preview
- Restore from backup on the onboarding welcome screen -- import an existing `config.yaml` to skip the wizard entirely
- Data directory (`data/`) for config, themes, icons, and logs -- resolves relative to the binary location regardless of working directory
- System info and update check API endpoints
- Docker PUID/PGID support for bind-mount permission compatibility (linuxserver.io convention)
- Docker security hardening: `init: true`, `no-new-privileges`, `cap_drop: ALL`
- Base path support for reverse proxy subpaths (e.g. `https://example.com/muximux/`) via config, CLI flag, or `MUXIMUX_BASE_PATH` env var

**Built-in Reverse Proxy**
- Per-app proxy that strips iframe-blocking headers and rewrites HTML, CSS, JS paths
- Runtime URL interceptor for JavaScript-constructed URLs -- patches `fetch()`, `XMLHttpRequest`, `WebSocket`, `EventSource`, and DOM property setters so proxied SPAs work correctly
- Content-type-aware rewriting: full path rewriting for HTML/CSS, safe-only rewriting (SRI stripping, absolute URLs) for JS/JSON/XML to avoid corrupting API data
- WebSocket proxy support for live-updating apps
- Per-app TLS skip, custom headers, and configurable timeout
- Gzip-aware content rewriting and SRI neutralization
- Dynamic proxy route rebuilds -- adding, editing, or removing a proxied app takes effect immediately without restart
- Separate from TLS/gateway (Caddy) -- works in every deployment mode

**Authentication**
- Built-in username/password auth with bcrypt
- Forward auth support (Authelia, Authentik) with dedicated external authentication login page
- OIDC provider integration
- User management with roles (admin, power-user, user)
- API key authentication for programmatic access
- Rate-limited login and setup endpoints

**TLS & Gateway**
- Automatic HTTPS via Let's Encrypt (embedded Caddy)
- Manual certificate support
- Gateway mode -- reverse proxy other sites and services on your network that don't need to be in the Muximux menu, via Caddyfile

**Real-Time Log Viewer**
- In-app log viewer with level and source filtering
- Real-time streaming via WebSocket
- Search, auto-scroll, pause/resume, and log download
- Hot-reloadable log level (debug, info, warn, error)
- Persistent log file with rotation

**Health Monitoring**
- Opt-in per-app health checks with configurable interval and timeout
- TLS certificate verification skipped for health checks to support self-signed certs common in homelabs
- Real-time status updates via WebSocket
- Custom health check URLs per app
- Manual health check trigger via API
- Bulk enable/disable in Settings

**Navigation & Layout**
- 5 navigation positions: top, left, right, bottom, floating
- Draggable floating FAB -- drag the button to any screen position; location persists per browser, double-click to reset to the configured corner
- Mobile-responsive: automatically switches to floating navigation on small screens (< 640px)
- Flat bar style for top/bottom navigation -- apps in a single row with group icon dividers
- Auto-hide with configurable delay
- Collapsible groups with drag-and-drop reordering
- Command palette with fuzzy search (`/` or `Ctrl+K`)
- Iframe caching -- visited app iframes stay in the DOM for instant switching without reload
- Split view -- display two apps side by side (horizontal) or stacked (vertical) with a draggable divider, inline panel selector to target each side, and URL hash routing with `#app1+app2` format
- Toggle buttons -- Logs and Overview buttons return to the previous app on a second press
- Hash-based app routing -- URL hash links to specific apps (e.g. `#plex`) with browser back/forward navigation
- Dynamic themed favicons matching the current theme's accent color

**Themes**
- 9 built-in theme families with dark/light variants: Default, Nord, Dracula, Catppuccin, Solarized, Tokyo Night, Gruvbox, Cineplex, Rose Pine
- System variant follows OS dark/light preference
- Custom theme editor with CSS custom properties
- Theme import/export

**Icons**
- 1,600+ Lucide icons
- Thousands of Dashboard Icons (on-demand, prefetch, or offline caching)
- Custom icon uploads (PNG, SVG, JPG, WebP) and fetch from URL
- URL-based icons for power users editing config.yaml directly
- Per-icon color tinting and background

**Keyboard Shortcuts**
- Configurable keybindings for all actions
- Per-app shortcut assignment with number keys (1-9)

**Config Export/Import**
- Export configuration as YAML with sensitive data stripped
- Import and preview before applying
- Restore from backup during onboarding

**Debug Tools**
- Browser debug logging via `?debug=true` URL parameter across all subsystems (config, websocket, auth, theme, health, icons, keybindings)
- Persists via localStorage; disable with `?debug=false`

**Developer Experience**
- REST API with full CRUD for apps, groups, config, health, auth, icons, and themes
- WebSocket event stream for real-time updates
- Cross-platform builds (Linux, macOS, Windows; amd64, arm64, arm)
- Docker multi-arch images
- CI with linting, testing, security scanning, and code coverage
- systemd service file for bare-metal deployments with security hardening
- CONTRIBUTING.md developer guide

### Migration from v2

Muximux v3 is not backwards-compatible with v2. The PHP application has been replaced entirely. Start fresh with the onboarding wizard or create a new `config.yaml` from `config.example.yaml`.

[3.0.15]: https://github.com/mescon/Muximux/releases/tag/v3.0.15
[3.0.14]: https://github.com/mescon/Muximux/releases/tag/v3.0.14
[3.0.13]: https://github.com/mescon/Muximux/releases/tag/v3.0.13
[3.0.12]: https://github.com/mescon/Muximux/releases/tag/v3.0.12
[3.0.11]: https://github.com/mescon/Muximux/releases/tag/v3.0.11
[3.0.10]: https://github.com/mescon/Muximux/releases/tag/v3.0.10
[3.0.9]: https://github.com/mescon/Muximux/releases/tag/v3.0.9
[3.0.8]: https://github.com/mescon/Muximux/releases/tag/v3.0.8
[3.0.7]: https://github.com/mescon/Muximux/releases/tag/v3.0.7
[3.0.6]: https://github.com/mescon/Muximux/releases/tag/v3.0.6
[3.0.5]: https://github.com/mescon/Muximux/releases/tag/v3.0.5
[3.0.4]: https://github.com/mescon/Muximux/releases/tag/v3.0.4
[3.0.3]: https://github.com/mescon/Muximux/releases/tag/v3.0.3
[3.0.2]: https://github.com/mescon/Muximux/releases/tag/v3.0.2
[3.0.1]: https://github.com/mescon/Muximux/releases/tag/v3.0.1
[3.0.0]: https://github.com/mescon/Muximux/releases/tag/v3.0.0
