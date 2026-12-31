#!/usr/bin/env bash
set -euo pipefail

[[ ${1:-} =~ ^sha256:[0-9a-f]{64}$ ]] || exit 2
image="ghcr.io/$(printf '%s' "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')@$1"
identity="https://github.com/${GITHUB_REPOSITORY}/.github/workflows/release.yml@refs/heads/main"

# Allow for registry propagation without signing or pushing again.
for delay in 0 5 15 30; do
    if (( delay )); then sleep "$delay"; fi
    if cosign verify "$image" --certificate-identity "$identity" \
        --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null 2>&1; then
        exit 0
    fi
done
echo 'GHCR signature verification failed. Check the signature index, identity and issuer before deployment.' >&2
exit 1
