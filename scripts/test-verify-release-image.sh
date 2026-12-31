#!/usr/bin/env bash
set -euo pipefail

export GITHUB_REPOSITORY=example/project
digest="sha256:$(printf '%064d' 1)"
run_case() (
    calls=0
    waits=""
    sleep() { waits+=" $1"; }
    cosign() {
        [[ "$*" == "verify ghcr.io/example/project@$digest --certificate-identity https://github.com/example/project/.github/workflows/release.yml@refs/heads/main --certificate-oidc-issuer https://token.actions.githubusercontent.com" ]] || exit 3
        calls=$((calls+1))
        (( calls >= threshold ))
    }
    threshold=$1
    expected=$3 count=$4 delays=$5
    # Called by the EXIT trap.
    # shellcheck disable=SC2329
    assert_result() {
        result=$?
        [[ $result == "$expected" && $calls == "$count" && $waits == "$delays" ]] || exit 4
        exit 0
    }
    trap "assert_result;" EXIT
    source scripts/verify-release-image.sh "$2"
)
run_case 1 "$digest" 0 1 ""
run_case 3 "$digest" 0 3 " 5 15"
run_case 5 "$digest" 1 4 " 5 15 30" 2>/dev/null
run_case 1 latest 2 0 ""
