# Architecture and HTTP contracts

Vela runs one `velad` process with local SQLite metadata and one selected blob
backend. Logical paths, visibility, keys, links, and trash are metadata; immutable
contents use opaque IDs. The CLI talks to HTTP through the public Go client.

```mermaid
flowchart LR
    CLI[internal/cli] --> Client[client]
    Client --> HTTP[internal/server]
    HTTP --> Service[internal/service]
    Service --> Ports[Interfaces declared in service]
    SQLite[internal/store] --> Ports
    Blobs[Blob adapters in internal/wire] --> Ports
    Blobs --> FS[internal/blob]
    Blobs --> S3[internal/r2]
```

[`internal/wire`](../internal/wire/wire.go) assembles the stack for `velad` and
integration tests. [`internal/content`](../internal/content/content.go) defines
the independent streaming blob contract. Services import neither HTTP, SQL,
nor concrete storage packages; domain errors map to HTTP/API errors only in
[`internal/server/errors.go`](../internal/server/errors.go). Import rules and
exclusion of the S3 SDK from the CLI are enforced by
[`internal/archtest`](../internal/archtest/arch_test.go).

## Authorization and object lifecycle

API keys arrive only in `Authorization: Bearer`, or once in the optional
[web sign-in](web-auth.md) form, which exchanges them for a read-only browser
session; scope ordering is `ro`, `rw`, `admin`. Every operation checks its key prefix, including move source and target,
restore destination, trash, versions, and links. Ancestor directory listings narrow to the
key subtree. Purge requires `admin`; listing working signed URLs requires `rw`.
Keys are administered through local `velad key` commands, never HTTP.

Public objects appear in the index and allow anonymous downloads. Unlisted
objects allow anonymous downloads but do not appear in the index; knowing the
URL grants access. Private objects require an API key or signed link. The public
side hides private, expired, trashed, and missing objects behind 404. Signed-link
failures also use 404, except an expired URL `exp`, which returns 410 before a
database lookup. The URL expiry must equal the stored expiry; editing it cannot
extend a grant. Key hashes, HMAC signatures, and upload digests use constant-time
verification.

A move updates metadata without moving blobs. Direct URLs change, but links
remain attached to object IDs. With `replace`, a [move onto an existing
file](SPEC-replace.md) transfers only the content: the destination keeps its ID,
links, and metadata, and gains a version. A source with a history of its own goes
to the trash rather than being consumed, so `rw` cannot destroy it. Deletion normally snapshots an object into trash;
restoration retains its object ID. [`modified_at`](SPEC-modified-at.md) is the
client's modification time of the content and travels with it; `updated_at` stays
the server's record of the last change, and caching and index dates use only that. Expired objects become inaccessible publicly
immediately, but authenticated API reads remain possible until janitor cleanup.
Physical content deletion follows the [storage durability rules](storage.md).

A [resumable upload](SPEC-uploads.md) collects a file in parts across requests
and restarts. Its session owns the unfinished blob; nothing changes for readers
until completion, which runs the same transaction as a plain upload. Scope and
key prefix are checked on every request of a session.

Every operation that replaces content goes through `service.replaceContent`,
which keeps the previous blob as a [version](SPEC-versions.md) of the file. A
version belongs to the file by object ID and shares its fate: it follows renames,
the trash, and a restore, and is purged with the file. Reading and restoring
versions requires `rw`, purging them `admin`; the key prefix applies to the
current path. No public route, signed link, or web session resolves a version.

A [symlink](SPEC-symlinks.md) (`kind: symlink`) is an object without a blob that
refers to a file by ID, so moves of the file keep it working, overwrites change
what it serves, and trash or purge break it until the file is restored. Targets
resolve one level only: a symlink always points at a file, and a symlink source
is dereferenced when another symlink is created from it. The store resolves the
target in the same statement as every object read (`internal/store/objects.go`),
and listings, index trees and directory statistics compute effective visibility
and liveness in SQL. Access rules live in `internal/service/symlinks.go`:

- the key prefix must cover both the symlink and its target when the symlink is
  created, and again on every authenticated read; a target outside the prefix is
  reported as `gone` and cannot be downloaded, shared or linked again;
- anonymous delivery, the index and signed links use the effective visibility,
  the stricter of the symlink's and its target's, and require both to be live;
- web sessions follow a symlink inside their prefix only to a target that is
  effectively non-private or also inside the prefix;
- content is never written through a symlink (`409 is_symlink`), and purging a
  symlink never queues a blob.

Delivery substitutes the target's blob, digest and content type, and keeps the
symlink's name, disposition and directory policies.

A directory exists while an object path runs through it. An [explicitly created
one](SPEC-folders.md) contains a placeholder, an empty private object with a
flag of its own. `internal/store` hides placeholders from lookups, listings, and
counts by default, so other code does not see them; only the structural checks and
the operations on whole trees, both in `internal/service`, take them into account.

API keys and HMAC signing keys have separate lifecycles. API key creation prints
the secret once; the database stores its hash. `velad signing rotate` retires
older signing keys while preserving their links until expiry. `--revoke-all`
destroys older signing keys and revokes existing links; an already issued S3
redirect grant remains subject to its own expiry. Administrative commands live
in [`internal/velad/admin.go`](../internal/velad/admin.go).

## API surface

All paths below except `/healthz` are relative to `/api/v1`. GET routes also
accept HEAD. Routing lives in [`internal/server/api.go`](../internal/server/api.go).

| Method | Path | Contract |
| --- | --- | --- |
| GET | `/healthz` (outside API prefix) | Unauthenticated health probe |
| GET | `/info` | Version, limits, defaults, and authenticated key |
| GET | `/dirs` | Paginated explicit directory policies |
| GET / PUT / PATCH / DELETE | `/dirs/{prefix...}` | Effective view / replace / merge patch / remove rule |
| GET / POST | `/objects` | List metadata / create from inline content |
| GET / PATCH / DELETE | `/objects/{path...}` | Stat / merge patch / delete |
| GET / PUT | `/content/{path...}` | Download / streaming upload |
| GET / PUT / DELETE | `/folders/{path...}` | Describe / create / remove an empty directory |
| GET / POST | `/uploads` | List / open resumable uploads |
| GET / DELETE | `/uploads/{id}` | State / abort |
| PUT | `/uploads/{id}/parts/{number}` | Store one part |
| POST | `/uploads/{id}/complete` | Create or replace the object |
| POST | `/move` | Atomic logical move, optionally recursive; `replace` hands over only the content |
| POST | `/symlinks` | Create or retarget a symlink, or link a directory tree atomically |
| GET / DELETE | `/trash` | List / purge trash |
| DELETE | `/trash/{id}` | Purge one trash entry |
| POST | `/trash/{id}/restore` | Restore an entry |
| GET / DELETE | `/versions` | List / purge the previous versions of a file |
| GET / DELETE | `/versions/{id}` | Stat / purge one version |
| GET | `/versions/{id}/content` | Download a version |
| POST | `/versions/{id}/restore` | Make a version the current content again |
| GET / POST | `/links` | List / create signed links |
| DELETE | `/links/{id}` | Revoke a link |

Route and header constants are in [`api/headers.go`](../api/headers.go), DTOs in
[`api/types.go`](../api/types.go), error codes in [`api/errors.go`](../api/errors.go),
and detailed endpoint semantics in [SPEC §10](SPEC.md#10-http-api-v1-контракт).
Use the [`client`](../client/client.go) package for Go integrations; it handles
retries, typed errors, and redirect credential stripping.

Canonical path validation is shared in [`api/path.go`](../api/path.go): NFC,
1024 bytes per path, 255 bytes per segment, no dot/empty segments, control
characters, or backslashes, and reserved first segments. API URL paths are
rejected rather than silently cleaned by redirects. JSON requests reject unknown
fields and enforce body limits. Free-text upload headers use percent encoding
through `api.EncodeHeaderText`; metadata mutation preconditions use revision
ETags (`"r<number>"`), while download validators use content SHA-256 ETags.

The public transport serves directory indexes, object URLs, `/s/` links,
`/_vela/assets/`, `robots.txt`, the favicon, and with `VELA_WEB_AUTH` the
`/_vela/login` and `/_vela/logout` routes. Directory `?format=json` returns
the same public data as the HTML [theme contract](theme.md). [Directory policies](directories.md)
control index availability, hidden entrances, and crawler hints independently
of file access; recursive moves carry their rules in the same transaction. Access decisions
remain in Go in every delivery mode.

## Transport and compatibility

Forwarded IPs and request IDs are accepted only from explicitly trusted peers.
Access logs omit queries, signatures, and credentials. Request headers have a
10-second deadline and a 128 KiB limit; request bodies have a one-minute per-read
idle deadline. There is no global upload/download duration cap. Shutdown drains
API work and allows up to 30 seconds for active requests.

API v1 preserves routes, existing field/value meanings, success statuses,
public/signed URL formats, CLI exit codes, and CLI JSON shapes. Additive optional
fields and new operations are allowed; breaking contracts require API v2.
Existing CLI commands tolerate an older API v1 server without the additive
`/dirs` endpoint: long listings omit annotations and directory URL/open commands
use the legacy `/info` behavior. Policy-capable servers keep their authorization
and disabled-index errors; absence is checked through the collection endpoint.

CLI transfer progress is rendered on stderr at most every 100 ms. Each frame
fits within the terminal width with the last column reserved to prevent line
wrapping; narrow windows omit speed, byte counts, and then the filename. If the
width is unavailable, the renderer assumes 80 columns. Unicode filenames are
cleaned and shortened conservatively without splitting UTF-8. Transfers that are
retried reset both the byte count and the rate calculation. The renderer uses
the existing `golang.org/x/term` dependency, with no terminal UI framework.

Progress color follows stderr's TTY status, `--no-color`, and `NO_COLOR`,
independently of stdout. No live progress is emitted for redirected stderr,
`TERM=dumb`, `--quiet`, `--json`, or `--verbose` (HTTP traces need separate lines).
The existing size threshold and single-upload restriction still apply.

CLI exit statuses are defined in [`internal/cli/errors.go`](../internal/cli/errors.go);
`--json` changes representation, not success/failure. See [AGENTS.md](../AGENTS.md)
for the full compatibility and security review checklist.
