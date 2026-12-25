# Optional GitHub Compose installer

This helper lets a Muximux administrator inspect a public GitHub repository,
review its Compose services, run a compatibility check, and deploy it from
Settings → Apps → Add application. Muximux has no Docker socket access for
this feature. A separate process on the Docker host owns the deployment and
accepts requests through a private Unix socket. The feature is absent from
the UI unless that socket is configured and healthy.

**Security:** Installing a repository runs its Compose file and may build
arbitrary Dockerfiles. Use this only with repositories you trust. The
compatibility check is not a security audit. The helper must be reachable
only by the Muximux process; never expose its socket to other containers or
make it writable by untrusted users.

## Requirements

- Linux Docker host with Git, Python 3.9+, PyYAML, and Docker Compose v2
  supporting the Compose `!override` tag.
- A dedicated user with access to the Docker daemon and a data directory
  with sufficient space for Git checkouts, images, and volumes.
- Muximux must be able to connect to the helper's Unix socket. If Muximux
  runs in Docker, mount the private socket directory into the container and
  configure matching UID/GID access. Do **not** mount `docker.sock` into
  Muximux.
- An IP address of the Docker host that is reachable from the Muximux
  container. Set `MUXIMUX_INSTALL_GATEWAY` to that address; the default
  `172.17.0.1` only works for some Docker networks.

For example, on the host:

```sh
python3 -m pip install PyYAML
export MUXIMUX_INSTALL_ROOT=/srv/muximux/github-apps
export MUXIMUX_INSTALL_SOCKET=/run/muximux-installer/installer.sock
export MUXIMUX_INSTALL_GATEWAY=172.17.0.1
python3 installer.py
```

The socket directory is created with mode `0700`; the socket is `0600`.
Run this process under a service manager for restart on boot. Give Muximux
the same `MUXIMUX_INSTALL_SOCKET` path. In Docker, bind mount the *directory*
at that path so the socket remains available after helper restarts.

The installer uses port range `18000–18999` on the gateway for the selected
web service, and `20000–29999` for replacements of conflicting published
ports. Adjust host firewall policy as needed. These ranges are currently
fixed in `installer.py`.

## Behavior and limits

1. Inspection accepts only `https://github.com/owner/repository` and pins
   the current Git commit. It finds Compose files within three directory
   levels or a root Dockerfile. It suggests numeric TCP ports declared in
   Compose `ports`/`expose` or a local Dockerfile `EXPOSE`. With one candidate
   the UI fills it in; with several, the administrator chooses. If none is
   declared, the administrator can enter a port from the app documentation.
   The compatibility check can start with no internal port. It checks Compose
   and external resources, then resolves a unique TCP target from the rendered
   Compose file, Dockerfile hints, or a locally available image. If several
   ports or none remain, it reports that the port must be selected before
   deployment; the administrator can then rerun the check.
   Inspection also lists required Compose substitutions and keys from nearby
   `.env.example` files. The administrator can fill these before preflight.
   Values are written to the project `.env`, the Compose directory `.env`,
   and any in-repository `env_file` paths declared by the selected Compose
   file. Existing entries are preserved, and generated files use mode `0600`.
   Secret key fields can generate a random 32-byte value in the browser.
   Values are never returned in the inspection response.
2. Preflight renders Compose, checks external networks and volumes,
   container names, Docker published ports, and host port availability.
   Conflicting published ports are proposed on free ports. It does not
   silently rewrite application URLs, callbacks, volume paths, or secrets.
3. Deployment rechecks the pinned commit and port plan. The administrator
   must confirm the proposed changes. When the selected service publishes
   multiple ports, the UI requires an explicit internal port rather than
   assuming the first is the web UI. After deployment, the helper performs
   a GET on the selected port. If it serves JSON, the helper checks other
   published ports for an HTML UI and corrects the gateway target only when
   exactly one candidate exists. Otherwise it does not add the endpoint to
   the dashboard. A verified result is added as an admin-only Muximux app.

If the dashboard entry is removed or creation fails, the installer detects
the existing project by name and offers to reconnect it without rebuilding.
It also offers an explicit uninstall before reinstalling: this runs
`docker compose down`, archives the checkout under `.uninstalled/`, and
preserves named volumes. Removing a dashboard entry alone does not delete
Docker resources. The helper does not update deployed projects yet.
