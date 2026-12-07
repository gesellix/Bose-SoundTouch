#!/usr/bin/env bash
# setup-diagnostic-key.sh — one-time key generation for the encrypted
# diagnostic export feature. Run this once as the project maintainer.
#
# Generates a post-quantum age key pair (ML-KEM-768 + X25519 hybrid) with
# the age-keygen from the filippo.io/age version pinned in go.mod, so no
# extra tool needs to be installed.
#
# Output:
#   keys/private/diagnostic-pq.txt          age identity            (gitignored, keep safe)
#   keys/public/diagnostic-pq.pub           age1pq1... recipient    (committed)
#   pkg/service/export/diagnostic-pq.pub    same recipient, embedded into the binary
#
# The previous SSH key (keys/private/diagnostic) is left alone:
# scripts/decrypt-diagnostic.go still uses it for reports that older
# releases encrypted to it.
#
# After running this script:
#   1. Commit keys/public/diagnostic-pq.pub and
#      pkg/service/export/diagnostic-pq.pub.
#   2. Keep keys/private/diagnostic-pq.txt somewhere safe (the .gitignore
#      protects it from accidental commits, but it is NOT backed up by git).

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
KEY_DIR="$REPO_ROOT/keys"
PRIVATE_DIR="$KEY_DIR/private"
PUBLIC_DIR="$KEY_DIR/public"

mkdir -p "$PRIVATE_DIR" "$PUBLIC_DIR"

KEY_FILE="$PRIVATE_DIR/diagnostic-pq.txt"

if [[ -f "$KEY_FILE" ]]; then
    echo "Key already exists at $KEY_FILE — move it aside first to regenerate."
    exit 1
fi

cd "$REPO_ROOT"

# age-keygen refuses to overwrite an existing file and creates it with mode 0600.
go run filippo.io/age/cmd/age-keygen -o "$KEY_FILE"
go run filippo.io/age/cmd/age-keygen -y "$KEY_FILE" > "$PUBLIC_DIR/diagnostic-pq.pub"
cp "$PUBLIC_DIR/diagnostic-pq.pub" "$REPO_ROOT/pkg/service/export/diagnostic-pq.pub"

echo
echo "Keys generated:"
echo "  Private : $KEY_FILE    (gitignored, keep safe)"
echo "  Public  : $PUBLIC_DIR/diagnostic-pq.pub"
echo "  Embed   : pkg/service/export/diagnostic-pq.pub   (compiled into the binary)"
echo
echo "Public key SHA-256:"
shasum -a 256 "$PUBLIC_DIR/diagnostic-pq.pub" | awk '{print "  " $1}'
echo
echo "Next steps:"
echo "  1. Commit keys/public/diagnostic-pq.pub and pkg/service/export/diagnostic-pq.pub."
echo "  2. Back up $KEY_FILE."
