# haproxy-companion

A small web service that runs next to HAProxy on Alpine Linux:

- **Dashboard**: sessions, traffic and health per backend, with 31 days of history. No login, so keep it in your LAN.
- **Configuration editor**: change host routing, backends and servers with forms, or edit `haproxy.cfg` as text. Only for members of an admin group in [Pocket ID](https://pocket-id.org) (or another OpenID Connect provider that sends a `groups` claim).

Every change is shown as a diff and checked by HAProxy first. The current file is backed up, and restored automatically if HAProxy does not reload.

It is a drop-in replacement for the older `haproxy-dashboard` script.

## Install

You need Alpine Linux with OpenRC and a running HAProxy that uses `/etc/haproxy/haproxy.cfg`. Run this as root on that machine:

```sh
apk add git make
git clone https://github.com/Neokil/haproxy-companion.git
cd haproxy-companion
make install LISTEN=192.0.2.10:8405   # the LAN address of this machine
```

Go 1.25 or newer (Alpine 3.23) and doas are installed if they are missing. To update, run `git pull` and `make install`; your settings are kept.

### Replacing haproxy-dashboard

```sh
make replace-old
```

This installs haproxy-companion, takes over the address and history of the old dashboard, and then removes the old service, program and user. If something fails before the new service runs, the old one is started again. The original history files are kept in `/var/lib/haproxy-companion/old-history`.

## Set up the editor

The editor is off until the login is configured.

1. In Pocket ID, create an OIDC client with the callback URL `<public_url>/auth/callback`, for example `https://haproxy.example.com/auth/callback`, and allow your admin group to use it.
2. Edit `/etc/conf.d/haproxy-companion`:

   ```sh
   public_url="https://haproxy.example.com"
   oidc_issuer="https://id.example.com"
   oidc_client_id="<client ID>"
   admin_group="Admin"
   ```

   `admin_group` is the **Name** of the group in Pocket ID, not its friendly name. Upper and lower case don't matter.
3. Put the client secret into `/etc/haproxy-companion/oidc-client-secret`. Leave the file empty for a public client.
4. Run `rc-service haproxy-companion restart` and open `<public_url>/config`.

Group membership is checked at login, and a login lasts up to four hours.

## Good to know

- **Locked out?** If Pocket ID runs behind this HAProxy, a bad route can also break the login. Backups are in `/etc/haproxy/companion-backups`: copy one over `/etc/haproxy/haproxy.cfg` and run `rc-service haproxy reload`.
- **Privileges**: the web service runs as its own user. Only `haproxy-companion-helper` runs as root, through one doas rule. It refuses changes to directives that run code, write files or change privileges (such as `lua-load`, `program` or `user`); edit those on the server. Editors are still powerful: they decide where all your traffic goes, and HAProxy can serve files it can read.
- **Logs** are in `/var/log/haproxy-companion.log`, including who changed the configuration.
- **Never commit** your `haproxy.cfg`, addresses or secrets. They belong on the server only.

## Development

`make test` runs the tests, `make build` builds into `bin/`.

| Path | Content |
| --- | --- |
| `internal/domain/traffic` | Traffic history and reports |
| `internal/domain/config` | `haproxy.cfg` as a document, routing edits, rules for allowed changes |
| `internal/application` | Use cases and the interfaces they need |
| `internal/infrastructure` | HAProxy socket, history files, privileged helper, OpenID Connect |
| `internal/interfaces/web` | HTTP handlers, login sessions and pages |
