# Combine

A self-hostable Git forge for the WorkFort platform.

Combine provides Git hosting over SSH and HTTP, with
Git LFS support, access control, and webhooks. It is forked from
[Soft Serve](https://github.com/charmbracelet/soft-serve) by Charm.

## Quick Start

```bash
# Build
go build -o combine ./cmd/combine/

# Run (creates a data/ directory for repos, keys, and database)
COMBINE_INITIAL_ADMIN_KEYS="$(cat ~/.ssh/id_ed25519.pub)" ./combine serve
```

## Configuration

Configuration is loaded from `data/config.yaml` and can be overridden with
environment variables prefixed with `COMBINE_`.

| Variable | Description | Default |
|----------|-------------|---------|
| `COMBINE_DATA_PATH` | Data directory | `data` |
| `COMBINE_NAME` | Server name | `Combine` |
| `COMBINE_SSH_LISTEN_ADDR` | SSH listen address | `:23231` |
| `COMBINE_HTTP_LISTEN_ADDR` | HTTP listen address | `:23232` |
| `COMBINE_HTTP_PUBLIC_URL` | Base URL in links that Combine hands out | `http://localhost:23232` |
| `COMBINE_HTTP_INTERNAL_URLS` | Further base URLs at which clients reach Combine, comma-separated (see [Local WorkFort mode](#local-workfort-mode)) | |
| `COMBINE_MTLS_PUBLIC_URL` | Base URL at which clients reach the mTLS listener (see [Git LFS over mTLS](#git-lfs-over-mtls)) | |
| `COMBINE_WEBHOOK_INTERNAL_HOSTS` | Hostnames that webhooks may reach on private addresses, comma-separated (see [Webhooks to internal hosts](#webhooks-to-internal-hosts)) | |
| `COMBINE_DB_DRIVER` | Database driver (`sqlite` or `postgres`) | `sqlite` |
| `COMBINE_INITIAL_ADMIN_KEYS` | Admin SSH public keys | |
| `COMBINE_ALLOW_KEYLESS` | Accept Git over HTTP without credentials and SSH without a key (`true` or `false`) | database value, or `true` |
| `COMBINE_OIDC_ISSUER` | OIDC issuer that tokens must name | |
| `COMBINE_OIDC_AUDIENCES` | Accepted token audiences, comma-separated | |
| `COMBINE_OIDC_JWKS_URL` | Where to fetch the OIDC signing keys, instead of asking the issuer | |
| `COMBINE_LOCAL_MODE` | Local WorkFort mode (`true` or `false`) | `false` |
| `COMBINE_SEED_FILE` | Seed file for local mode | `/seed/seed.json` |
| `COMBINE_ANON_ACCESS` | Access without an account (`no-access`, `read-only`, `read-write` or `admin-access`) | database value, or `read-only` |
| `COMBINE_NEXUS_AUTHORITIES` | Trusted Nexus instances as `NAME=URL`, comma-separated (see [Build receipts](#build-receipts-and-container-images)) | |
| `COMBINE_NEXUS_CERT`, `COMBINE_NEXUS_KEY`, `COMBINE_NEXUS_CA_CERT` | Client certificate and key for Nexus, and an optional CA bundle | |
| `COMBINE_FACTORY_INSTANCES` | Factory registries as `FACTORY_ID=URL`, comma-separated | |
| `COMBINE_FACTORY_CA_CERT` | Optional CA bundle for Factory | |
| `COMBINE_TRANSFER_FORT_ID` | Lasting ID of this Fort. Turns on [exact-revision transfers](#exact-revision-transfers-between-forts) | |
| `COMBINE_TRANSFER_SOURCES`, `COMBINE_TRANSFER_SOURCE_IDENTITIES` | Forts to import from as `FORT_ID=URL`, and who this Combine is there as `FORT_ID=NAME`, comma-separated | |
| `COMBINE_TRANSFER_RECIPIENTS` | Forts that offers may be made to as `FORT_ID=NAME`, comma-separated | |
| `COMBINE_TRANSFER_CERT`, `COMBINE_TRANSFER_KEY`, `COMBINE_TRANSFER_CA_CERT` | Client certificate and key for the sources, and an optional CA bundle | |
| `COMBINE_STATS_ENABLED` | Serve Prometheus metrics (see [Health and metrics](#health-and-metrics)) | `true` |
| `COMBINE_STATS_LISTEN_ADDR` | Metrics listen address (`stats.listen_addr`); localhost only by default | `localhost:23233` |

## Anonymous and keyless access

To turn both off, start the daemon with:

```bash
combine daemon --allow-keyless=false --anon-access=no-access
```

The environment variables above and the config file keys `allow_keyless` and
`anon_access` do the same. A flag wins over the environment, which wins over the
config file. Changes need a restart.

- `--allow-keyless=false` refuses Git over HTTP without valid credentials and
  SSH without a key. An SSH key that nobody registered still counts as a key, so
  its holder gets anonymous access. Set `--anon-access=no-access` to stop that too.
- `--anon-access` applies to callers without an account, on public repositories
  and on ones that do not exist yet. Signed-in users can still read public
  repositories. Private repositories are never open to anonymous callers.
- While an authorization policy is active, it decides access to repositories
  and `--anon-access` has no effect on Git over HTTP or SSH.

Any other value, even an empty one, stops the daemon from starting. Without a
startup value, the `allow_keyless` and `anon_access` rows in the `settings` table
still apply, so upgrading changes nothing. The daemon logs each value and its
source at startup, and warns if a row holds a value other than the default or is
overridden.

Git hooks get the daemon's values for every setting, so a changed config file
needs a restart to reach them. `combine admin` runs separately and sees only
the environment and config file, so prefer those over flags if you use it.

## Sign-in with a separate key URL

By default Combine finds the signing keys of `--oidc-issuer` through OIDC
discovery. If the server cannot reach the issuer at the address that tokens
name, as in a container network, say where the keys are:

```bash
combine daemon --oidc-issuer http://127.0.0.1:16180 \
  --oidc-jwks-url http://pylon:18000/.well-known/jwks.json --oidc-audiences workfort-local
```

Combine then never contacts the issuer. Tokens must still name it exactly,
including any trailing slash. The key cache on disk is used only for the issuer
and key URL that filled it.

## Local WorkFort mode

`--local-mode` sets up a new server from the seed file that Pylon writes
(`workfort.local-seed/v1`), without anyone having to import a policy:

```bash
combine daemon --local-mode --seed-file /seed/seed.json
```

- **First start:** while the database has no policy, the seed is imported in one
  transaction. If it is missing or invalid, nothing is saved and the daemon exits.
- **Later starts** ignore the seed file, which may be deleted, unless it is an
  [update](#adding-an-app-gateway-later). The issuer, key URL
  and audience are saved in the database. The `--oidc-*` flags win over them, and
  without `--local-mode` they are not used.
- The file must not be accessible to the group or others, and holds plaintext
  keys. Combine stores only their hashes and never logs any of the file.
- `--policy-file`, `--bootstrap-admin` and `--bootstrap-super-admin` are refused,
  since they would override the seeded policy.

The seed creates:

| Who | May do |
|---|---|
| The person | Super admin when signed in through OIDC. Their SSH and `cbk_` keys get every repository capability, but none over the policy or agents' keys |
| Services with the role `admin` (Flow) | Create, list and revoke agents' keys (`agent-key:manage`), read repositories, and read and write pull requests and issues, but not push or merge. Servers seeded by an older version keep their saved policy and key scopes |
| The service with the role `app-gateway` (Pylon) | Read web bundles (`bundle:read`) and act for the users it names (`bundle:act-for-user`), which includes loading and saving their app state. Nothing on repositories, the policy or keys. `arcade-gateway` is a deprecated name for the same role |
| Agents named `<principal_prefix>*` | Read and write repositories, pull requests and issues |

### Adding an app gateway later

A server that is already set up gets an app gateway, or a new key for it, from a
seed file marked as an update. Restart Combine with this file in place:

```json
{
  "schema": "workfort.local-seed/v1",
  "service": "combine",
  "update": true,
  "identities": [
    {"username": "pylon", "type": "service", "role": "app-gateway", "keys": ["cbk_..."]}
  ]
}
```

- It must hold exactly one identity with one key. No other role is accepted, and
  all other fields are ignored.
- Combine adds the identity, its key and a policy rule for its two rights. A new
  key replaces the one that a seed gave the identity before.
- Each key counts once, whatever else changes in the file. A restart or the same
  key in a newer file does nothing, so a key that you revoked stays revoked.
  Only a new key brings the gateway back.
- An update that cannot be applied changes nothing. Combine logs why and starts
  as before. A server that is not set up yet refuses an update and exits.

### Storage

Local mode has smaller defaults: 20 GiB for web bundles (change it with
`combine settings set web_bundle_budget <size>`), and [app state](#app-state) is
on, in `<data>/app-state`, which Combine creates. Turn it off with
`--app-state-enabled=false`.

### Git LFS from containers

Git LFS clients transfer files through links that Combine builds from
`COMBINE_HTTP_PUBLIC_URL`. On a single host that is often a `127.0.0.1` address,
which agents in containers cannot reach. List the address they use:

```bash
COMBINE_HTTP_PUBLIC_URL=http://127.0.0.1:23232 \
  combine daemon --local-mode --http-internal-urls http://combine:23232
```

An LFS request whose `Host` header has the host and port of a listed URL gets
links to that URL. All others get links to the public URL. Separate several URLs
with commas, or set `COMBINE_HTTP_INTERNAL_URLS`. Each must be `http` or `https`
without user info, query or fragment, or the daemon does not start.

Only LFS over HTTP uses this setting. Webhooks, `go get` and LFS for SSH remotes
keep the public URL.

### Client certificates that expire

On the mTLS listener (`--mtls-addr`) a connection ends when the client certificate that
opened it expires, with every request and stream on it. That includes long clones and
transfers, so renew certificates early and open new connections with them.

### Git LFS over mTLS

Requests on the mTLS listener (`--mtls-addr`) get links to the URL in
`--mtls-public-url` (`COMBINE_MTLS_PUBLIC_URL`, config key `mtls.public_url`).
Without it they get a matching internal URL, as above, or else the public URL,
which agents holding only a client certificate usually cannot use. The daemon
then logs one warning naming `mtls.public_url`. The URL must be `http` or
`https` without user info, query or fragment, or the daemon does not start.

```bash
combine daemon --mtls-addr :23234 --mtls-cert server.crt --mtls-key server.key \
  --mtls-client-ca clients.pem --mtls-public-url https://combine.example.invalid:23234
```

`git-lfs` ignores `GIT_SSL_CERT`, `GIT_SSL_KEY` and `GIT_SSL_CAINFO`, and these
variables override the Git settings below for Git itself. Configure the client
certificate in Git instead, for the mTLS URL, so that Git and `git-lfs` both
use it:

```sh
MTLS_URL=https://combine.example.invalid:23234
git config --global http.$MTLS_URL/.sslCert   /path/to/client.crt
git config --global http.$MTLS_URL/.sslKey    /path/to/client.key
git config --global http.$MTLS_URL/.sslCAInfo /path/to/ca-bundle.pem
git clone $MTLS_URL/org/repo.git
```

### Proxy and certificates for GitHub

In local mode, a `policy:admin` holder can set the proxy and extra certificates
for connections to upstreams while the server runs:

```bash
curl -sS -X PUT "$COMBINE_URL/api/v1/network" -H @admin-auth-header -H 'Content-Type: application/json' --data @network.json
```

```json
{
  "http_proxy": "http://user:password@proxy.example:3128",
  "https_proxy": "http://user:password@proxy.example:3128",
  "no_proxy": "corp.example,10.0.0.0/8",
  "ca_bundle": "-----BEGIN CERTIFICATE-----\n..."
}
```

- `PUT` replaces everything: an empty or missing field clears it. `https_proxy` is
  the one GitHub connections use, since they are HTTPS.
- `GET` returns the same fields without the user name and password in proxy URLs.
  `http_proxy_has_credentials` and `https_proxy_has_credentials` say whether there
  are any. **Sending a `GET` result back with `PUT` therefore drops the password.**
- Once saved, even with empty fields, the settings replace the container's proxy
  variables (`HTTPS_PROXY` and so on) for upstreams. Until then those apply.
- They are used for Git import, sync and publish, pull mirrors over HTTPS, and
  polling GitHub for events, from the next operation on. Running Git operations
  finish with the old ones. SSH upstreams, webhooks and connections to other
  WorkFort services don't use them.
- `localhost`, `127.0.0.1`, `::1`, `host.docker.internal`, `host.containers.internal`
  and the hosts of Combine's own service URLs, including `COMBINE_HTTP_INTERNAL_URLS`,
  never go through the proxy.
- `ca_bundle` adds to the system's certificates and `--upstream-ca-cert`. Checks
  cannot be turned off.
- The database holds the proxy password in plain text, so protect it and its
  backups. Combine records who changed the settings and when, but never the values.

Without `--local-mode` the API answers `404` and saved settings are ignored.

## Checking stored Git LFS objects

On the server host, `combine admin lfs verify` reads every stored object and
compares it with its object ID and recorded size. `--repo <name>` limits it to one
repository. It only reports, and fails if it finds a problem.

With `--repair`, bad files move to `lfs/<repository ID>/corrupt` in the data
directory and their rows are deleted, so that the next push uploads them again.
Rows without a file are deleted too. If only the recorded size is wrong, it is
corrected and the file stays. Combine never deletes the files in `corrupt`.

## Runtime settings

Job schedules, maintenance workers, the default Git ref format and other
operational settings live in the database and change without a restart.
Managing them needs `policy:admin`:

```bash
combine settings list                                          # values and where each comes from
combine settings set git_maintenance_schedule "@every 30m"
combine settings changes                                       # who changed what
```

The flags `--git-maintenance-schedule`, `--git-maintenance-workers`,
`--upstream-sync-schedule` and `--git-ref-format`, and their environment
variables, are deprecated. They apply only while the database has no value. See
[the design](docs/2026-12-15-db-settings-design.md).

### GitHub tokens

Tokens stay in files on the server. `upstream_token_files` says which file
belongs to which GitHub org or user, and changes without a restart:

```bash
combine settings set upstream_token_files "Work-Fort=/run/secrets/gh-work-fort,KazW=/run/secrets/gh-kazw,/run/secrets/gh-default"
```

- Entries are `OWNER=PATH`; one bare `PATH` is the default for all other owners.
  Paths must be absolute as Combine sees them, without commas. The value replaces the whole list,
  and an empty one clears it.
- Token files must be in one directory: `secrets` in the data path, or the one that
  `--upstream-token-dir` (`COMBINE_UPSTREAM_TOKEN_DIR`, config key
  `upstream.token_dir`) names. For the example above that is `/run/secrets`. Other
  paths, and symlinks out of the directory, are refused when saved. One that is
  already in the database is skipped with an error in the log: its owner has no
  token until it is fixed, and the other owners keep working. The directory is
  only a startup option, so nobody can have other files of the server sent as a
  credential by changing settings.
- **Upgrading:** move the token files into the directory and update the paths, or
  set `COMBINE_UPSTREAM_TOKEN_DIR` to where they are.
- The registry and the files are read on each use, so rotated tokens apply too. If
  the file of a listed owner can't be read, the operation fails; it doesn't use the
  default.
- `--upstream-token-file` is gone: a start with it fails, and
  `COMBINE_UPSTREAM_TOKEN_FILE` and the config key `upstream.token_file` are
  ignored. When upgrading from a release before v0.64.0, which kept the list only
  there, save it with the command above.
- Tokens are only sent to `--upstream-allowed-hosts`, which stays a startup option.

## Forge tokens that people give

Combine can keep a GitHub token that a person gives it: briefly to import a
private repository, or longer as a grant for one. The tokens are encrypted in the
database (AES-256-GCM). The key is in a file outside of it. For now people can give one
to [import a private repository](#private-repositories). The server's own
[GitHub tokens](#github-tokens) are separate and never stand in for a person's.

| Setting | What |
|---|---|
| `--credentials-key-file` (`COMBINE_CREDENTIALS_KEY_FILE`, `credentials.key_file`) | The keys, one `VERSION:KEY` per line, each with 32 random bytes in base64 |
| `--credentials-mark-file` (`COMBINE_CREDENTIALS_MARK_FILE`, `credentials.mark_file`) | The freshness mark: a small file that tells whether the database is an old copy. Combine makes a lock file next to it |

Both must be outside the data directory. If a file is missing, wrong or damaged, or
if more than one server uses the database, only this feature is off. The
`credentials` check in `/v1/health` says why, and everything else keeps running.

### Setting it up

1. Make the key: `combine admin credentials new-key-file /safe/place/credentials.key`.
   Mount it as a read-only secret. Keep a copy apart from the backup of the
   database: without the key the stored tokens are lost.
2. Put the mark on a small persistent volume that no backup or snapshot contains.
   Combine must be able to write to the folder. Don't share or copy it: this
   version supports one server.
3. Stop Combine, and make the first mark as the user that Combine runs as, with
   the same settings as the server:
   `combine admin credentials recover --yes`
4. Start Combine.

With `--local-mode` Combine does all this by itself, once. Both files are then in
its state directory (`~/.local/state/combine`), which must be persistent and stay
out of backups of the data directory.

### Restoring a backup

**Every restore must end with the recovery command, also if Combine reports no
problem.** It ends all stored tokens and grants and cancels their queued work, so
access that somebody took away after the backup can't come back:

1. Stop Combine and restore the database. Leave the mark and the key as they are.
2. Run `combine admin credentials recover --yes`. If it fails, run it again. It
   refuses while Combine runs. If another server used the database until just
   before, wait 90 seconds.
3. Start Combine. People connect again.

If the command is forgotten, Combine notices that the database and the mark don't
match, and refuses to use any stored token. It **can't** notice it if the database
and the mark were reset together, such as by a snapshot of the whole machine. In
that case first revoke the affected tokens on GitHub, and then run the command.

After losing the key, make a new key file with a new `--key-version` and run the
same command. Combine never makes a replacement key.

### Changing the key

1. Add a line with a new version to the key file. `new-key-file --key-version 2`
   writes one to a new file. Combine reads the file again every 30 seconds.
2. `combine admin credentials switch-key 2`. It refuses while a running server
   lacks that key.
3. Combine encrypts the stored tokens again in the background.
   `combine admin credentials status` says when the old key can be removed.

## Web bundles

Combine stores private web bundles: immutable static web builds, such as a game
exported for the browser. A trusted service uploads them for a build job; the
bodies are the Proto types in `workfort/combine/v1/web_bundle.proto`, which also
defines the digest, the path rules and the error codes.

| Call | Body | Answer |
|------|------|--------|
| `POST /api/v1/bundles/uploads` | `BeginWebBundleUploadRequest` | The upload ID and the SHA-256 of each file to send, or the receipt if the job is done |
| `PUT /api/v1/bundles/uploads/{upload_id}/files/{sha256}` | The raw bytes of the file | `UploadWebBundleFileResponse` |
| `POST /api/v1/bundles/uploads/{upload_id}/complete` | None | The receipt: project, app, commit, job and bundle digest |
| `GET /api/v1/bundles/manifests/{project_id}/{app_id}/{digest}` | None | `WebBundleManifest`: the file index and launch metadata of one build |
| `GET /api/v1/bundles/files/{project_id}/{app_id}/{digest}/{path}` | None | The raw bytes of one file, with its stored media type |
| `POST /api/v1/bundles/promotions` | `PromoteWebBundleRequest` | `PromoteWebBundleResponse`: the build that is now live |
| `GET /api/v1/bundles/promotions/{project_id}/{app_id}/{channel}` | None | `WebBundlePromotion`: the live build and its revision |
| `GET /api/v1/bundles/visibility/{project_id}/{app_id}/{channel}` | None | `GetWebBundleVisibilityResponse`: who may open what is promoted on the channel |
| `POST /api/v1/bundles/visibility` | `SetWebBundleVisibilityRequest` | `SetWebBundleVisibilityResponse`: the setting after the change |
| `GET /api/v1/bundles/covers/{project_id}/{app_id}/{digest}` | None | The cover image of one build, for the signed-in user |
| `GET /api/v1/bundles/builds/{project_id}/{app_id}?page_size=&page_token=` | None | `ListWebBundleBuildsResponse`: every stored build of the app with its receipt and the channels it is live on |
| `POST /api/v1/bundles/promoted` | `ListPromotedWebBundlesRequest` | `ListPromotedWebBundlesResponse`: what is live and the caller may see, with launch metadata and the names of the project and its team |
| `GET /api/v1/bundles/cleanup` | None | Dry run: the old builds that a cleanup would remove and the bytes it frees (JSON, `policy:admin`) |
| `POST /api/v1/bundles/cleanup` | None | The same after removing them |

- Files are stored once per project. A bundle has at most 256 files and 2 GiB.
- A job has one receipt per app; retries return it. Different content for the
  same job replaces its unfinished upload, and gets `409 job_conflict` with
  the `existing_receipt` once the upload is complete.
- An upload that receives no file for an hour is dropped and its space released.
- Only the caller that began an upload can send its files and complete it, and
  each call checks `bundle:upload` again. Others get `403 forbidden`.
- Uploading never changes which build is live, and nothing is synced upstream.
- Promoting makes a build with a receipt live on a channel of its app, such as
  `live`. It names the revision it replaces, 0 for the first one, and gets
  `409 stale_revision` if that is not the current one. Repeating the request that
  made the live revision changes nothing. Rolling back is promoting an older
  build. Every revision is kept. A build with missing or damaged files on disk
  gets `422 no_receipt`: upload it again with a new job.
- `app_id` names the app. The deprecated `game_id` still works in its place;
  if both are sent they must be equal. Answers carry only `app_id`.
- Besides the codes in `web_bundle.proto` there are `invalid_request` (400),
  `upload_not_found` (404, also after an upload expired or was replaced: begin
  again), `unknown_file` (404) and `not_promoted` (404: nothing was ever
  promoted on the channel).

Uploads need the capability `bundle:upload`. Its rules match
`bundle:<project ID>/<app ID>` instead of a repository. Like `repo:forge_admin`,
`"*"` grants it only in rules for every repository and branch, and only
`policy:admin` can hand it out. Without an active policy nobody can upload.
Promoting needs `bundle:promote`, which works the same way; neither includes the
other. What is live can be read by holders of `bundle:promote` and by signed-in
people who may see the channel: the members of the team that owns the project,
and everyone signed in if the team [opened the channel](#who-may-open-an-app).
Anyone else gets `403 forbidden`, whether or not something is live.

```json
{"repo": "bundle:prj_1/*", "principals": ["nexus"], "capabilities": ["bundle:upload"]},
{"repo": "bundle:prj_1/*", "principals": ["flow"], "capabilities": ["bundle:promote"]}
```

A service that uploads for others gets `bundle:upload-for-owner` instead and
names the `owner` when it begins an upload; the owner then needs `bundle:upload`
on the app. See `combine skills show combine-auth`.

The builds of an app are listed one per receipt, the newest upload first. A page
has 50 unless `page_size` says otherwise, at most 500; pass `next_page_token` as
`page_token` for the next one. Holders of `bundle:read` or `bundle:promote` on
the app and signed-in members of the team that owns the project can read the
list. A service with `bundle:read` and `bundle:act-for-user` can name a user in
`X-WorkFort-User-Subject` to read it with that user's access. A project that the
caller may not see, an unknown one and an app without builds all get the same
`404 not_found`. Callers that may see the project but hold neither right on the
app, such as an agent of the team that owns it, get `403 forbidden`. Builds that
the cleanup removed are no longer listed.

The files are in `<data>/bundles`. The `web_bundle_budget` setting limits their
total size, counting the space that uploads in progress reserve. An upload that
does not fit gets `507 over_budget`; nothing is deleted to make room.

```bash
combine settings set web_bundle_budget 100GiB   # the default, 20GiB in local mode
```

### Who may open an app

Members of the Hive team that owns the project may open every build of its apps.
For everyone else, each channel of an app has a visibility:

| Visibility | Who may open the builds that are or were promoted on the channel |
|------------|------------------------------------------------------------------|
| `team` (default) | Only the team |
| `signed_in` | Every signed-in user |

Each channel also has a kind, `release` or `test`. `live` is a release channel
and any other a test channel until the team changes it. Only a release channel
can be `signed_in`.

- The same call changes both: `kind` is `WEB_BUNDLE_CHANNEL_KIND_RELEASE` or
  `WEB_BUNDLE_CHANNEL_KIND_TEST`, and without it the kind stays. `visibility` is
  always required. A change that would leave a test channel open to every
  signed-in user gets `409 test_channel` and changes nothing: set an open channel
  to `team` before or while making it a test channel.
- Every promotion and visibility in an answer carries the `kind`.
- Channels that were `signed_in` before Combine had kinds are release channels.
- Each channel counts by itself, so opening `live` leaves a test channel closed.
  A build that was never promoted on an open channel stays with the team.
- Builds that were live before stay open, so a new promotion cuts nobody off.
  Reading what is live only ever names the current build.
- Any member of the team can change it, signed in as themselves; no capability,
  API key or service can. Requests from other web origins are refused, except
  those in `http.cors.allowed_origins`, so that list must never include an origin
  that serves hosted apps (Pylon's app host names).
- Each change is logged and kept with who made it and when. Only the team sees
  that (`updated_by`, `updated_at`).
- A change applies from the next request, also back to `team`.
- Nothing is open to people who are not signed in, nor while Combine has no
  current copy of the Hive teams or the project has no team.

### Listing promoted apps

`POST /api/v1/bundles/promoted` lists what is live, one entry per app and
channel, for the signed-in user by the rule above. A service with
`bundle:act-for-user` can name a user in `X-WorkFort-User-Subject`; it gets the
apps that the user may see and for which it has `bundle:read`. Anyone else gets
`403 forbidden`.

- `project_ids` selects Hive projects, and `all_projects` every project. With
  neither the list is empty; both together get `400 invalid_request`. Projects
  that the user may not see are left out without an error.
- `team_ids` (Hive team IDs), `channel` and `title_query` narrow that. The search
  text matches the title or the display name of the owning team, in any case.
- All of this applies before paging. A page has 50 entries unless `page_size` says
  otherwise, at most 500; pass `next_page_token` as `page_token` for the next one.
- The order is by title without regard to case, then project, app and channel.
- Names come from the synced Hive teams. Members are never listed.

### Backing up and restoring builds

`<data>/bundles-promoted` holds the builds that are live on any channel, and for
each channel the last different build that was live before, to roll back to.
Back up this folder and the database; `<data>/bundles` can stay out. Other builds
are not in the backup.

- `objects` has the files as hard links to those in `<data>/bundles`, so they take
  no extra space. Both folders must be on the same volume. `index` has a copy of
  each build's file index, `<project ID>/<digest>.json`.
- Combine updates the folder right after each promotion and rollback, and repairs
  it on start. A failure is logged and tried again every 5 minutes; it never fails
  the promotion.
- Back up the database first, then the folder. The folder then has the live builds
  that the database names, even if one is promoted in between.

To restore after losing the disk:

1. Stop Combine.
2. Restore the database, and the folder to `<data>/bundles-promoted`. All of it must
   belong to the user that Combine runs as.
3. Start Combine. It checks the SHA-256 of each file and links it back into
   `<data>/bundles`, logging `restored a web bundle file from the backup folder`.
   The live builds then open again and can be rolled back.
4. The database still lists the other builds, but their files are gone. Upload one
   again with a new job before promoting it; until then promoting it gets
   `422 no_receipt`.

A log line `failed to update the backup folder of promoted web bundles` names the
files that the backup lacks.

### Removing old builds

Every hour Combine removes the builds that nobody needs any more. It keeps every
build that is or was live on any channel, so that rolling back always works, and
the newest 20 others of each app. Files that a kept build or an upload in
progress uses stay. Each removal is logged with the project, app, digest and
freed bytes. A removed build can't be promoted unless it is uploaded again.

```bash
combine bundles cleanup --dry-run                        # what would go, and the space it frees
combine bundles cleanup                                  # remove it now
combine settings set web_bundle_keep_unpromoted 20       # the default, per app
combine settings set web_bundle_cleanup_schedule "@every 1h"   # the default, or disabled
```

### Reading a build

The manifest and file routes are for the service that serves the apps, Pylon,
never for browsers. Both also answer `HEAD`; files support `Range` and `ETag`.
The service needs `bundle:read`, which works like `bundle:upload`, and
`bundle:act-for-user`:

```json
{"repo": "bundle:*", "principals": ["pylon"], "capabilities": ["bundle:read"]},
{"repo": "*", "principals": ["pylon"], "capabilities": ["bundle:act-for-user"]}
```

Each request names the signed-in user by OIDC subject in the header
`X-WorkFort-User-Subject`. Combine checks every time that the user may open the
build: see [Who may open an app](#who-may-open-an-app).

- `404 not_found` covers no access, an unknown build (no receipt for this
  project, app and digest) and a path that is not in the file index.
- `400 invalid_request` means that the header is missing or repeated, and
  `403 forbidden` that the service lacks a capability.
- `/ui/health` lists the API as `workfort.combine.v1.web-bundle` with its base
  path in `capability_base_paths`.

### Covers

The cover route is the only one for browsers. It takes the user's own sign-in
instead of a service's capabilities, and serves the file that the launch
metadata names as `cover`, with an `ETag`. The cover must be a PNG, JPEG or WebP
image of at most 5 MiB by its content, and its `media_type` in the file index
must match. Everything else is `404 not_found`: no access, a caller that is not
a person, an unknown build, no cover or one of another type.

## Build receipts and container images

A build receipt says which container image a build of a repository published, from
which commit and with which workflow. Combine writes one only after comparing its own
record of the build with Nexus, which ran it, and Factory, which holds the image. The
messages and all rules are in `workfort/combine/v1/build_receipt.proto`.

```yaml
nexus:
  authorities: ["nexus.example.com=https://nexus.example.com:9600"]
  cert: /path/to/combine.crt
  key: /path/to/combine.key
  ca_cert: /path/to/internal-ca.pem
factory:
  instances: ["fac_1=https://factory.example.com"]
  ca_cert: /path/to/internal-ca.pem
```

- The name of a Nexus is its lasting identity: its certificate must have this DNS name,
  whatever host the URL has. Never give the name to another Nexus.
- The ID of a Factory is its `factory_id`. Combine connects only to the configured
  URLs, never to an address from a request, job or image.
- Combine has no access of its own to Factory. It passes on the OIDC token of the caller,
  so Factory must accept Combine's audience. Callers with an API key or a client
  certificate see no receipts or images.

| Route, below `/api/v1/repos/{repo}` | Answer |
|-------|--------|
| `POST /build-receipts/verify` | `BuildReceipt`: `201`, or `200` if there was one |
| `GET /build-receipts?commit_sha=&page_size=&page_token=` | `ListBuildReceiptsResponse` |
| `GET /build-receipts/{receipt_id}` | `BuildReceipt` |
| `GET /image-repositories` | Factory's `ListImageRepositoriesResponse`: where builds of the repository publish |
| `GET /image-repositories/{factory_id}/{image_repo_id}/images?page_size=&page_token=` | Factory's `ListImagesResponse` |

- All need `repo:read` in Combine and `registry:read` in Factory. Without the latter,
  the answer is the same as if there were nothing.
- Verifying also needs `build_receipt:verify`, which must be named: `"*"` includes it only
  in rules for every repository and branch.
- If a configured Factory can't be asked, the answer is `503`, never a part of a list.
- What the uploader wrote into an image (labels, annotations, import source) is in
  `client_metadata`. It never counts for a receipt.

**Nothing in Combine starts Nexus builds yet.** Whatever does so must call `RecordDispatch`
in `internal/app/receipts` when it starts one. Until then there are no records, so verifying
answers `BUILD_NOT_FOUND` and the lists are empty.

## Reading one exact revision

Programs that read a few files, such as agents, can do it without a clone. They resolve a ref
once and then read only that commit, by the repository's ID and the commit's. The contract
is `workfort/combine/v1/revision_read.proto`. All routes need `repo:read`.

| Route, below `/api/v1/repos/{repo}/revisions` | Answer |
|-------|--------|
| `GET /resolve?ref=` | the `repo_id`, `commit_sha` and `tree_sha` that a branch, tag or reachable commit is now |
| `GET /{commit_sha}/tree?repo_id=&path=&limit=&page_token=` | one directory, 200 entries per page by default and 500 at most |
| `GET /{commit_sha}/file?repo_id=&path=&offset_bytes=&max_bytes=` | bytes of one file, 64 KiB by default and 256 KiB at most |
| `GET /{commit_sha}/search?repo_id=&query=&path_prefix=&case_sensitive=&limit=&page_token=` | the lines that have a text, 200 per page by default and 500 at most |

- Every call checks the permission again, and that a branch or tag still reaches the commit.
  Otherwise it is `revision_not_found`, the same as for a commit that doesn't exist.
- `path_bytes`, in base64url without padding, replaces `path` for names that aren't UTF-8.
- One call reads at most 100,000 directory entries, and 16 MiB from the start of a file.
- `query` is literal text of up to 256 bytes within one line, never a pattern. Case only
  counts with `case_sensitive=true`. `path_prefix` is compared as text, so `docs/` is a
  directory and `doc` also finds `doc.go`. A match has at most 512 bytes of its line.
- One search call reads at most 100,000 directory entries, 10,000 files and 16 MiB, for
  about 10 seconds. At a limit it answers with what it found and `truncated`, and mostly a
  `next_page_token` to go on from there. Files over 1 MiB are left out, which also sets
  `truncated`. Binary files are left out without it. The text is certainly not there only if
  no page up to the last one has matches or `truncated`.

## Exact-revision transfers between Forts

One Fort can offer the commits `base..head` of a repository to the Combine of another Fort,
which imports exactly those into quarantine and shows them on a review branch only when
somebody promotes them. The contract is `workfort/combine/v1/revision_transfer.proto`.

```yaml
transfer:
  fort_id: fort_b                               # of this Fort
  sources: ["fort_a=https://combine.fort-a.example"]   # where to import from
  source_identities: ["fort_a=combine-fort-b"]  # who this Combine is there
  recipients: ["fort_c=combine-fort-c"]         # who offers may be made to
  cert: /path/to/combine.crt                    # shown to the sources
  key: /path/to/combine.key
  ca_cert: /path/to/ca.pem                      # optional
```

| Route, below `/api/v1` | Permission |
|-------|--------|
| `POST /repos/{repo}/revision-offers` | `revision_transfer:offer` |
| `GET /revision-offers/{offer_id}` | `revision_transfer:offer`, or the peer with `revision_transfer:fetch` |
| `GET /revision-offers/{offer_id}/bundle` | the peer with `revision_transfer:fetch` |
| `POST /revision-offers/{offer_id}/revoke` | `revision_transfer:offer` |
| `POST /repos/{repo}/revision-imports` | `revision_transfer:import` |
| `GET /repos/{repo}/revision-imports`, also with `/{import_id}` | `repo:read`, `revision_transfer:import` or `revision_transfer:promote` |
| `POST /repos/{repo}/revision-imports/{import_id}/promote` | `revision_transfer:promote` |

- A rule must name each of these permissions. `"*"` never includes them, and neither does
  being a super admin. `revision_transfer:fetch` needs a rule for repo `"*"`, but gives no
  right on any repository.
- A source sees this Combine by its client certificate, never by a token of the caller. A
  request can't name a URL, and redirects aren't followed.
- The base must be in a main branch of the target, such as its default branch. Only a chain of commits with
  one parent each is accepted, without submodules, `.gitmodules` and Git LFS files.
- Imports are in repositories of their own below `<data>/quarantine`, which nothing serves.
  Bundles of offers are in `<data>/transfers`, until the offer is revoked or expires.
- Promoting creates a branch, but never the default or a protected one. It starts no
  CI, hooks, webhooks or mirroring.
- Deleting a repository doesn't delete its quarantine yet.

`combine transfer pull` moves an offer. The source gets only the `--source-*` credential, and
the target only the usual one:

```bash
combine transfer pull <offer-id> --repo team/app --source-fort fort_a \
  --source-url https://combine.fort-a.example --source-token-file ./fort-a.token
```

## App state

Combine can keep what hosted web apps store for each user. The module is off by
default, except in [local mode](#storage), and it is built to move to a service
of its own later. To turn it on,
create its storage folder and start Combine with `--app-state-enabled`
(`COMBINE_APP_STATE_ENABLED=true`):

```bash
mkdir <data>/app-state   # or mount a volume there
combine serve --app-state-enabled
```

The folder can be a volume of its own, to back it up and snapshot it separately.
Combine creates it only in local mode, because a missing folder can mean a missing
mount.
Uploads in progress stay inside it, in `incomplete`. If the folder is missing or
not writable, Combine logs an error, `GET /v1/health` warns in the check
`app-state`, and new slots and writes get `503 storage_unavailable`. If it is
missing when Combine starts, every call gets that until it is there, because the
folder also says [what was deleted](#deleting-app-state).

A slot belongs to one user and one build of an app. The user manages slots; the
app gateway loads and writes them. The bodies are the Proto types in
`workfort/combine/v1/app_state_user.proto`; the error codes are in
`app_state.proto`:

| Call | Body or query | Answer |
|------|---------------|--------|
| `GET /combine/v1/app-state/user/slots` | `project_id`, `app_id`, `bundle_digest`, `label_query`, `conflicts_only`, `page_size` (default 50, at most 200), `page_token` | The user's slots, last updated first |
| `POST /combine/v1/app-state/user/slots` | `CreateAppStateSlotRequest` | The new slot |
| `PATCH /combine/v1/app-state/user/slots/{slot_id}` | `RenameAppStateSlotRequest` | The slot |
| `DELETE /combine/v1/app-state/user/slots/{slot_id}` | None | `DeleteAppStateSlotResponse` |
| `POST /combine/v1/app-state/user/delete-all` | `DeleteAllAppStateRequest` (`{}`) | `DeleteAllAppStateResponse` |
| `GET /combine/v1/app-state/user/slots/{slot_id}/snapshots` | `conflicts_only`, `page_size` (default 50, at most 200), `page_token` | The slot's history and conflicts, newest first |
| `DELETE /combine/v1/app-state/user/conflicts/{snapshot_id}` | None | `DiscardAppStateConflictResponse` |
| `POST /combine/v1/app-state/user/snapshots/{snapshot_id}/fork` | `ForkAppStateSnapshotRequest` | The new slot |
| `POST /combine/v1/app-state/user/snapshots/{snapshot_id}/share` | `ShareAppStateSnapshotRequest`, at most 50 people | An invitation for each person |
| `GET /combine/v1/app-state/user/invitations` | `direction` (`received` or `sent`, required), `state`, `snapshot_id` (only with `sent`), `page_size`, `page_token` | Invitations, newest first |
| `POST /combine/v1/app-state/user/invitations/{invitation_id}/withdraw` | None | The invitation; for the sender |
| `POST /combine/v1/app-state/user/invitations/{invitation_id}/accept` | `AcceptAppStateInvitationRequest` | The new slot; for the recipient |
| `POST /combine/v1/app-state/user/invitations/{invitation_id}/decline` | None | The invitation; for the recipient |

- The user is always the person who signed in through OIDC. API keys and client
  certificates get `403 forbidden`. Policy rules and admin roles give no access,
  and someone else's slot or snapshot is `404 not_found`, like one that does not
  exist.
- Creating a slot requires a stored build that the user may open: they must be a
  member of the Hive team that owns its project (in local mode without a Hive,
  the owner from the seed). Otherwise create is `404 not_found`. Listing,
  renaming, deleting and discarding do not depend on it.
- Browsers can change app state only from Combine's own origin or one in
  `http.cors.allowed_origins`. Never list an origin that serves hosted apps there.
- Besides the codes in `app_state.proto` there are `invalid_request` (400, 413 or
  415), `forbidden` (403) and `storage_unavailable` (503).

### Fork and share a snapshot

A fork copies one snapshot into a new slot, for the same or another build of the
same app that the user may open. It is also how a conflict becomes a slot of its
own. The original stays as it is, and the copy uses the same stored files.

To share a snapshot, its owner invites people by user ID:

- An invitation is for one person and one fixed snapshot, never for later ones.
  Everyone named, and the sender, must already be allowed to open the build it is
  for. If one is not, nobody is invited and the answer is `404 not_found`.
- The recipient sees who sent it and must accept. That copies the files into a new
  slot of their own, and `shared_by` names the sender there and in its forks.
  App state may contain code, so clients must show the sender before an accept.
- **Withdrawing an invitation, or deleting the snapshot, only stops it from being
  accepted. Whoever accepted already keeps their copy.** Tell users before they
  share.
- Accepting checks the invitation, the sender's ownership, the recipient's access
  and their space in one transaction with the copy. If it fails, the invitation
  stays pending. A retry with the same `idempotency_key` gets the same slot.
- An invitation expires after `web_app_state_invitation_days`, or earlier if the
  sender asks for it. Sharing the same snapshot for the same build again renews a
  pending invitation instead of adding another.
- A snapshot with a pending invitation is not removed to make room for new ones.

### Load and write a slot

These calls are for the app gateway only: a service with the capability
`bundle:act-for-user`. Anyone else gets `403 forbidden`, people included. The
types are in `workfort/combine/v1/app_state_runtime.proto`, under
`/combine/v1/app-state/runtime/`:

| Call | Body | Answer |
|------|------|--------|
| `POST load` | `LoadAppStateRequest` | The current snapshot, or none while the slot is empty |
| `GET snapshots/{snapshot_id}/files/{sha256}` | None | The bytes of a file |
| `POST writes` | `BeginAppStateWriteRequest` | `write_id` and the files to send |
| `PUT writes/{write_id}/files/{sha256}` | The bytes of a file | `UploadAppStateFileResponse` |
| `POST writes/{write_id}/complete` | `CompleteAppStateWriteRequest` | The new current snapshot |

- Every call carries an `AppStateGrant`: in the body, or for the two calls with
  raw bytes in the header `Combine-App-State-Grant` (its JSON in unpadded
  base64url). The slot must belong to the user and the build it names, and the
  user must still be allowed to open the build. Otherwise the answer is `404
  not_found`, like for a slot that does not exist.
- If the gateway passes on the `Origin` of a write, it must be the grant's host.
- The slot switches to the new snapshot in one step when the write completes.
- A write that did not start from the current revision, because another device was
  faster, is kept as a conflict: a snapshot of the same slot beside its history.
  The answer is `409 stale_revision`, and `conflict` has the ID of the kept
  snapshot and the current revision, which does not change. Only the user can get
  at a conflict; the app cannot load it.
- A retry with the same `idempotency_key` resumes the write, or gets its result
  for 30 days. An unfinished write is dropped after an hour without a new file.
  If the snapshot was removed since, a repeated `complete` gets it without its
  files.
- Files are stored by SHA-256 for each user, in `objects`.

### Limits of app state

The limits are settings in the database. Changes apply to the next write, without
a restart, and a lower limit deletes nothing by itself:

| Setting | Default | Over it |
|---------|---------|---------|
| `web_app_state_snapshot_files` | `256` | `413 too_large` |
| `web_app_state_snapshot_size` | `32MiB` | `413 too_large` |
| `web_app_state_user_limit` | `512MiB` for each user | `507 over_quota` |
| `web_app_state_budget` | `20GiB` for all users together (`5GiB` in local mode) | `507 over_quota`, with a message that says the server is out of space |
| `web_app_state_writes_per_minute` | `30` new writes for each slot | `429 too_many_requests` with `Retry-After` |
| `web_app_state_keep_snapshots` | `10` for each slot | The oldest are removed when a write completes |
| `web_app_state_invitation_days` | `14` | New invitations expire after that many days (at most 365) |

- The user limit and the budget count every snapshot in full, conflicts included,
  also where files are stored once. Writes in progress reserve their size.
- A refused write changes nothing. If there was room when the write began but not
  when it completes, it stays open, and `complete` works once there is room.
- Forks and accepted copies count in full for the user who gets them.
- The current snapshot is always kept, and so is one with a pending invitation.
  Conflicts do not count as one of the 10, and are never removed to make room:
  they stay until the user discards them or deletes the slot.
- The metrics `combine_app_state_storage_used_bytes` and
  `combine_app_state_storage_budget_bytes` show the space, and
  [an alert rule](docs/prometheus/combine.rules.yml) fires at 80%.

### Discarding a conflict

In the list of a slot's snapshots, `conflict` marks those kept from a stale write.
To keep one, [fork it](#fork-and-share-a-snapshot) into a slot of its own first.
Discarding deletes it for good:

- Only a conflict can be discarded. The current snapshot and the history are
  `404 not_found`, and so is a conflict that is already gone.
- Its pending invitations are withdrawn. Forks and accepted copies stay.
- Its space is free at once, and files that nothing else of the user needs are
  deleted right after.
- Unlike a deleted slot, a discarded conflict is not recorded, so a restored
  backup brings it back.

### Deleting app state

A user can delete one slot, or everything at once with `delete-all`. Both are for
the signed-in user only; the app gateway cannot call them.

- The slots go in one step, with their history, conflicts and writes in progress.
  From then on the gateway gets `404 not_found` for them, also for an upload that
  is still running.
- Pending invitations to its snapshots are withdrawn. They stay in the lists of both
  people, with the slot's label, but can no longer be accepted.
- `delete-all` also clears the label on every invitation that the user sent or
  received, whatever its state, for both people. The invitations stay in the lists.
  One that the user received and that is still pending can be accepted, but only
  with a `label` (`400 invalid_request` without one). Sharing again sets the label
  again. The label a recipient gave when accepting is cleared too.
- Files that no other slot of the user has are deleted right after. If Combine
  stops in between, it deletes them on its next start. What other users have is
  theirs and stays.
- `delete-all` can be repeated safely.
- Combine logs the user ID and the number of slots, never labels, file names or
  content.
- Each deletion is recorded, with the ID of the slot and the time only, in the
  database and in the file `<data>/app-state/deletions`. Records never expire.

**A deleted slot can remain in older backups until they expire.** The records keep
it from coming back when one is restored.

### Backing up and restoring app state

Back up the database first, then `<data>/app-state` (`incomplete` can stay out).
Files that are deleted in between belong to slots or old snapshots that are gone
too. Copy the small file `deletions` more often if you can: a restore can only
apply the deletions that it knows of.

To restore:

1. Stop Combine.
2. Keep the newest copy of `<data>/app-state/deletions` that you have. Restore the
   database and the folder, then add the lines of that copy to the restored file:
   `cat newest-deletions >> <data>/app-state/deletions`. Repeated lines do no harm.
   Everything must belong to the user that Combine runs as.
3. Run `combine app-state cleanup`. It counts the files that the restored database
   does not know, such as those of slots that were deleted since. If the number is
   plausible, delete them with `combine app-state cleanup --delete`.
4. Start Combine. Before it serves any app state, it deletes the restored slots
   that have a record, and logs `deleted app state again that a restored backup
   brought back`.

### Moving app state

`combine app-state export` writes the app state of all users, tables and files, to
one tar file, and `combine app-state import` adds it to a server that has none:

```bash
combine app-state export app-state.tar    # on the old host
combine app-state import app-state.tar    # on the new one
```

- Run them on the host, as the user and with the configuration (such as
  `COMBINE_DATA_PATH` and `COMBINE_DB_DATA_SOURCE`) of the server. They refuse to
  run while a server uses app state, and a server does not start with it while they
  run. Stop Combine, or restart it with `--app-state-enabled=false`. With SQLite,
  stop it for an import, which can keep the database busy.
- Both sides need the same version of Combine. The new side needs an existing
  `<data>/app-state` folder. Limits are settings, and are not in the export.
- The import checks the SHA-256 of every file. If anything is wrong or missing, it
  imports nothing. After a crash, `combine app-state cleanup --delete` removes the
  files that it left, and it can be run again.
- An export fails if stored files are missing or damaged. `--skip-damaged` exports
  the rest.
- The file has private data of the users in plain form. Deletion records are in it
  too, but deleted slots are not. Delete it when you are done.

The code is in `internal/app/appstate`, with its database, folder and API in
`adapters` below it. It has its own tables (`app_state_*`),
migrations and database connections, imports no other package of Combine, and
only `cmd` imports it. A test checks that.

## API keys for agents

`/api/v1/api-keys` lets a `policy:admin` or `agent-key:manage` holder create, list and revoke `cbk_` keys for
agents, as Flow does for each local worker. A policy rule for a wildcard name
such as `local-worker-*` grants them access. See `combine skills show
combine-auth`.

## Shared policy API

Combine serves `workfort.policy.v1`, the policy API that all WorkFort services
share, under `/api/v1/policy/shared`. `GET /ui/health` lists it. The routes under
`/api/v1/policy` stay. Reading, `eval` and validating need what reading needs
there: `policy:read`, `policy:onboard` or `policy:admin`. Rolling back needs
`policy:admin`. Saving needs `policy:admin` or `policy:onboard`. With only
`policy:onboard`, the server checks every difference: a change that applies to an
admin, gives a privileged permission, `pr:merge`, `repo:admin`, or `repo:write`
or `webhook:admin` without the required limits (also by adding a member to a group
that has them), or changes or removes a policy test is refused with `403`.
`base_revision` is then required, and the policy must already be in the
database. See "Admin Tiers" in `combine skills show combine-auth`.

| Route | Returns |
| --- | --- |
| `GET /api/v1/policy/shared` | The current policy, structured and as its source, and whether you may replace it |
| `GET /api/v1/policy/shared/capabilities` | Every permission with a label, a description and the scope keys that narrow it |
| `GET /api/v1/policy/shared/revisions?before=&limit=` | Revisions, newest first (50 by default, at most 200) |
| `GET /api/v1/policy/shared/revisions/{revision}` | One revision. If it no longer validates, only its source |
| `POST /api/v1/policy/shared/eval` | Who may do what, and why |
| `PUT /api/v1/policy/shared` | Saves a draft, structured or HuJSON: `200`, `422` with a report if it is invalid or a test fails, `403` if you may not make this change, `409` if `base_revision` is not current |
| `POST /api/v1/policy/shared/validate` | The same report, without saving |
| `POST /api/v1/policy/shared/rollback` | Saves an earlier revision as a new one, with the same checks and status codes |

Permissions have three-part names there, such as `combine:repo:write` for
`repo:write`. The structured policy shows what the rules give today:

- `"*"` stays `"*"` in a rule for every repository and branch. In any other rule
  it becomes one grant per ordinary permission, never a privileged one.
- `branches` become one grant per pattern for `repo:write`, `pr:write` and
  `pr:merge`. The checks of other permissions ignore branches, so their grants
  have no `branch`.
- Rules for `bundle:<project ID>/<app ID>` have the scope key `bundle`.

`eval` answers three questions, with every grant that allows something as a
source. It uses the matching that Combine enforces:

```json
{"principal": "kaz", "permission": "combine:repo:write", "resource": {"repo": "flow", "branch": "master"}}
{"principal": "kaz", "resource": {"repo": "flow"}}
{"permission": "combine:repo:write", "anywhere": true, "principal_query": "lead", "limit": 50}
```

- With a `principal` and a `permission` it decides one, with only a `principal`
  all of them, and with only a `permission` it lists who has it (50 per page by
  default, at most 200). A `page_token` gets `409` once the policy or Hive's
  bundles have changed.
- `resource` is taken literally: without a `branch`, a rule for some branches does
  not count. `POST /api/v1/policy/check` without a branch asks about any branch.
- With `anywhere`, a bundle grant and its assignment that both have a pattern for
  the same key count if the patterns are equal, one is `*`, or one is a literal
  that the other matches (`flow-api` and `flow*`). Two different wildcard patterns
  do not count, so ask about a named `resource` to be sure.
- A grant to `*` is listed as `*`, not as everyone. A wildcard such as `ci-*` is
  listed as written, beside the names it matches that Combine knows.
- People count as signed in, without the groups in their tokens, which Combine
  does not know. The scopes of API keys are ignored.
- While Combine has no current copy of Hive's teams, a team is listed as
  `team:<slug>`, and its members are denied with `team_membership_unknown`.
- Only `policy:admin` holders see bootstrap admins, as in `/policy/check`.
- A `draft` can be evaluated as `hujson`, not in the structured form yet.
- A source names its rule by `id`, or as `rules[<index>]` if it has none.

### Access for the team of a project

A repository can belong to one Hive project, by its ID (`project_id` in the answers
of `/api/v1/repos`; `project_name` is only a label). Two forms in the policy use it,
so that a new project needs no rules of its own:

- `"repo": "self"` stands for the repositories whose project belongs to a team that
  the caller is in now. It works in rules, bundles and bundle assignments. For a
  repository that is really named `self`, write `[s]elf`.
- `"branch": "!~DEFAULT_BRANCH"` stands for every branch but the default one. Tags
  are not included.

`combine:repo:create` creates a repository for a project of one's own team, whichever
rule gives it. Only `policy:admin`, `*` in a rule for every repository and branch, and
super admins include it for the projects of every team. It gives nothing on repositories that exist, also not to
the person who created one.

Nobody has these rights until an administrator adds a rule. This one gives the
members of each team the usual rights on their projects. It is also in
[docs/policy/team-access.hujson](docs/policy/team-access.hujson), with tests:

```jsonc
{"id": "team-access", "principals": ["*"], "grants": [
  {"permission": "combine:repo:read", "scope": {"repo": "self"}},
  {"permission": "combine:repo:write", "scope": {"repo": "self", "branch": "!~DEFAULT_BRANCH"}},
  {"permission": "combine:pr:read", "scope": {"repo": "self"}},
  {"permission": "combine:pr:write", "scope": {"repo": "self"}},
  {"permission": "combine:repo:create", "scope": {"repo": "self"}}
]}
```

- Members can't merge, push to the default branch or change settings on GitHub.
- [Who may merge](#who-may-merge) comes first: a member can't get past it, even with
  a rule that gives more.
- Access follows the project: when it moves to another team, that team has the
  access and the previous one doesn't. A project that is unknown, deleted or listed
  by several teams gives nothing, and neither does a copy of the teams older than
  `hive_team_stale_after`.
- While a repository is empty, `!~DEFAULT_BRANCH` matches nothing, because the first
  push decides which branch is the default. Someone with an unlimited `repo:write`
  makes that push, or the person that a service
  [created the repository for](#calls-on-behalf-of-someone-else).
- Linking a repository to a project, or to another one, changes who has access. It
  needs `repo:admin` on the repository and `repo:create` in the team of the new
  project. Super admins and holders of `policy:admin` may link to the project of any
  team.
- `private` has no effect while a policy is active.

### Extra rights for the Leads of a project

`"repo": "self:lead"` stands for the repositories whose project the calling agent is a
Lead of. It is a reserved word, not a pattern, and works wherever `"self"` does. Combine
never adds this rule by itself:

```jsonc
{"id": "project-lead-access", "principals": ["*"], "grants": [
  {"permission": "combine:pr:merge", "scope": {"repo": "self:lead"}}
]}
```

- It lets a Lead merge, and nothing else: not push to the default branch, publish or
  administer the repository.
- Only an agent that Hive lists in `lead_agent_ids` of exactly this project counts,
  proven by its certificate or by a key that it created. A Lead of another project of
  the same team doesn't, and neither does a person.
- Combine asks Hive each time, and never relies on its copy of the teams alone. If
  Hive can't be reached and no other rule allows the call, the answer is `503` with the
  code `unavailable`, and a `git push` is refused.
- Because of that, use it for rare actions such as merging. For `combine:repo:read`, each
  repository in a list would ask Hive.

### Calls on behalf of someone else

A service such as Flow can call the routes under `/api/v1/provisioning/` and
`/api/v1/workflow-actions/` for a person who isn't signed in to Combine. Its request names the person, the issuer of their
sign-in and the Hive team (`workfort/common/v1/delegation.proto`). On every call,
repeated ones included, Combine checks the service's right to do this and then the
person's own rights. The service's other rights never count for the person.

The right names one service, one operation and one Hive team by its ID:

```jsonc
{"principals": ["flow"], "grants": [
  {"permission": "combine:delegate:repo-preview", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:repo-create", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:webhook-create", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:repo-conditional-delete", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:webhook-conditional-delete", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-start", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-status", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-cancel", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:import-resume", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-publish-branch", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-pr-open", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-pr-update", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-merge", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-status", "scope": {"team": "tm_7"}},
  {"permission": "combine:delegate:workflow-revoke-publication", "scope": {"team": "tm_7"}}
]}
```

- None of these rights implies another, so a service that may start an import can't
  read, cancel or resume one, and one that may publish can't merge.
- `*`, admin status, patterns, groups, teams, bundles and `bundle:act-for-user` never
  give it, so each new team needs its own grants, by hand or as a setup grant (below).
- Without an active policy these calls are refused.
- Among agents, only Leads of the repository's project can be acted for, and only by the
  workflow actions. Combine asks Hive's team directory on every call and again right
  before each write, so `team:read` in Hive is enough.
- The person must be in Hive's teams, and the issuer must be exactly the one that
  their tokens carry. With `--oidc-issuer` alone that is the URL without a slash at
  the end. With `--oidc-jwks-url` it is the URL as configured.
- A team or project that Combine doesn't know yet makes it ask Hive once. If it is
  still unknown, the answer is `503`, not a refusal.
- The table `delegation_audit` records each call of a service that has the right, with
  the service and the person. Calls without the right are only in the log.

#### Setup grants for new teams

Instead of adding these grants by hand for each new team, the policy administrator can
opt in once, for one service and one operation
(`workfort/common/v1/delegation_opt_in.proto`). Combine then issues the grant by itself,
at the first call for a team that Hive created after the opt-in. This is off by default.
All routes, reading included, need `policy:admin`; `policy:onboard` isn't enough.
`GET /ui/health` lists them as `workfort.common.v1.delegation_opt_in`.

| Route under `/api/v1/policy/setup-grants` | Does |
|---|---|
| `GET /rules` | Lists the rules, their `revision` and the operations that can be opted in to |
| `POST /rules/enable` | Turns operations on for one service. Needs `base_revision` and an answer from Hive: `409` if the rules changed, `503` if Hive can't be read, and then nothing is saved. |
| `POST /rules/disable` | Stops new grants. Issued ones keep working. |
| `GET /grants?service_principal=&operation=&team_id=&include_revoked=&limit=&page_token=` | Lists issued grants, whatever the state of their rules (100 by default, at most 500) |
| `POST /grants/revoke` | Revokes one grant for good |
| `POST /grants/bulk-revoke` | Revokes the grants of one service for the given operations, in `team_ids` or in `all_teams` |

- The `combine:delegate:workflow-*` operations can't be opted in to.
- An operation that is turned on again covers only teams created after that.
- A revoked grant is never issued again. Grants in the policy are separate: nothing here
  lists or changes them, and they work next to a revoked one.
- If Hive's team history no longer matches the opt-in, Combine suspends the rule until
  an administrator enables it again.

#### Calls that make changes

These calls make changes. Each has an `idempotency_key`: repeating the same request with
the same key gives the original answer and changes nothing.

| Call | Does |
|---|---|
| `POST /api/v1/provisioning/repos` | Creates a repository, with the person as its creator. `upstream` is refused for now. |
| `POST /api/v1/provisioning/webhooks` | Adds a webhook. The person needs `webhook:admin`, or the same run created the repository for them. |
| `POST /api/v1/provisioning/repos/{id}/conditional-delete` | Removes a repository that the given key created, if nobody used or changed it. |
| `POST /api/v1/provisioning/webhooks/{id}/conditional-delete` | Removes a webhook that the given key created, if nobody changed it. |

- A push, an issue, a pull request or a webhook from elsewhere counts as a use, for
  good: emptying the repository doesn't undo it. Repositories that no service created
  always count as used.
- Nothing is adopted: a name with a repository or only a directory behind it is taken.
- After `OUTCOME_UNKNOWN`, repeat the call with the same key.
- The person may make the first push into the new, empty repository, if they may still
  create repositories for the project. They must use Git over HTTPS with their OIDC
  token, because an SSH key or an API key doesn't prove who holds it. The push creates
  exactly one branch, which becomes the default one, and works once. Later pushes over
  SSH follow the usual rules. The merge policy still applies, so there is no such push
  with Upstream only. It gives no right to sync or publish.

`POST /api/v1/provisioning/preview` changes nothing. It says whether a name is free,
who would see the new repository, and what stands in the way (`blocked_reasons`):

- The audience comes from the rules, so administrators and others with access count
  as well. If a rule lets everyone read, the repository can't be for the team alone.
  A repository for named members is never possible.
- The audience has a digest of who has access and how. Unrelated changes to the policy
  don't change it.
- For a `public_url` it reads the refs of the source like an import does, and answers
  with the default branch and, if the source is on a known forge, its ID there.
- For an `import_ref` it answers with what Combine verified when the person made it. It
  doesn't use the reference up.
- With a `forge_grant_id` it shows the grant as it is, and with `can_publish` whether its
  account could push there now. That is never consent.
- Forks are blocked for now.

#### Imports in the background

| Call | Does |
|---|---|
| `POST /api/v1/provisioning/imports` | Starts an import and answers `202` with an `operation_id` |
| `POST /api/v1/provisioning/imports/{id}/status` | Shows the import as it is now |
| `POST /api/v1/provisioning/imports/{id}/cancel` | Stops it. A repository that is published already stays, and is in `retained`. |
| `POST /api/v1/provisioning/imports/{id}/resume` | Publishes an import that waits, to the audience confirmed now, without a second fetch |

- **The source** is an `import_ref` for a [private repository](#private-repositories), or
  a `public_url`: HTTPS, without credentials or parameters, on a host
  of `--upstream-allowed-hosts`. Combine reads it without any token or key, and checks
  each redirect like the address itself. What can't be read that way is
  `SOURCE_NOT_PUBLIC`. `contribution` is refused for now. With a `forge_grant_id` for
  the same repository, public or private, Combine syncs it from then on.
- **The content** is all branches and tags. LFS objects and submodules are not
  fetched, because their addresses come from the content: a repository with LFS files
  arrives with their pointers alone.
- **Until it is published** the content is in `<data>/repos/.provisioning`, where no
  route and no Git access reaches it. The repository appears in one step.
- **The audience** is checked at the start and again before publishing. If it changed,
  the import waits for a `resume` for at most 24 hours after the fetch, then expires.
- **After a restart** an import goes on. A fetch that was cut off starts again, one
  that was complete never does.
- **A replacement** for the same step can start once `staged_disposed_at` is set, which
  means that nothing of the earlier import is left.
- An imported repository counts as used, so `conditional-delete` never removes it.

##### Private repositories

Whoever can read a repository on GitHub and may create one at the destination can import
it. The person gives Combine their token directly, signed in as themselves. The service
only gets the `import_ref`.

| Call | Does |
|---|---|
| `POST /api/v1/import-sources` | Takes `source_url`, `token` and `team_id`, checks what the token can read, and answers `201` with an `import_ref` |
| `DELETE /api/v1/import-sources/{import_ref}` | Deletes the token, and cancels an import with it that runs or waits. What is published stays. |

- It needs the key and the mark of [Forge tokens that people give](#forge-tokens-that-people-give).
  Without them the calls answer `UNAVAILABLE` and say why, and nothing is stored.
- The token goes only to the configured forge, never to a redirect elsewhere. Combine
  deletes it as soon as the fetch ends. The server's own tokens are never used.
- A reference is for one person, forge account, repository and team, for one import, and
  has to be used within an hour. Every other use gets the same `IMPORT_REF_INVALID`.
- Repeating the start with the same key gives the import also when the reference is spent.
- If Combine crashes during the fetch, the token is deleted and the import fails. It then
  needs a new reference. After an orderly restart the fetch starts again.
- If the repository was renamed or replaced since the person made the reference, or the
  token was revoked, the import fails with `UNAVAILABLE`.
- An import gives no right to push back.

##### Limits

Over a limit, an import fails with `LIMIT_EXCEEDED`:

```sh
combine settings set import_max_size 5GiB        # on the disk, while it is fetched
combine settings set import_max_duration 1h      # from the start to the end of the fetch, 1m to 24h
combine settings set import_max_concurrent 4     # running at once, 1 to 64; more are refused
```

#### Access to a repository on another forge

A person can give Combine lasting access to one repository on GitHub. This needs the
key and mark files for credentials. Only the person themselves can call these, signed
in with OIDC:

| Call | Does |
|---|---|
| `POST /api/v1/forge-grants` | Checks the token with the forge and stores it encrypted. No answer or log ever has it. |
| `GET /api/v1/forge-grants` | Lists the person's grants, newest first |
| `POST /api/v1/forge-grants/{id}/revoke` | Ends a grant, stops what uses it and deletes the token |

- **A grant names what it allows:** `SYNC`, `PUSH_BRANCH`, `OPEN_PULL_REQUEST`, `MERGE` or
  `CREATE_REPOSITORY`. Actions can be taken away, never added, and `MERGE` never passes
  the merge policy. `OWNER_ONLY` is for the person alone, `PROJECT_LEADS` also for the
  Leads of the project.
- **It is for one repository,** by its ID on the forge. It waits for at most an hour
  until a repository here is created with it (`forge_grant_id` in
  `POST /api/v1/provisioning/repos` or `/imports`). An import that runs keeps it.
- **Creating a repository on GitHub** takes `repo.upstream` with exactly the name in the
  grant. If the answer of GitHub is lost, the call answers `OUTCOME_UNKNOWN`. Repeat it
  with the same key: Combine looks for the repository and never creates a second one. It
  never deletes one there either, and lists it in `retained`.
- **Such a repository is synced with its grant only,** never with a token of the server.
  Publishing with the server's token is refused for it.
- **Combine ends a grant** and deletes the token when the person leaves the team, the
  project moves, the token stops working, or the repository gets another owner or
  visibility. It checks every minute, asks GitHub every 15 minutes, and checks everything
  again before each use.

#### Contributing to an upstream through a fork

For a project that others maintain, a repository here can be connected with two on GitHub:
the **upstream**, where commits, events and pull requests are, and a **fork** of it, where
branches are published. Both are known by their ID there, never by a name.

1. The person gives access with `target.fork` (`upstream_url` and `fork_url`) in
   `POST /api/v1/forge-grants`. GitHub must confirm that one is a fork of the other.
   Merging is not among the actions of such a grant.
2. The import has the same two in `contribution`, with `upstream_base_ref`, and
   `MERGE_POLICY_UPSTREAM_ONLY`. The preview takes `contribution` too.

`GET /api/v1/provisioning/repos/{repo_id}/contribution` returns the connection. It needs
`repo:read` and is not for services that act for somebody. For a repository without one
the answer is 200 with an empty `RepoContribution`.

- **Publishing** goes to the fork only, never to the main branch and never as a first push.
  Pull requests go from `<fork owner>:<branch>` to a branch of the upstream that is
  `upstream_base_ref` or its default branch.
- **Only the upstream's maintainers merge.** Combine refuses it for everyone, and the merge
  policy and the upstream of such a repository can't be changed.
- **Before each write** Combine looks at both again. If the owner or the visibility of one
  changed, or it is no fork any more, the answer is `CONFIRMATION_REQUIRED`, `fork_verified` is
  false, and the person must give access again. A new name is fine.
- **A public upstream is read without a token,** also after the grant ended. A private one is
  read with the token of the person. Neither needs a webhook or more than read access there.
- **If the upstream has another owner or visibility,** syncing and events stop too, and its name
  and address here stay as they are, until the person gives access again.
- **Events** are those of the pull requests that Combine opened, and their reviews. Issues,
  releases and CI runs of the upstream are left out. GitHub allows few requests without a
  token, so a public upstream is asked every 5 minutes at most, about two pull requests at
  a time.
- **After a merge upstream**, also a squash or a rebase, Combine syncs and closes the pull
  request here if the ID of the repository, the number and the head commit match. If the branch
  here has moved on, it stays open.

#### Actions for a work item

With such a grant, a service publishes and merges for a work item, on behalf of a person
or of a Lead that acts as itself:

| Call (`POST /api/v1/workflow-actions/...`) | Needs `combine:delegate:` | The actor needs | Does |
|---|---|---|---|
| `publish-branch` | `workflow-publish-branch` | `repo:write` | Pushes exactly the reviewed commit to a branch, never with force |
| `upstream-pull-requests` | `workflow-pr-open` | `pr:write` | Opens a pull request on the forge |
| `upstream-pull-requests/update` | `workflow-pr-update` | `pr:write` | Changes its title and text |
| `merge` | `workflow-merge` | `pr:merge` | Merges a pull request, in Combine or on the forge |
| `operations/{id}/status` | `workflow-status` | to be the same actor | Says how one of these calls went |
| `revoke-publication` | `workflow-revoke-publication` | to own the grant | Takes everything but syncing out of the grant |

- After `OUTCOME_UNKNOWN` or a timeout, repeat the call with the same key. Combine looks
  for what happened and never opens a second pull request.
- The default branch only changes by a merge. The one exception is the first push into a
  repository that Combine created empty (`create_default_branch`).

See [the design](docs/2026-12-27-workflow-actions-design.md).

### Saving

A HuJSON draft is stored as it is, while `PUT /api/v1/policy` and `combine policy
import` still store only what Combine knows, without comments. A structured draft
edits the stored document:

- Top-level keys that Combine does not know stay, with their comments. A rollback
  leaves them as they are now.
- Comments of groups and of rules with an `id` stay. The report counts the others,
  which are lost, in `comments_dropped`.
- A rule whose grants did not change keeps its form, also a `"*"` for one
  repository. Others are stored with `repo`, `capabilities` and `branches` if
  these can say the same, else with `grants`:

```jsonc
{"id": "docs", "principals": ["team:docs"], "grants": [
  {"permission": "combine:*:read"},
  {"permission": "combine:repo:write", "scope": {"repo": "docs*", "branch": "feat/*"}}
]}
```

### Tests in the policy

The document can have tests. They run on every save and rollback, on the older
routes and in `combine admin policy import` too, and a policy that fails one is
not saved. `combine policy check <policy-file>` runs them as well, but knows no
teams and bundles from Hive. A separate tests file still works there.

```jsonc
"tests": [
  {"name": "docs", "principal": "docs-lead", "resource": {"repo": "docs", "branch": "feat/x"},
   "allow": ["combine:repo:write"], "deny": ["combine:repo:admin"]}
]
```

- `principal` is the name or ID of one user or agent.
- A grant for some branches or repositories does not count for a `resource` that
  names none.
- Bootstrap admins count for nothing in tests.

## Who may merge

A person who administers a repository can limit who may merge into its main
branch: only a person or a Lead of the repository's project
(`MERGE_POLICY_LEAD_APPROVES`), only a person (`MERGE_POLICY_HUMAN_ONLY`), or nobody
in Combine because the upstream's maintainers decide (`MERGE_POLICY_UPSTREAM_ONLY`). It holds for
merges here and on GitHub, for `git push` and for publishing, and no right
passes it, not even super admin:

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" \
  -d '{"merge_policy": "MERGE_POLICY_HUMAN_ONLY", "expected_revision": "0"}' \
  https://combine.example.com/api/v1/provisioning/repos/<id>/merge-policy
```

With `MERGE_POLICY_LEAD_APPROVES`, a merge into the main branch also needs an approval of
exactly this commit by somebody other than the author, and passed checks on the forge.
For a pull request on the forge, only its own reviews there count, not those in Combine.
This holds for `workflow-actions/merge` too: its `expected_head_sha` is no review. If
Combine can't read which checks the forge requires, it refuses the merge. On GitHub these
are the checks of rulesets and of the older branch protection, and to read the latter the
token needs the *Administration* permission (read). Reviews from
before this rule don't count, so review again. See
[which reviews and checks count](docs/2026-12-27-workflow-actions-design.md#reviews-and-checks).

`$TOKEN` is the OIDC token of the person; API keys, SSH keys and certificates
don't prove that a person is calling. `<id>` is the `id` of the repository in
`GET /api/v1/repos/<repo>`.

**People and agents with direct rights on GitHub can still merge and push
there**, and the sync brings that in. Protect the branch on GitHub too. See
[the design](docs/2026-12-27-merge-policy-design.md), also for the first commit
of an empty repository.

## Webhooks to internal hosts

Combine refuses to send webhooks to private and internal addresses. To reach a
service on your own network, list its hostname in the config file:

```yaml
webhook:
  internal_hosts:
    - hooks.example.invalid
hive:
  cert: /path/to/combine.crt
  key: /path/to/combine.key
  ca_cert: /path/to/internal-ca.pem
```

or in the environment, as `COMBINE_WEBHOOK_INTERNAL_HOSTS`, separated by commas.

- Entries are exact ASCII hostnames; case does not matter. With a wildcard, IP
  address, address range, port or URL, Combine does not start. A webhook URL
  with a non-ASCII hostname never counts as listed.
- A listed host may resolve to a private address (RFC 1918, `fc00::/7` or
  `100.64.0.0/10`). Loopback, link-local, cloud metadata and unspecified
  addresses stay blocked for every host. Combine checks the address it connects
  to, for each delivery, so a DNS change cannot get around this.
- Creating a webhook, or changing its URL, applies the same rules: a refused URL
  or a hostname that does not resolve gets a 400 and is not saved.
- Deliveries to listed hosts must use `https`. Combine presents the client
  certificate it also uses for Hive (`hive.cert` and `hive.key`, required here
  even without `hive.url`) and trusts `hive.ca_cert` besides the system's
  certificates. It reads the files for each delivery, so rotated ones need no
  restart.
- All other webhooks get no client certificate and trust only the system's
  certificates.
- Anyone who may manage a repository's webhooks can then send requests to any
  path and port of a listed host as Combine, with its client certificate, and
  read the answer in the delivery log. List only services that expect Combine's
  webhooks, never Hive or another service that grants that certificate wider
  rights.

This list is a security boundary. It is therefore a bootstrap setting: there is
no database setting, API or flag for it, and changes need a restart.

## Sending webhook deliveries again

Combine stores every webhook delivery. Send one again, or all that failed since
a time, with the right to manage the webhook (`webhook:admin`):

```bash
combine webhooks redeliver my/repo 3 6f1c2e9a-e04b-11f1-8a53-0242ac120002
combine webhooks redeliver my/repo 3 --failed --since 2026-12-23T15:54:00Z
```

- A redelivery sends the stored body unchanged to the webhook's current URL,
  with a new delivery ID and timestamp. It follows the same address rules as any
  delivery and is stored as a delivery of its own.
- A delivery failed if it got no 2xx answer. `--failed` goes from the oldest to
  the newest and skips deliveries that were already sent again. If a redelivery
  fails too, the next call can send that one again.
- One call sends at most 500 deliveries and starts none after two minutes. The
  answer says how many were `sent`, `skipped` and `failed`, and how many are
  `remaining`; run it again for those.
- Inactive webhooks get no deliveries, and redeliveries to them are refused (409).

The REST endpoints are `POST /api/v1/repos/{repo}/webhooks/{id}/deliveries/{delivery_id}/redeliver`
and `POST /api/v1/repos/{repo}/webhooks/{id}/deliveries/redeliver?failed=true&since=<RFC 3339>`.

## GitHub upstream pull requests

`combine upstream prs` lists, reads, updates, reviews, merges and closes pull
requests on a repository's GitHub upstream with the repository's upstream token,
for example to move one to another base branch:

```sh
combine upstream prs update my/repo 12 --base master
combine upstream prs update my/repo 12 --title "New title" --body "New description"
```

The REST endpoint is `PATCH /api/v1/repos/{repo}/upstream/prs/{number}` with any of
`base`, `title` and `body`, the MCP tool `combine_upstream_prs_update`. Fields that are
left out stay as they are. It needs `pr:write` on the pull request's target branch
and, for a new `base`, on that branch too.

## GitHub upstream events

Combine can poll a repository's GitHub upstream and record what happens there
(issues, pull requests, reviews, workflow runs, an overall CI result per
commit (`failure`, `cancelled` or `success`), releases) in an ordered feed that
other services read. It is off by default; enable it per repository:

```bash
combine repos upstream my/repo --upstream-events            # opt in
combine repos upstream my/repo --release-workflow Publish   # default: Release
combine repos upstream my/repo                              # settings and poll status
combine repos events my/repo --after 42 --json              # read the feed
```

The REST endpoint is `GET /api/v1/repos/{repo}/upstream/events?after=<seq>&limit=<1..500>`
and needs `repo:read`. It answers with `workfort.combine.v1.UpstreamEventPage` as
ProtoJSON: `seq`, `run_id` and the cursors are strings, and empty fields are left
out, also `events`. Polling uses the tokens of `upstream_token_files`
(see [GitHub tokens](#github-tokens)).
Server-wide settings live in the database and apply without a restart:

```bash
combine settings set upstream_events_poll_interval 60s
combine settings set upstream_events_retention_days 30
```

An interval of `0` disables polling. See
[the design](docs/2026-12-15-upstream-events-design.md) for event types and
guarantees.

## GitHub upstream issues

Read and answer the issues on a repository's GitHub upstream through Combine.
Combine uses the repository's upstream token, which never leaves the server
(see [GitHub tokens](#github-tokens)):

```bash
combine upstream issues list my/repo --state open --limit 50
combine upstream issues get my/repo 34                      # with its comments
combine upstream issues comment my/repo 34 --body "Fixed in v1.2.0."
combine upstream issues close my/repo 34 --reason not_planned --comment "Out of scope"
combine upstream issues reopen my/repo 34
```

| Endpoint under `/api/v1/repos/{repo}/upstream` | Needs |
|------------------------------------------------|-------|
| `GET /issues?state=open\|closed\|all&limit=<1..100>&cursor=<next_cursor>` | `issue:read` |
| `GET /issues/{number}` | `issue:read` |
| `POST /issues/{number}/comments` with `body` | `issue:write` |
| `POST /issues/{number}/close` with optional `comment`, `reason` (`completed` or `not_planned`) and `on_behalf_of` | `issue:write` |
| `POST /issues/{number}/reopen` with optional `comment` and `on_behalf_of` | `issue:write` |

- The rights are those for Combine's own issues of the repository. Whoever has
  them can also use the upstream's issues.
- The upstream token needs GitHub's *Issues* permission, read or write. Without
  it the answer is 424 `forge_access_denied`.
- Pull requests are not issues here: lists leave them out and their numbers
  give 404. Issues that were transferred to another repository give 404 too.
- Combine logs who commented, closed or reopened, and `on_behalf_of` or the
  `X-WorkFort-Actor` header. Neither affects rights or is sent to GitHub.
- The MCP bridge has the same calls as `combine_upstream_issues_list`, `_get`,
  `_comment`, `_close` and `_reopen`.

## Storage usage

`GET /v1/storage/usage` says what Combine stores, for the Fort's storage page. The
path is the same on every WorkFort service. The answer is a `StorageUsage`, and the
contract is `workfort/common/v1/storage_usage.proto` in Proto. The call needs a
sign-in and changes nothing.

| Bucket kind | One bucket is | `live_bytes` | Who sees it |
|---|---|---|---|
| `repository` | A repository | Its Git files on disk and its LFS objects | `repo:read` |
| `bundle` | All web bundles of an app; its ID is `<project ID>/<app ID>` | The distinct files that its builds and uploads use | Who may list the builds of the app |
| `app_state` | What an app stores for the caller; its ID is `<project ID>/<app ID>` | The distinct files of the snapshots that the caller's slots keep, conflicts included | Only the person whose [app state](#app-state) it is, signed in as themselves |

- `bucket_kind`, `page_size` (50 if absent, at most 200) and `page_token` choose
  the buckets. A token works only for the same caller and kind, and until Combine
  restarts. After a `400`, start again at the first page.
- `fort_totals` and the `estimated_reclaimable_bytes` of buckets need
  `policy:admin`, the right to [remove old builds](#removing-old-builds). Apps of
  a project share files, so the estimate would tell other callers of apps that
  they can't see.
- `estimated_reclaimable_bytes` is what removing old builds would free. Combine has
  no cleanup for repositories, so their buckets have no estimate.
- `pending_gc_bytes` are files of expired uploads that weren't removed yet.
  Unreachable Git objects stay in the `live_bytes` of their repository until Git
  removes them.
- `locked_backup_bytes` is always absent: backups are made outside of Combine.
- If a repository can't be read, the answer is `incomplete` for those who see it or
  the totals, and the counts that include it are absent.
- A count is used again for 30 seconds; `as_of` is when it began. While the first
  one takes long, the answer is `incomplete` with the reason `COUNTING`.
- App state is counted while it is turned on. Nobody sees the app state of others
  in buckets, not even with `policy:admin`; it is only part of `fort_totals`. Each
  user has files of their own, so what two users have in common counts twice.
- Files of app state that nothing uses any more are in `pending_gc_bytes` until the
  cleanup removes them. Uploads in progress aren't counted anywhere.
- If app state can't be read or its folder isn't writable, the answer is
  `incomplete` for those who have some or see the totals, and the counts that
  include it are absent.

## Health and metrics

`GET /v1/health` needs no authentication and reports each check on its own,
in the same shape as the other WorkFort services:

```json
{"status":"degraded","checks":[
  {"name":"db","severity":"ok"},
  {"name":"hive-sync","severity":"ok","message":"last success 12s ago"},
  {"name":"upstream-poller","severity":"warning","message":"1 of 4 repositories have not polled successfully in 15m0s"}]}
```

| Check | Present | Fails as |
|-------|---------|----------|
| `db` | always | `error` when the database does not answer a ping |
| `upstream-poller` | when the poller runs (`ok` while polling is off or no repository opts in) | `warning` when a repository with upstream events has had no poll in which every source succeeded for 3 poll intervals, at least 15 minutes |
| `app-state` | with `--app-state-enabled` | `warning` when the app state folder is missing or not writable |
| `credentials` | always (`ok` while no key and mark files are configured) | `warning` when the storage of [people's forge tokens](#forge-tokens-that-people-give) is off, with the reason |
| `hive-sync` | with `--hive-url` | `warning` when no team sync succeeded for 5 sync intervals, at least 5 minutes |
| `hive-bundles` | with `--hive-url` | `warning` when the cached permission bundles are past Hive's `max_age`, or none were fetched within 5 minutes of the start. The message shows their age |

`status` is `healthy` (`200`), `degraded` (`218`) when a check warns, or
`unhealthy` (`503`) when one fails. A stale poller or Hive sync only degrades
Combine, so an outage of GitHub or Hive does not make it look down. Messages
never name repositories, hosts or error details.

The stats server serves Prometheus metrics at `/metrics` on
`stats.listen_addr` (`COMBINE_STATS_LISTEN_ADDR`). It listens on
`localhost:23233` by default, so Prometheus outside the host or container
cannot scrape it until you set a reachable address, such as `0.0.0.0:23233`
on an internal network. The liveness metrics are:

| Metric | Meaning |
|--------|---------|
| `combine_build_info{version,commit,goversion}` | Always `1`; the running build |
| `combine_database_up` | `1` if the database answered a ping at scrape time |
| `combine_upstream_poll_last_success_timestamp_seconds{repo}` | Last upstream event poll of a repository in which every source succeeded |
| `combine_upstream_poll_errors_total{reason}` | Failed source polls by `rate_limited`, `forbidden`, `not_found`, `unauthorized`, `error` or `panic` |
| `combine_upstream_event_polls_total{source,status}` | Every source poll by outcome |
| `combine_hive_sync_last_success_timestamp_seconds` | Last successful Hive team sync |
| `combine_hive_bundles_last_success_timestamp_seconds` | Last successful fetch of Hive's permission bundles; `time()` minus this is the age of the cached copy |
| `combine_web_bundle_storage_used_bytes` | Web bundles stored, plus the space that uploads in progress reserve |
| `combine_web_bundle_storage_budget_bytes` | Space that web bundles may use (`web_bundle_budget`) |
| `combine_app_state_storage_used_bytes` | With `--app-state-enabled`: app state of all users, each snapshot in full, plus the space that writes in progress reserve |
| `combine_app_state_storage_budget_bytes` | With `--app-state-enabled`: space that app state may use (`web_app_state_budget`) |
| `combine_access_operations_total{transport,operation,result}` | Git and LFS operations (see [Access log](#access-log)) |
| `combine_access_refused_objects_total{reason}` | Refused LFS object IDs by `invalid` (not a SHA-256 hash), `not_found`, `mismatch` (wrong size or content) or `forbidden` (an upload in a session opened for download) |

[`docs/prometheus/combine.rules.yml`](docs/prometheus/combine.rules.yml) has an
alert rules for web bundle storage and app state that are at least 80% full.

## Access log

Combine logs one `repository access` line for each Git and LFS operation over
SSH and HTTP, refused ones included:

```json
{"time":"2026-12-23 18:00:00","level":"info","prefix":"access","msg":"repository access","user":"ada","repo":"app","operation":"lfs-batch-download","result":"ok","transport":"http","client":"192.0.2.7:51234","objects":2,"refused":1,"refused_ids":["../../x"]}
```

**The log lives only as long as the container.** Combine writes it to standard
error (or to the file in `log.path`) and keeps no copy, and a deploy that replaces the
container deletes its logs. To be able to answer later who read a repository,
ship the container logs to a log store and set how long it keeps them. Set
`COMBINE_LOG_FORMAT=json` so that it can read the fields.

| Field | Meaning |
|-------|---------|
| `time` | When the operation ended, in the format `COMBINE_LOG_TIME_FORMAT` |
| `user` | Username; empty for callers without an account or with bad credentials |
| `key` | SSH only: fingerprint of a key that belongs to no user |
| `repo` | Repository that was asked for, whether it exists or not |
| `operation` | See below |
| `result` | `ok`, `refused` (no access, not found, bad request, or every object refused) or `error` (it broke, or the client left) |
| `transport` | `ssh` or `http` |
| `client` | Address of the connection. Behind a proxy this is the proxy's address |
| `objects`, `refused` | LFS objects asked for, and how many of them were refused |
| `refused_ids` | The first 20 refused object IDs, each cut off after 200 characters |

| Operation | Meaning |
|-----------|---------|
| `fetch`, `push`, `archive` | Git transfers |
| `fetch-refs`, `push-refs` | HTTP only: the request for the branches that comes before a transfer |
| `read-file` | HTTP only: a file read with the old "dumb" protocol |
| `lfs-batch-download`, `lfs-batch-upload` | HTTP requests for the links of objects; `lfs-batch` if refused before it was read |
| `lfs-download`, `lfs-upload`, `lfs-verify` | HTTP requests for one object |
| `lfs-lock`, `lfs-unlock`, `lfs-list-locks` | HTTP requests for locks |
| `lfs-authenticate-download`, `lfs-authenticate-upload` | SSH requests for a token for LFS over HTTP |
| `lfs-transfer-download`, `lfs-transfer-upload` | LFS sessions over SSH, one line for the whole session; `upload` if it uploaded anything |

- Over HTTP each request is an operation, so one `git clone` leaves several
  lines. Git first asks without credentials, so a `refused` line without a user
  often comes just before an `ok` line.
- `ok` for a `push` means that Git ran. A hook may still have declined a branch.
- Tokens, headers and content are never in these lines. Reads through the REST
  API and the web UI are not recorded here.

## Development

Combine uses [mise](https://mise.jdx.dev/) to manage the Go, golangci-lint,
Node and pnpm toolchain. With mise installed:

```bash
mise install              # install pinned toolchain
mise run lint             # gofmt + go vet + golangci-lint
mise run test             # unit tests with -race and coverage
mise run build:dev        # build the web UI and ./build/combine (-tags ui)
mise run e2e              # run e2e tests against SQLite (test binary built internally)
mise run ci               # lint + Go and web unit tests + e2e (full default-backend run)
```

### Web UI

The web UI in `web/` is a SolidJS 2 module-federation remote that Scope
mounts at `/combine`; Combine serves it unauthenticated at `/ui/*` and
reports it on `GET /ui/health` (see `docs/2026-12-17-web-ui.md`).

```bash
mise run dev:web          # Vite dev server; proxies /api to COMBINE_URL
mise run test:web         # type-check + Vitest unit tests
mise run build:web        # build web/dist (embedded by go build -tags ui)
mise run e2e:web          # Playwright E2E against a mocked API (needs a browser:
                          #   cd web && pnpm exec playwright install chromium)
```

A plain `go build` (no `ui` tag) builds a headless server: `/ui/health`
answers `503` with `status: "unavailable"`.

### E2E against Postgres

The e2e harness selects its backend via env vars. Default (unset)
is SQLite; setting both runs against Postgres:

```bash
COMBINE_DB_DRIVER=postgres \
  COMBINE_DB_DATA_SOURCE="postgres://combine:combine@localhost:5432/combine_test?sslmode=disable" \
  mise run e2e
```

The harness creates a database next to that one for each daemon it
starts and drops it afterwards, so tests can run in parallel. The
role needs the `CREATEDB` privilege.

### Unit tests against Postgres

Store, migration and many service tests also run against Postgres when
`COMBINE_TEST_POSTGRES_DSN` names a database, and skip Postgres when it is
unset. To run all of them:

```bash
COMBINE_TEST_POSTGRES_DSN="postgres://combine:combine@localhost:5432/combine_test?sslmode=disable" \
  mise run test:postgres
```

The task finds every package that uses the variable, leaves out the `sqlite`
subtests (`mise run test` runs those) and gives each one a
new, empty database on that server, which it drops afterwards. The role needs
the `CREATEDB` privilege, and `psql` must be installed. The task fails if a
test skips itself because the variable is missing.

If you run `go test` with the variable yourself, use a disposable database
and `-p 1`: the tests change and delete what is in it.

On every pull request CI runs `mise run test:postgres` in its `unit-postgres`
job and the e2e suite in `e2e-postgres`, both on Postgres 17. The `ci` job runs
the unit tests and the e2e suite on SQLite.

### Build image

`ghcr.io/work-fort/combine-build` is a public linux/amd64 image for running
Combine's checks as jobs, away from your own machine. It holds the tools from
`mise.toml`, git-lfs, PostgreSQL, Chromium for Playwright, and warm Go module
and pnpm caches, but no Combine code and no secrets. Name it in the job's build
profile. In a checkout, a job then runs:

```bash
combine-test-pg go test -p 1 ./internal/app/settings/...   # Go tests, with PostgreSQL
mise run e2e:web                                           # Playwright tests of the web UI
```

`combine-test-pg` starts a throwaway PostgreSQL server, sets
`COMBINE_TEST_POSTGRES_DSN` for the command and removes the server afterwards.
Without it the PostgreSQL store tests skip. `-p 1` matters when you test
several packages, because they share that one database. To keep a server for
several commands in the same shell, run `eval "$(combine-test-pg)"`.

`.github/workflows/build-image.yaml` builds the image from `Dockerfile.build`
when the tools or dependencies change on `master`, and every Monday. It is
tagged `latest` and with the full commit SHA. If your branch changes the
Playwright version, first run
`cd web && pnpm install --frozen-lockfile && pnpm exec playwright install chromium`
in the job.

### git-lfs

`TestLFSPushPull` requires `git-lfs` on the developer's PATH.
On Arch: `pacman -S git-lfs`.

## License

[Apache-2.0](LICENSE.md). Combine is forked from
[Soft Serve](https://github.com/charmbracelet/soft-serve) (originally
MIT-licensed); upstream copyright and license notices are preserved in
[NOTICE](NOTICE).
