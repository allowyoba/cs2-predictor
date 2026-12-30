# Repository and package identity

The canonical repository is [allowyoba/cybersport-predictor](https://github.com/allowyoba/cybersport-predictor).
The Go module, local binary and container entrypoint use cybersport-predictor.
New releases derive ghcr.io/allowyoba/cybersport-predictor and the signing
workflow identity from the same GitHub repository. The release tooling is
private. Build CI and role fixtures use separate local image names.

## Stable runtime names

Keep the existing cs2predictor Compose project, service user, host directory,
database and credentials, backup units and timers, firewall paths, alert job
labels, advisory lock keys and calendar UID suffix. These names bind live
state, mutual exclusion, subscriptions and historical monitoring. Changing
the Compose project could launch a second bot and an empty volume. Do not
change Telegram usernames, webhook URL, poll IDs or CS2 discipline keys
during an artifact rename.

## Rollback boundary

Keep the previous signed digest from ghcr.io/allowyoba/cs2-predictor locally.
The first new release must record it as rollback_image. Retention considers
only these two related package names during transition, with the usual
container and tag protections. Old signed images retain the original workflow
identity. Do not verify an old tag against the new package or rewrite tags.
Use the saved previous deployment and local digest for a binary rollback.
Keep data, roles and Compose project unchanged. Check readiness, webhook,
pending votes and active timers before retrying.

If the repository name itself must be reverted, stop releases, confirm the
old name is available and rename the same repository back. Restore remotes,
verify the repository ID, access, environment secret names, branch head and
package permissions. Verify anonymous denial after private access is restored.
Do not create a replacement repository under the old path.
