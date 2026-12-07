---
title: "Encrypted Diagnostic Export"
sidebar:
  exclude: true
---
AfterTouch can produce an encrypted diagnostic report that users can download and
send to the project maintainer without exposing sensitive data to third parties.
The report is encrypted with a post-quantum
[`age`](https://github.com/FiloSottile/age) public key (ML-KEM-768 + X25519
hybrid); only the holder of the matching private key can read it.

---

## What the report contains

The encrypted `.age` file decrypts to a `.tar.gz` archive with:

- `diagnostic.json` — structured summary:
  - Service version and build info
  - Full health-check results (same data as the Health tab)
  - Per-device state: sources (IDs, names, SourceKeyTypes), presets (slot, name,
    Source, SourceID, location), device product code, firmware version, IP, name
- `datastore/accounts/{id}/devices/{id}/*.xml` — raw XML files from the
  sender's datastore (`Presets.xml`, `Sources.xml`, `Recents.xml`, …), with
  credentials redacted
- `stats/activity/{kind}/*.json` — the local admin-UI activity log (e.g.
  announcement-banner dismissals), verbatim, one file per recorded event

Having both the structured JSON and the raw XML lets you compare what the
service serves via HTTP against what is actually stored on disk.

**What is redacted:** authentication tokens, credentials, OAuth secrets and
refresh tokens are left out of the JSON summary. In every other file (XML,
speaker and service logs) they are replaced with `[REDACTED]`: the account
tokens of linked music services, `secret` attributes of speaker sources, and
`Bearer`, `Basic`, `access_token` and `refresh_token` values in logs. The
`{"serial": …}` handles AfterTouch writes for sources without a secret are
kept, since they only identify the device. Reports exported before v0.142.0
contain these credentials unredacted.

---

## Local activity log

AfterTouch records a small local activity log for admin-UI actions —
today, just announcement-banner dismissals (e.g. the admin-area-gate notice
from issue #419) — under `stats/activity/{kind}/` in the data directory.
Each event is its own plain JSON file (id, timestamp, and any detail),
readable with a text editor; there is no encoding or opaque format to
decode.

This follows the same "[all data stays on your
network](SOUNDTOUCH-SERVICE-ANNOUNCEMENT.md)" principle as the rest of
AfterTouch: nothing here is ever transmitted automatically. The only way it
leaves the operator's network is the same as everything else in this
document — an explicitly-triggered diagnostic export, which the operator
has to click a button and choose to send.

---

## Maintainer setup (one-time)

> This section is for the project maintainer only.
> Users never need to touch keys.

### 1. Generate the key pair

```bash
bash scripts/setup-diagnostic-key.sh
```

The script runs `age-keygen` from the `filippo.io/age` version pinned in
`go.mod` (via `go run`, nothing to install) and creates:
- `keys/private/diagnostic-pq.txt` — age identity (**gitignored**, never commit)
- `keys/public/diagnostic-pq.pub` — `age1pq1...` recipient, committed to the repo
- `pkg/service/export/diagnostic-pq.pub` — the same recipient, embedded into the binary

It refuses to run when `keys/private/diagnostic-pq.txt` already exists.

### 2. Commit

```bash
git add keys/public/diagnostic-pq.pub pkg/service/export/diagnostic-pq.pub
git commit -m "keys: add diagnostic age public key"
```

`keys/private/` is `.gitignore`d — the private key will not be committed.
A unit test fails when the embedded copy and `keys/public/diagnostic-pq.pub`
differ.

### 3. Back up the private key

The private key is **not** stored in git. Keep a copy in a secure location
(password manager, encrypted USB drive, etc.). If it is lost, a new key pair
must be generated (see [Key rotation](#key-rotation)).

---

## Verifying the embedded key (users)

The key embedded in the binary is the file
`pkg/service/export/diagnostic-pq.pub` of the release's source tag, and must
match `keys/public/diagnostic-pq.pub`. Its SHA-256 is:

```
05d1346c83adc8b5e4d31ebecbfb625f2ee912c0b288d328fe07216cdc899e77
```

```bash
shasum -a 256 keys/public/diagnostic-pq.pub pkg/service/export/diagnostic-pq.pub
```

Releases up to and including v0.141.0 embedded an SSH ed25519 key instead
(`keys/public/diagnostic.pub`), which could be cross-checked against
<https://github.com/gesellix.keys>. GitHub only publishes SSH keys, and age
deprecated SSH recipients because they are not post-quantum, so that
cross-check does not exist for the new key.

---

## Decrypting a received report (maintainer)

When a user sends you an `aftertouch-diagnostic-*.age` file, use the helper
script (no extra tools needed — only Go and the private key). Run from the
repository root directory:

```bash
# Decrypt and extract in one step:
go run scripts/decrypt-diagnostic.go aftertouch-diagnostic-<timestamp>.age | tar xz

# Or decrypt to a .tar.gz first, then inspect:
go run scripts/decrypt-diagnostic.go aftertouch-diagnostic-<timestamp>.age > report.tar.gz
tar xzf report.tar.gz
# → diagnostic.json
# → datastore/accounts/{id}/devices/{id}/Presets.xml  (and Sources.xml, Recents.xml, …)
```

The script uses only the `filippo.io/age` Go module — no separate `age` CLI
installation required.

---

## User workflow

1. Open the AfterTouch admin UI and go to the **Health** tab.
2. Click **Download diagnostic report**.
3. The browser downloads `aftertouch-diagnostic-<timestamp>.age`.
4. Attach the file to the GitHub issue or send it via a direct channel.

The file is opaque binary — the user cannot read it. All they see is that the
report was generated and downloaded.

---

## Key rotation

If the private key is compromised or lost:

1. Move the old `keys/private/diagnostic-pq.txt` aside (keep it if it still
   exists: reports from releases with the old key need it).
2. Run `scripts/setup-diagnostic-key.sh`.
3. Update the SHA-256 in [Verifying the embedded key](#verifying-the-embedded-key-users).
4. Commit and tag a new release.

Old reports encrypted with the previous key cannot be decrypted with the new
key. `scripts/decrypt-diagnostic.go` loads every key it finds:
`keys/private/diagnostic-pq.txt` and the legacy SSH key
`keys/private/diagnostic`, so reports from releases before the switch to the
post-quantum key still decrypt as long as the SSH key is kept.
