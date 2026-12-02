# amazon-photos-backup

Continuously backs up your whole Amazon Photos library (photos and videos,
full-resolution originals) to a local disk.

You sign in **once**, in a browser. The service registers itself on your
account as a device, the way Amazon's mobile apps do, and from then on renews
its session by itself. It runs in the background in Docker and picks up by
itself after a reboot.

> **Good to know.** Amazon Photos has no public API. This program uses the
> website's internal, undocumented API: it can change without notice and break
> the tool. Amazon can also revoke a session at any time (password change,
> security check). When that happens the service tells you, and the "login"
> step has to be done again: no tool can guarantee a session that lasts
> forever.

## Getting started

Requirement: Docker with the Compose plugin.

### 1. Prepare the data directory

```bash
mkdir -p data
```

```bash
printf 'PUID=%s\nPGID=%s\n' "$(id -u)" "$(id -g)" > .env
```

The container runs as your own user, so the photos belong to you on the host.
Do create `data` yourself: otherwise Docker creates it as `root` and the
service cannot write to it.

### 2. Get the image

The image is published by CI to `ghcr.io/sylvek/amazon-photos-backup`
(amd64 and arm64):

```bash
docker compose pull
```

Or, to build it yourself from the sources:

```bash
docker compose build
```

### 3. Sign in once

```bash
docker compose run --rm amazon-photos-backup login-device
```

1. The command prints an Amazon sign-in address. Open it in any browser,
   on a computer or a phone.
2. Sign in (password, then the code if Amazon asks for one).
3. You land on a page that looks like an error ("page not found"). That is
   expected: copy the full address of that page from the address bar.
4. Paste it into the command and press Enter.

The service registers itself as a device named **"Audible for iPhone"**: the
registration flow it uses is that of the Audible app, the one that is
publicly documented. It then checks that Amazon Photos accepts the session.
If not, it removes the device again and saves nothing.

To revoke the access at any time, remove that device from **Your account →
Your devices** on Amazon.

<details>
<summary>Alternative: browser cookies (expire after about two days)</summary>

Copy the full value of the `Cookie` request header of a request to
`www.amazon.fr` (developer tools, Network tab, Raw headers) into
`cookies.txt`, then:

```bash
docker compose run --rm -T amazon-photos-backup login < cookies.txt
```

Amazon stops accepting such a session after about two days and asks for the
password again, so this has to be repeated regularly.

</details>

### 4. Start the service

```bash
docker compose up -d
```

The first backup starts right away. The following ones run every 6 hours.
Thanks to `restart: unless-stopped`, the service comes back with the machine,
without a new login.

## Monitoring

```bash
docker compose logs -f
```

```bash
docker compose exec amazon-photos-backup amazon-photos-backup status
```

`docker ps` also shows the container's health. It turns `unhealthy` when the
session has to be renewed, or when no backup has succeeded for three
intervals.

| State           | Meaning                                                           |
|-----------------|-------------------------------------------------------------------|
| `syncing`       | a backup is running (the first one can take a long time)          |
| `ok`            | everything is backed up                                           |
| `degraded`      | the backup finished, but some items failed (see `status`)         |
| `error`         | the last backup could not complete; it is retried automatically   |
| `auth_required` | Amazon rejects the session: the login step must be done again     |

## When the session expires

With a registered device, the service trades its device token for fresh
cookies at every run, and again at once if Amazon refuses the session during
a run. It only switches to `auth_required` if the device itself was removed
from the account (or the password changed): run `login-device` again. The
running service notices the new session within 30 seconds; there is no need
to restart it.

If sessions keep expiring after a few days, run the diagnostic and keep its
output: it shows how Amazon answers with the saved session, without printing
any cookie or token value.

```bash
docker exec amazon-photos-backup amazon-photos-backup diagnose
```

The logs also list every cookie Amazon sets or deletes (names only):
`msg="Amazon changed a session cookie"`.

## Configuration

Environment variables, set in `docker-compose.yml`:

| Variable               | Default        | Purpose                                                              |
|------------------------|----------------|----------------------------------------------------------------------|
| `SYNC_INTERVAL`        | `6h`           | pause between two backups (minimum `5m`)                             |
| `DOWNLOAD_CONCURRENCY` | `4`            | simultaneous downloads (1 to 16)                                     |
| `NOTIFY_URL`           | —              | alert webhook: plain-text `POST`, compatible with [ntfy](https://ntfy.sh) |
| `AMAZON_TLD`           | from cookies   | Amazon site: `fr`, `de`, `co.uk`, `com`…                             |
| `USER_AGENT`           | Chrome/Linux   | User-Agent presented to Amazon (ideally your browser's)              |
| `TZ`                   | `Europe/Paris` | time zone of the logs                                                |
| `LOG_LEVEL`            | `info`         | `debug`, `info`, `warn`, `error`                                     |

## What the service does

- **Layout**: `data/photos/YYYY/MM/<original name>`, from the date the photo
  was taken (failing that, the upload date; otherwise `unknown/`). The file's
  modification time is set to the date it was taken.
- **Incremental**: a file that is already backed up is never downloaded again.
- **Verified**: every download is checked (size and MD5 announced by Amazon)
  before it gets its final name. An interrupted download leaves no incomplete
  file under a photo's name (after a power cut, a harmless hidden `.dl-…`
  file may remain and can be deleted). If Amazon serves the same bytes twice
  in a row although they do not match the announced MD5, the file is kept and
  flagged (`mismatched`) rather than thrown away.
- **Careful when things break**: a full disk or a read-only volume stops the
  backup with an error, instead of counting every file as "failed". If 20
  downloads fail in a row, the run stops and the state becomes `error`.
- **Never destructive**: nothing is ever deleted or overwritten locally. A
  photo deleted on Amazon stays in the backup. If two photos share a name, or
  if a photo is modified on Amazon, the new one is stored next to the other
  with a suffix (`IMG_0001_AbCd1234.jpg`).
- **Self-repairing**: a backed-up file that is deleted locally is downloaded
  again. If the index (`data/state/index.json`) is lost, the files already
  present are recognised by their MD5 instead of being downloaded again.

## Security

- `data/state/device.json` and `data/state/cookies.json` give access to your
  Amazon account. They are created with mode `0600`; do not share them and do
  not commit them. Removing the device from your Amazon account revokes them.
- Cookies are only ever sent to `amazon.<tld>` and its subdomains, never to
  the content servers Amazon redirects downloads to.
- The container runs unprivileged, with a read-only filesystem outside
  `/data`.

## Known limits

- Amazon's search API returns at most 9999 items per query. Large libraries
  are therefore walked by year, then by month, then by day. More than 9999
  items on a single day cannot all be listed: the service reports them
  (`unreachable`) instead of ignoring them.
- Only your own library is backed up (not other members' family vault).
- The program could only be tested against a fake Amazon server included in
  the tests; see "Development".

## Development

Go 1.24, standard library only.

```bash
go test ./...
```

A fake server is provided to try the service without an Amazon account:

```bash
go run ./internal/amazon/amazontest/fakeserver
```

It prints a value for `AMAZON_BASE_URL` and cookies it accepts.

### Continuous integration

`.github/workflows/ci.yml` runs the formatting check, `go vet` and the tests
on every push and pull request. On `main`, the image is published with the
`latest` tag; a git tag `v1.2.3` additionally publishes `1.2.3` and `1.2`.
Pull requests build the image without publishing it.
