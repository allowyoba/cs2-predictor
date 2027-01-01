#!/usr/bin/env bash
set -euo pipefail
umask 077
MEDIA_PKI=$(mktemp -d)
export MEDIA_PKI
trap 'rm -rf "$MEDIA_PKI"' EXIT
(
  cd "$MEDIA_PKI"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
    -subj /CN=lab -keyout root.key -out root.pem 2>/dev/null
  for role in api delivery media probe; do
    mkdir "$role"
    cp root.pem "$role/ca.pem"
    openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes \
      -subj "/CN=$role" -keyout "$role/key.pem" -out request.csr 2>/dev/null
    printf 'subjectAltName=DNS:%s\n' "$role" > extensions
    openssl x509 -req -in request.csr -CA root.pem -CAkey root.key -CAcreateserial \
      -days 1 -extfile extensions -out "$role/cert.pem" 2>/dev/null
    # Disposable leaves inside the private temporary parent, readable by container UID.
    chmod 755 "$role"
    chmod 444 "$role"/*.pem
  done
)
ansible-playbook -i localhost, ansible/roles_lab.yml
