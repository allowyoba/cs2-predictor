# Ansible deployment

The repository owns **application deployment**, plus the one-time migration of a host's SSH/sudo access to the model
that deployment needs. Everything else about the VM — Docker Engine, the Compose plugin, the
`cs2predictor` service account and directory — is provisioned outside this repository, before either
`bootstrap.yml` or
`site.yml` ever runs. The one exception is the ingress firewall and the boot ordering around Docker, which
`firewall.yml` now owns: see "Host firewall" below for why it was brought in.

By the time the ongoing deploy flow (`site.yml`, driven by GitHub Actions)
runs, the target must already have:

- SSH access for `cs2deploy` using the private key stored as `DEPLOY_KEY`, with ordinary SSH exec/SFTP (no forced
  command) and passwordless `sudo` — see "Host access migration" below if it does not yet;
- Python 3 available as `/usr/bin/python3`;
- Docker Engine and the Docker Compose plugin;
- the service account `cs2predictor`;
- the application directory, normally `/opt/cs2predictor`;
- a deploy can create `<APP_PATH>/.env`; webhook/notification jobs require a previous deploy to have created it;
- inbound TCP 80/443 for Caddy and the configured SSH port (normally 22).

Git, Ansible and repository credentials are not required on the target VM.

## Entry points and roles

Every playbook is a thin list of roles — none carries its own inline `tasks:`
beyond a single `include_role` where composing two roles needs precise ordering (`prepare_deploy`, see below). All the
actual logic lives in roles.

| Entry point          | Responsibility                                                                                                                |
|----------------------|-------------------------------------------------------------------------------------------------------------------------------|
| `site.yml`           | Full GitHub Actions deployment: prepare controller state, build dynamic inventory, deploy release, remove temporary SSH files |
| `bootstrap.yml`      | One-time migration: apply `host_access`, then `validate_host`                                                                 |
| `deploy.yml`         | Install an already-resolved release against an existing inventory                                                             |
| `webhook.yml`        | Manual, optional: re-register the Telegram webhook using secrets read from the server's own `.env`                            |
| `notify_failure.yml` | Triggered only by `deploy.yml`'s own failure: DM the bot's administrators, using secrets read from the server's own `.env`    |
| `scheduled_backup.yml` | Manual: install the VM-local backup timer and encrypted S3 credentials as admin |
| `firewall.yml`       | Manual, re-runnable: install the host ingress firewall, Docker's boot ordering, and clean off superseded rules/units          |

| Role                   | Responsibility                                                                                                                                                             |
|------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `database_backup` | Pre-deploy database dump, storage upload and retention |
| `scheduled_backup` | Root-owned systemd timer, service and encrypted credentials for daily backups |
| `host_firewall`        | Own the host's ingress rules (`CS2P-HOST`/`CS2P-DOCKER`), Docker's boot ordering and restart limits, and the removal of superseded firewall artifacts — see "Host firewall" |
| `prepare_connection`   | Validate SSH/APP_PATH inputs, write the private key and known_hosts, add the target to the in-memory inventory — shared by every playbook that needs to reach `production` |
| `prepare_deploy`       | Validate release inputs, resolve the GHCR tag to an immutable digest, **then** include `prepare_connection` and attach the release metadata to that host                   |
| `host_access`          | Migrate a host's SSH/sudo policy for `cs2deploy` to ordinary exec/SFTP plus passwordless sudo as the application account, reusing its existing keypair                                           |
| `validate_host`        | Read-only: confirm Python, Docker, Compose and the application account/directory are all present                                                                           |
| `configuration_backup` | Archive and verify existing application configuration before changes                                                                                                       |
| `application_deploy`   | Lock the target, back up configuration, pull the image, install Compose/Caddy configuration and wait for health checks                                                     |
| `register_webhook`     | Read the server's `.env` and call Telegram's `setWebhook`                                                                                                                  |
| `notify_admins`        | Read the server's `.env` and DM every configured administrator                                                                                                             |

`prepare_deploy` composes `prepare_connection` with an explicit
`include_role` (`public: true`) rather than a `meta` dependency, and deliberately late in its own task list: a `meta`
dependency runs to completion *before* the depending role's own tasks, which would write the SSH key before
`prepare_deploy` had validated its own release inputs (tag, repository, registry credentials) or resolved the digest —
both must fail without anything having touched disk first, and both are tested (see
`tests/test_prepare.py`).

`site.yml` is the normal CI entry point. `deploy.yml` is useful for local administrative runs where inventory and
release variables are supplied directly. `webhook.yml`, `bootstrap.yml` and `notify_failure.yml` are never run as part
of `site.yml` or the ordinary deploy workflow — the first two by hand, the third automatically but only on failure.

## Webhook registration

Re-run `webhook.yml` when the token, domain, webhook secret **or allowed update set**
changes. Normal deploy does not call Telegram's `setWebhook`.
The current list is:

```json
["message", "callback_query", "widget_query", "shared_widget_query", "poll", "poll_answer", "my_chat_member", "pre_checkout_query"]
```

`pre_checkout_query` is needed for Stars checkout; `message` includes successful-payment
receipts; `my_chat_member` handles bot joins/removals and chat activity state.
Registration keeps pending updates. Check `getWebhookInfo` after the run.
See [Telegram Stars flow](../docs/miniapp/README.md#добровольная-поддержка).

## Host access migration

A host provisioned with an older, more restrictive setup — a `cs2deploy` SSH key locked to a single fixed command via
`ForceCommand`, with no general
`sudo` — cannot run this repository's deploy flow at all: Ansible needs an ordinary SSH exec/SFTP channel and
`become: true`. `ansible/bootstrap.yml`
migrates such a host once, using the `host_access` role.

Run it by hand, connecting as the pre-existing `admin` account (which already has unrestricted root `sudo`), against a
private inventory that is **never committed**:

```sh
python3 -m venv .venv-ansible
.venv-ansible/bin/pip install -r ansible/requirements.txt
.venv-ansible/bin/ansible-playbook -i /path/to/admin-inventory.yml ansible/bootstrap.yml
```

`host_access` reuses the SSH keypair already installed for `cs2deploy` rather than rotating it — provided
`authorized_keys` holds exactly one key — so
`DEPLOY_KEY` in GitHub Actions does not need to change after migration. It is idempotent: running it again on an
already-migrated host changes nothing. This is a one-time operation per host, not part of the ongoing GitHub Actions
deploy flow, which always targets the already-migrated `cs2deploy` account.

## Least-privilege deploy

`host_access` grants `cs2deploy` sudo scoped to the application account, not root:

```sudoers
cs2deploy ALL=(cs2predictor) NOPASSWD: ALL
```

`site.yml`/`deploy.yml`/`webhook.yml`/`notify_failure.yml` all set
`become_user: "{{ app_user }}"` on their `production` play to match — the ongoing deploy flow never asks for real root,
because nothing in it needs root. `application_deploy`'s own backup (`configuration_backup` with
`backup_owner`/`backup_group` set to `app_user`) only ever touches files
`cs2predictor` already owns; everything else is `docker`/`docker compose`, which `cs2predictor`'s membership in the
`docker` group already covers.

This is real defense in depth, not a complete one: Docker group membership is its own well-known path to root
(`docker run -v /:/host … chroot /host`), so a compromised `DEPLOY_KEY` still ultimately reaches root through `docker`,
just not directly through `sudo`. What scoping sudo this way does buy — cheaply, with no new infrastructure — is a
meaningfully different audit trail (`sudo -u cs2predictor` instead of `sudo -u root` in the log), and a bug or a bad
value in a playbook can no longer touch anything outside
`cs2predictor`'s own scope by simple oversight. `host_access` (SSH/sudoers/ account management) and `admin`'s own access
remain root-only, deliberately — that migration genuinely needs it.

Ansible's `become` to a **non-root** user additionally requires the `acl`
package on the target (it uses POSIX ACLs to hand the become_user read access to temp files the connecting user creates,
without making them world readable) — see `ansible/tests/Dockerfile` for the exact requirement this mirrors. Without
`acl` installed, every play here fails immediately with a
"Failed to set permissions on the temporary files..." error.

### Auditing sudo and Docker usage

Not something this repository can configure — it's server-side, outside Ansible's scope here — but worth setting up
given `cs2deploy` and `admin` both ultimately reach root (see above): install `auditd` and watch `execve` calls made
through `sudo`, so a compromised key leaves a full command history instead of just an SSH login line:

```
-a always,exit -F arch=b64 -S execve -F euid=0 -F auid!=-1 -k root_exec
```

(`auid!=-1` excludes processes with no login session, mainly the kernel's own; everything else that ends up running as
root — via `sudo -u
cs2predictor`'s own subsequent `docker` calls included, once they reach root through the Docker socket — gets logged
with the original login's audit ID attached.) `ausearch -k root_exec` then answers "what did this key actually do" after
the fact, which SSH/sudo logs alone do not.

## GitHub production environment

Both `.github/workflows/deploy.yml` and `.github/workflows/webhook.yml` read these settings from the GitHub `production`
environment; `webhook.yml` uses only the connection-related ones (including `APP_USER` for its become target):

| GitHub setting          | Kind     | Use                                                               |
|-------------------------|----------|-------------------------------------------------------------------|
| `DEPLOY_HOST`           | Variable | **Required.** VM hostname or IP address                           |
| `DEPLOY_KEY`            | Secret   | **Required.** Private SSH key for `cs2deploy`                     |
| `KNOWN_HOSTS`           | Secret   | **Required.** Trusted host keys for the configured port; non-default ports use `[host]:port` |
| `DEPLOY_PORT`           | Variable | Optional override; default `22`                                  |
| `DEPLOY_USER`           | Variable | Optional override; default `cs2deploy`                            |
| `APP_USER`              | Variable | Optional override; default `cs2predictor`                         |
| `APP_PATH`              | Variable | Optional override; default `/opt/cs2predictor`                    |
| `PREFLIGHT_DEPLOY_KEY`  | Secret   | Optional. See "Preflight credential" below                        |
| `PREFLIGHT_KNOWN_HOSTS` | Secret   | Optional. See "Preflight credential" below                        |
| `PREFLIGHT_DEPLOY_USER` | Variable | Optional. See "Preflight credential" below                        |
| `POSTGRES_PASSWORD`     | Secret   | **Required.** Written into the server `.env` — see "Server environment file" below                                |
| `TELEGRAM_BOT_TOKEN`    | Secret   | **Required.** Written into the server `.env`                                                                      |
| `TELEGRAM_WEBHOOK_SECRET`| Secret  | **Required.** Written into the server `.env`                                                                      |
| `PANDASCORE_TOKEN`      | Secret   | **Required.** Written into the server `.env`                                                                      |
| `CADDY_DOMAIN`          | Variable | **Required.** Written into the server `.env`; not sensitive on its own, so it's a variable, not a secret. Must have an **A record**: Telegram delivers webhooks over IPv4 only, so `register_webhook` refuses a name that resolves to IPv6 alone (an IPv6 `nip.io` name, for example). A dual-stack name is fine. |
| `DEPLOY_NOTIFY_CHAT_IDS` | Variable | Optional comma-separated root-operator IDs, written to `.env`; also read directly by failure notification. Runtime switches do not mute deployment failures. |
| `MINIAPP_URL` | Variable | Optional; defaults to `https://<CADDY_DOMAIN>/app/`, embedded assets served by the bot |
| `EVENT_EVE_LEAD` | Variable | Optional; application default `24h` |
| `DATABASE_POOL_SIZE` | Variable | Optional; application default `25` |
| `HOST_ALERT_MEMORY`, `HOST_ALERT_DISK`, `HOST_ALERT_LOAD_PER_CPU` | Variable | Optional; application defaults `0.90`, `0.85`, `4` |
| `VALVE_VRS_ENABLED`, `VALVE_VRS_SYNC_INTERVAL` | Variable | Optional. Written into the server `.env`; unset leaves the enrichment provider on its own default (see `.env.example`) |
| `HLTV_ENABLED`, `APIFY_RANKING_CHECK_INTERVAL`, `APIFY_MAX_TEAMS` | Variable | Optional. Written into the server `.env`; unset leaves the provider disabled |
| `APIFY_TOKEN`           | Secret   | Optional. Written into the server `.env`; required only once `HLTV_ENABLED=true` |
| `DB_BACKUP_ENABLED`, `DB_BACKUP_RETENTION_COUNT`, `DB_BACKUP_STORAGE`, `DB_BACKUP_S3_ENABLED` | Variable | Optional. Read directly by Ansible, not written to `.env`; unset defaults to enabled, keep 10, local filesystem. S3 requires explicit `DB_BACKUP_S3_ENABLED=true` |
| `DB_BACKUP_S3_ENDPOINT`, `DB_BACKUP_S3_REGION`, `DB_BACKUP_S3_BUCKET`, `DB_BACKUP_S3_PREFIX` | Variable | Optional, only used when `DB_BACKUP_STORAGE=s3`; endpoint/region default to Yandex Cloud Object Storage |
| `DB_BACKUP_S3_ACCESS_KEY_ID`, `DB_BACKUP_S3_SECRET_ACCESS_KEY` | Secret   | Required only once `DB_BACKUP_STORAGE=s3` |

These five are the one exception to "no application secret transits GitHub Actions": deploy needs to *guarantee*
`.env` exists on the target with correct content, ownership and mode, not depend on someone having created it by hand
first, so GitHub is their single source of truth. Each lives as its own GitHub secret/variable rather than one blob —
easier to rotate and audit individually. `webhook.yml` and `notify_failure.yml` don't read any of them — they read
whatever `.env` a previous `deploy.yml` run already assembled and wrote to the VM.

### Preflight credential

`preflight.yml` runs from the default branch after successful pull request CI (`workflow_run`). It publishes
`Deployment preflight` on the exact `workflow_run.head_sha`. Push builds, cancelled checks and failed CI skip the
probe. The workflow never checks out code or reads artifacts from the pull request. Manual dispatch from `main`
checks reachability without posting a commit status. Set production environment protection separately.
A dedicated SSH credential limits the access held by this automatic job.

Set `PREFLIGHT_DEPLOY_KEY`/`PREFLIGHT_KNOWN_HOSTS`/`PREFLIGHT_DEPLOY_USER` to give preflight a separate key for a
dedicated account; `preflight.yml` falls back to `DEPLOY_KEY`/`KNOWN_HOSTS`/`DEPLOY_USER` when they're unset, so
adopting this is optional and backward compatible. The dedicated account still needs `sudo -n -u cs2predictor` scoped
the same way as `cs2deploy` (see
"Least-privilege deploy") to run the same `docker`/`python3` checks — a separate key on its own only helps if it's
actually a separate account, not
`cs2deploy` reused under another name.

### Environment protection

`scripts/configure-repository.sh OWNER/REPO [REVIEWER...]` also configures the `production` environment:
`prevent_self_review` and, if you pass any usernames, `reviewers` — without at least one, `environment: production`
only supplies secrets, it isn't a gate on anything, since GitHub does not require a reviewer by default. It also
restricts deployments from this environment to protected branches, matching the branch protection the same script
applies above.

`deploy.yml` additionally supplies these deployment-scoped values:

- `TAG` — release tag in `vMAJOR.MINOR.PATCH` form;
- `REPOSITORY` — `owner/repository`, used to locate the GHCR package;
- `REGISTRY_USER` / `REGISTRY_TOKEN` — credentials that can pull the package;
- `RUNNER_TEMP` — temporary directory for controller-only SSH files.

`prepare_deploy` validates these values before writing the private key or known hosts file. It resolves
`ghcr.io/<repository>:<tag>` to a digest and adds the VM to an in-memory `production` inventory. The controller makes at most three manifest reads, five seconds apart,
for temporary network, gateway and blob availability errors. Access denials stop immediately.
It validates the digest before invoking cosign once. Failure stops before SSH setup and
the temporary registry credentials are removed on every exit. The target therefore
receives an image reference of the form `ghcr.io/owner/repo@sha256:...`, never a mutable tag.
`webhook.yml` does the same SSH-transport preparation on its own — it needs no release information, so it skips
`prepare_deploy` entirely.

## Server environment file

`<APP_PATH>/.env` is assembled and written by `application_deploy` on every `deploy.yml` run, from the five
individual GitHub `production` environment entries listed above (`POSTGRES_PASSWORD`, `TELEGRAM_BOT_TOKEN`,
`TELEGRAM_WEBHOOK_SECRET`, `PANDASCORE_TOKEN`, `CADDY_DOMAIN`) — nothing to create by hand, and no deploy can ever run
against a VM where any of them is unset. It's written *after* `configuration_backup` runs, so the previous contents
are always recoverable, and a failed health check rolls it back alongside the previous image (see
`application_deploy`'s rescue block) — a bad value doesn't strand the VM on a release it can't run.

Every optional enrichment variable in the table above (`VALVE_VRS_*`, `HLTV_*`, `APIFY_TOKEN`)
is written the same way, defaulting to an empty string when the GitHub `production` environment doesn't define it —
never omitted, so a deploy never fails just because one of these was never configured. An empty value reaches the bot
container as an empty string (see `compose.prod.yml`), and `internal/app/config.go` treats that exactly like the
variable being unset at all: each provider falls back to its own default (`VALVE_VRS_ENABLED` defaults on, the rest
default off).

The resulting file looks like:

```dotenv
POSTGRES_PASSWORD=...
TELEGRAM_BOT_TOKEN=...
TELEGRAM_WEBHOOK_SECRET=...
PANDASCORE_TOKEN=...
CADDY_DOMAIN=bot.example.com
DEPLOY_NOTIFY_CHAT_IDS=
VALVE_VRS_ENABLED=
VALVE_VRS_SYNC_INTERVAL=
HLTV_ENABLED=
APIFY_TOKEN=
APIFY_RANKING_CHECK_INTERVAL=
APIFY_MAX_TEAMS=
EVENT_EVE_LEAD=
DATABASE_POOL_SIZE=
MINIAPP_URL=https://bot.example.com/app/
HOST_ALERT_MEMORY=
HOST_ALERT_DISK=
HOST_ALERT_LOAD_PER_CPU=
```

Ansible always writes it with owner `APP_USER` and mode `0600`, regardless of what these values contain. `APP_IMAGE`
must not be stored there; Ansible supplies it only to the Compose invocation.

`register_webhook` and `notify_admins` read the file already on the VM with `ansible.builtin.slurp`
and parse it as plain `KEY=VALUE` lines — they never `source` it as a shell script, so a value can't execute anything
even if it were somehow malformed or tampered with.

`DEPLOY_NOTIFY_CHAT_IDS` is written to `.env` for runtime operator authorization and
alerts. The failure-notification role separately reads the same variable from its
controller environment; it reads only the bot token from the server file. An empty
recipient list skips reading `.env`, so notification is a no-op before a first install
when nobody is configured. Spaces after commas are trimmed.

Runtime membership alerts default to on and can be muted per operator through
**System → Alerts → Chat joins and removals**. Other runtime categories are opt-in.
Ansible's direct failure notification does not query these database preferences.

## Database backups

`application_deploy` runs the `database_backup` role immediately after `configuration_backup` and before the new
`.env` is written — a `pg_dump -Fc` of the *previous* release's still-running Postgres container, taken before
anything about the deploy changes. A failed backup fails the deploy the same way a failed configuration backup does
(same outer `rescue`/`always`, so the deployment lock is always released); nothing is pulled, installed, or health-checked
until it succeeds. The one exception is a genuine first install — there's no previous database to back up yet, so the
role skips itself when no `deployment.json` from an earlier deploy exists.

Every setting defaults safely with nothing configured: backups are enabled, the newest 10 are kept, and they're stored
under `<APP_PATH>/backups/database` on the VM's own filesystem (`ansible/roles/database_backup/defaults/main.yml`).
Set `DB_BACKUP_S3_ENABLED=true` to upload to an S3-compatible bucket instead — `DB_BACKUP_STORAGE` is retained for compatibility but no longer enables S3 by itself. `DB_BACKUP_S3_ENDPOINT`/`DB_BACKUP_S3_REGION`
default to Yandex Cloud Object Storage (`https://storage.yandexcloud.net`, `ru-central1`), this project's default
provider, but any S3-compatible endpoint works by overriding them. Retention is a straight count cap
(`DB_BACKUP_RETENTION_COUNT`, default 10) rather than an age window, applied identically on both storages: after each
backup, everything but the newest N is deleted — the newest N filesystem files by mtime, or the newest N objects
under the S3 prefix (`aws s3api list-objects-v2` + `s3 rm`, run through the AWS CLI's official Docker image since the
deploy host has no `aws` binary or sudo access to install one). `DB_BACKUP_S3_ACCESS_KEY_ID`/`DB_BACKUP_S3_SECRET_ACCESS_KEY`
are required once S3 storage is selected — the deploy fails fast with a clear message if either is missing. Backups
also run independently of any deploy, once a day — see "Scheduled backups" below.

## Scheduled backups

The mandatory pre-deploy backup only protects against a *deploy* — days without one would otherwise leave the
accumulating votes and predictions unbacked. That gap is closed by a `systemd` timer running directly **on the VM**
(`cs2predictor-backup.timer`, firing `cs2predictor-backup.service` once a day), not by a scheduled GitHub Actions
workflow: a cron job on the VM keeps backing up the database even when GitHub Actions itself can't run (billing
issues, an outage, secrets misconfiguration) — exactly the failure mode that motivated moving it here.

`ansible/roles/scheduled_backup` installs the timer, the service unit, and the backup script
(`ansible/roles/scheduled_backup/templates/backup.sh.j2`) that the service runs. The script streams a custom-format dump
through gzip at level 1 and atomically replaces one private local copy at
`<APP_PATH>/backups/scheduled/latest.dump.gz` only after both commands succeed.
Allow space for the previous copy and the incoming dump. Pre-deploy copies use a separate directory.

The scheduled job uses the existing S3 retention listing to verify the exact object key and byte size,
including after a lost upload acknowledgement. A failed listing, missing object or size mismatch
fails the service and skips pruning. Only timestamped database dumps count toward scheduled retention.
The local copy remains available on upload failure. A size check does not verify restorability.
Test restores in an isolated database. Reapply `scheduled_backup.yml` to update the installed script.

The script reads credentials from systemd. The key is encrypted at rest
(`systemd-creds encrypt`, bound to this host) and decrypted only into the service's own private, in-memory
`$CREDENTIALS_DIRECTORY` for the duration of each run — never written to disk in plaintext.

This role installs root-owned systemd units, which the deploy SSH user deliberately cannot do (see "Least-privilege
deploy" below) — it is **not** part of `deploy.yml`. Like `bootstrap.yml`, it's run by hand, connecting as the
pre-existing `admin` account:

```bash
cd ansible
ansible-playbook -i <private-inventory> scheduled_backup.yml
```

### Rotating the S3 credential

The encrypted credential files (`/etc/cs2predictor/{aws_access_key_id,aws_secret_access_key}.cred`) are created once
and then left alone by ordinary re-runs. To set them for the first time, or rotate them later, pass the plaintext
values as extra vars on a one-off run (never commit them):

```bash
ansible-playbook -i <private-inventory> scheduled_backup.yml \
  --extra-vars "scheduled_backup_s3_access_key_id=... scheduled_backup_s3_secret_access_key=..."
```

Nothing else needs to change — the script and units are re-templated idempotently on every run regardless.

## Host firewall

Two outages came out of this part of the host being unmanaged, so `firewall.yml` (role: `host_firewall`) owns it now.
Run it by hand as the pre-existing `admin` account, the same way `bootstrap.yml` and `scheduled_backup.yml` are —
it installs root-owned units, while the deploy user only ever reaches the app user:

```bash
ansible-playbook -i inventory.yml firewall.yml
```

The rules live in two chains, because a published container port never reaches `INPUT` — Docker DNATs it straight
into `FORWARD`:

| Chain         | Where         | Guards                                                     |
|---------------|---------------|------------------------------------------------------------|
| `CS2P-HOST`   | `INPUT`       | the host's own services: SSH, ICMP, DHCP, then drop the rest |
| `CS2P-DOCKER` | `DOCKER-USER` | everything published by a container (80/443)                 |

Both are applied by one script, `/usr/local/sbin/cs2predictor-firewall`, run twice: once by
`cs2predictor-firewall.service` at boot, and again as `docker.service`'s `ExecStartPost`, because Docker recreates
`DOCKER-USER` itself on every start and drops whatever was in it.

What the role exists to prevent, both of which actually happened:

- **The daemon taken down by its own `ExecStartPost`.** The script used to `exit 1` when `ip route show default`
  came back empty, which at boot it does until DHCP finishes. A non-zero `ExecStartPost` fails the whole unit, and
  after Docker's packaged limit of three failures in sixty seconds systemd gives up — the VM then has no container
  runtime at all until somebody notices. The script now waits for the route (a genuinely absent one still fails,
  since unguarded published ports are worse), and the `40-cs2predictor-restart.conf` drop-in widens the limit.
- **Superseded rules silently winning.** An earlier drop-in and an earlier `INPUT` chain both outlived their
  replacements. The old chain was inserted at position 1 and ended in `DROP`, so the current chain was never
  reached at all. The role removes both on every run; that is also why re-running it is the way to clean a host.

`host_firewall_ssh_port` is deliberately empty by default: the port lives in `/etc/cs2predictor/ssh-port`, and this
role rewrites that file only when a port is passed explicitly (`-e host_firewall_ssh_port=666`). A default here
would be a lockout waiting for the first run that forgets to override it.

## Deployment flow

The normal GitHub Actions path is:

1. Check out automation from the default branch.
2. Check out or otherwise expose the selected release's `docker/compose.prod.yml`
   and `docker/Caddyfile` under `release_dir`.
3. Export the GitHub environment settings above.
4. Run `ansible-playbook ansible/site.yml`.
5. `prepare_deploy` validates inputs, resolves the GHCR digest, verifies the image's Sigstore signature, and creates the
   in-memory inventory with strict host-key checking — see "Image signing" below.
6. `deploy.yml` runs `application_deploy` with `become: true` on the VM.
7. The role acquires `/var/lock/cs2predictor-ansible`, creates configuration and database backups, writes `.env`, authenticates to GHCR using an
   isolated temporary Docker config, installs the selected Compose/Caddy files and runs `docker compose up` with
   `--wait`.
8. Controller SSH credentials created under `RUNNER_TEMP` are removed by the final play in `site.yml`.

The target never checks out the repository and never needs a GitHub SSH deploy key.

Registering the Telegram webhook is a separate, manual step (`.github/workflows/webhook.yml`, `ansible/webhook.yml`) —
see "Entry points and roles" above. Run it once after the release that first needs it; subsequent deploys do not register it again. Re-run it when the URL, secret, token or
allowed update types change, including the Stars checkout update added by this branch.

If `deploy.yml`'s "Prepare, back up and deploy with Ansible" step fails for any reason, a following `if: failure()` step
runs `ansible/notify_failure.yml`, which DMs every ID in the `DEPLOY_NOTIFY_CHAT_IDS` GitHub environment variable.
Nothing is sent on a successful deploy, and nothing is sent at all if that variable is unset — see "GitHub production
environment" above.

## Image signing

`release.yml` signs the image it just pushed, keyless: `cosign sign` exchanges the job's own GitHub Actions OIDC token
for a short-lived Sigstore/Fulcio certificate and signs with that — no signing key is generated, stored, or exists
anywhere as a secret that could leak. Release then reads the signature back from GHCR by digest
using the same identity and issuer as deployment. It retries verification after 5, 15 and 30 seconds.
If verification still fails, stop and inspect the signature index before retrying. This check never
rebuilds, retags or signs the image again.

`prepare_deploy` verifies that signature before ever telling the target to pull the image, checking both the signing
identity and the issuer:

```
--certificate-identity   https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/heads/main
--certificate-oidc-issuer https://token.actions.githubusercontent.com
```

An exact match, not a pattern: a signature from any other workflow, any other repository, or a manually pushed tag under
the same name is rejected. This closes the gap that digest-pinning alone leaves open — a digest proves the bytes haven't
changed since it was resolved, not that they came from this project's own release process rather than from anyone else
with push access to the same GHCR package. Verification needs `cosign` on the GitHub Actions runner executing
`deploy.yml` (installed via `sigstore/cosign-installer` in that workflow) and outbound access to Sigstore's public
transparency log — nothing is installed on the target VM for this.

### Release source verification

Deployment reads the verification script and its table from the default branch. The
workflow checks the selected tag before it changes the host and compares the running
service's `/version` with that tag after installation. New versions require the exact
checked-out commit. Image signing, digest pinning, backups and readiness checks apply
to every release.

`scripts/release-sources.tsv` lists only releases whose history is being rewritten.
Each tab-separated row contains a version tag, the replacement commit, and the SHA-256
digest of the ASCII tag and the original build commit, each followed by a newline.
For these versions the checkout can match either recorded revision. The running image
must always report the original build commit and the exact version. CI requires a
recorded source for the v1.60.0 migration baseline before it builds that image.

Before moving tags, verify the table against both repositories and rehearse the
upgrade and rollback with the published digests. If another release ships before
the move, regenerate the affected rows and verify both directions again. If a
checkout fails verification, stop and compare it with the original release record.

### Manual deployment

A direct `deploy.yml` run uses a normal inventory and explicit immutable release variables:

```sh
python3 -m venv .venv-ansible
.venv-ansible/bin/pip install -r ansible/requirements.txt

export REGISTRY_USER=github-user
# Export REGISTRY_TOKEN securely; it needs read access to the GHCR package.
.venv-ansible/bin/ansible-playbook \
  -i /path/to/inventory.yml \
  ansible/deploy.yml \
  -e @/path/to/release-vars.yml
```

Example `release-vars.yml`:

```yaml
release_tag: v1.0.1
release_dir: /absolute/path/to/checked-out-release
app_image: ghcr.io/allowyoba/cybersport-predictor@sha256:REPLACE_WITH_VERIFIED_DIGEST
```

`release_dir` is local to the Ansible controller and must contain
`docker/compose.prod.yml` and `docker/Caddyfile` from the requested release.

## Production Compose model

The production project name is fixed to `cs2predictor`. PostgreSQL and the bot are not published to the host; only Caddy
exposes ports 80 and 443. The database is therefore reachable only inside the Compose network. Caddy proxies only the
public application paths declared in `docker/Caddyfile`.

Compose is invoked with:

- project directory `<APP_PATH>/docker`;
- `--env-file <APP_PATH>/.env`;
- compose file `<APP_PATH>/docker/compose.prod.yml`;
- `APP_IMAGE` in the process environment.

This makes `./Caddyfile` resolve to the deployed configuration directory while keeping application secrets outside that
directory.

### Local bot image retention

While holding the deployment lock, Ansible records the previous distinct image as
`rollback_image` in `deployment.json`. Redeploying the same digest keeps that rollback
target. After deployment or a successful rollback, cleanup checks the healthy Compose
bot against the record and retains both local digests. It removes only unused,
untagged digests from the same GHCR repository. Images referenced by any container,
including stopped containers, are protected. Other services, data volumes, backup
archives and registry releases are outside this cleanup. Missing or inconsistent
release records prevent removal. A cleanup failure leaves a healthy deployment running.

## Backups and failures

Before replacing application configuration, deployment acquires the host lock and creates a unique directory under
`<APP_PATH>/backups` (`0700`, owned by `APP_USER` — kept inside `APP_PATH` rather than the role's own
`/var/backups/cs2predictor` default, which is root-owned and outside what `APP_USER`'s scoped sudo can manage; see
"Least-privilege deploy"). The backup contains existing `.env`, deployed Docker configuration, release
metadata and any legacy root-level Compose files that still exist. The archive is mode
`0600`, is verified with `tar`, and remains on the VM.

This is a **configuration backup only**. It does not contain PostgreSQL data, Docker volumes or Caddy certificates, and
it does not roll back database migrations.

If `docker compose up --wait` fails its health check, `application_deploy`
automatically re-pulls and brings back up whichever image `deployment.json`
named before this attempt started, then restores that file — so a bad release does not leave the site down while someone
notices. The deploy itself still fails (`deploy.yml`'s job goes red, and `notify_failure.yml` DMs the configured
admins), the message says exactly which of three things happened:
rolled back successfully, rollback also failed (the service may genuinely be down — investigate immediately), or there
was no previous release to roll back to (a first install). Only a genuinely broken host — Compose itself failing
regardless of which image it's given — reaches the second case.

Database migrations are never rolled back either way: they only ever move forward, by design (see the root README). A
release whose migrations are incompatible with the previous image can still leave the database in a state the old image
doesn't understand, even after a successful rollback of the containers themselves — check for that before relying on the
rollback alone.

An interrupted controller can leave `/var/lock/cs2predictor-ansible`. Remove it only after confirming no deployment or
Compose process is still active.

## Inventory example

`ansible/inventory.example.yml` documents a direct inventory. For the GitHub Actions `site.yml` path, `prepare_deploy`
creates this inventory dynamically, so no production host file needs to be committed.

## Validation

```sh
python3 -m venv .venv-ansible
.venv-ansible/bin/pip install -r ansible/requirements.txt

.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/site.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/bootstrap.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/deploy.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/webhook.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/notify_failure.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/scheduled_backup.yml --syntax-check
.venv-ansible/bin/ansible-playbook -i ansible/inventory.example.yml ansible/firewall.yml --syntax-check
shellcheck scripts/configure-repository.sh ansible/roles/host_firewall/files/cs2predictor-firewall

docker build -t cybersport-predictor-ansible-tests -f ansible/tests/Dockerfile ansible
docker run --rm \
  -v "$PWD/ansible:/src/ansible:ro" \
  -v "$PWD/docker:/src/docker:ro" \
  -v "$PWD/scripts:/src/scripts:ro" \
  cybersport-predictor-ansible-tests
```

The Ansible unit/integration-style tests cover controller input validation, dynamic inventory, configuration backup,
deployment locking, successful release installation and failure handling, webhook registration and admin notification —
`docker` and `curl` are stubbed for those. Migrating host access (`host_access`, via `bootstrap.yml`) is tested
separately, against a real `sshd` and real `sudo` inside the test container: it reproduces a host still on the old
`ForceCommand`-restricted access model, runs the migration, and then runs a full `site.yml` deploy over the resulting
SSH connection. Nothing in any of this connects to a production server.

### CPU availability during deployment

Before acquiring the deployment lock and immediately before Compose startup,
the application role samples aggregate Linux CPU counters for 15 one-second
intervals. A window fails when steal reaches 50% in two out of any
three consecutive intervals or five intervals across the window. This
allows an isolated spike while detecting brief lulls between bursts. Missing or
invalid counters also stop the release. The check measures hypervisor
contention and cannot guarantee uninterrupted service.

Only the initial check can wait for recovery from contention. Before the
lock or backup, it retries after 15, 30 and 60 seconds. Each retry requires
two consecutive passing windows. Invalid counters stop the deployment
immediately. The final check never retries.

If the second check fails, the role restores previously captured files,
leaves the running containers alone and fails the workflow. Verify the
restore result, especially on first install where newly created files may
remain. Check host contention with `vmstat 1 16` (ignore the first row),
readiness, active polls and the deployed version before retrying. Do not
restart a healthy instance to clear host contention.
