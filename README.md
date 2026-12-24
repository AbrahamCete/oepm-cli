# oepm-cli

Standalone, zero-dependency Go 1.24 CLI and read-only stdio MCP server for Spain's
**OEPM BOPI REST API** (`https://sede.oepm.gob.es/apibopiweb`), published by the
Oficina Española de Patentes y Marcas.

## Features

- **Zero external dependencies**: Go 1.24 standard library only, `CGO_ENABLED=0`,
  embedded `time/tzdata`, Unix `SIGPIPE` ignored.
- **Strictly read-only metadata client**: keyless access to `ultimasPublicaciones`,
  `publicacionesBopiTomoYFecha`, `capitulosTomo*`, `modalidadesTomo*`, `leyesTomo3`,
  `buscarAnotaciones`, `buscarPublicacionesCve`, `visorPdfInfo`, and `paginascsv/cargar`.
  No PDF disk downloads and no `/descargarDocumento*` calls.
- **Honest JSON-first CLI**: every data command emits structured JSON by default;
  `--human` produces sanitized terminal-safe text with source attribution.
- **Hardened transport**: honest `User-Agent: oepm-cli/0.1 (+https://github.com/AbrahamCete/oepm-cli)`,
  loopback-only `OEPM_BASE_URL`, strict same-origin redirect guard, 16 MiB body cap,
  zero retries on `403/429/404/500/502/504/TLS/decompression` errors, and a single
  bounded `503`/transient retry with strict `Retry-After` validation.
- **Hardened MCP server (`oepm mcp`)**: five read-only tools with all four explicit
  annotations, strict three-phase handshake, 2 MiB symmetric frame caps, 8 MiB
  outbound queue, 1 MiB byte-accounted ingress queue, universal active ID reservation,
  C1/BiDi wire escaping, and safe shutdown.

## Installation

```bash
CGO_ENABLED=0 go build -o oepm ./cmd/oepm
```

Release archives for Linux, macOS, and Windows (`amd64` and `arm64`) are published
with `checksums.txt`.

## CLI Usage

```bash
# Latest BOPI publication for Tomo 1, 2, or 3
oepm latest --tomo 1
oepm latest --tomo 2 --human

# Publication for an ISO date (converted internally to OEPM DD-MM-YYYY)
oepm date --tomo 1 --fecha 2026-12-23

# Structured search (complete BusquedaAnotacionBody payload)
oepm search --tomo 1 --text marca --fin 5
oepm search --tomo 2 --denominacion bicicleta --fin 5
oepm search --tomo 2 --inventor TESLA --fin 5
oepm search --tomo 3 --text diseño --fin 5

# Chapters, laws (Tomo 3), and modalities
oepm catalog --tomo 1
oepm catalog --tomo 2 --human
oepm catalog --tomo 3

# CVE verification
oepm cve CVE-BOPI-T1-20120402-00020345

# Version and help
oepm version
oepm help search
```

### Date and search notes

- User dates use ISO `YYYY-MM-DD`; the CLI formats them to OEPM's required
  `DD-MM-YYYY` path form.
- `POST /buscarAnotaciones` is a read-only search query. The OEPM API silently returns
  `[]` for partial payloads, so the client always sends the complete
  `BusquedaAnotacionBody` schema from `/v3/api-docs` (all fields present,
  `clasificacionViena: []` by default).
- For Tomo 2 invention searches, `--denominacion` maps to `denominacionTexto`.
  Free text (`--text`) also works for Tomo 2 (`textoBusqueda`).
- `totales` is parsed as an optional integer; it is omitted when absent or malformed
  instead of being fabricated as `0`.
- Raw CVE, expediente, modalidad, fecha, and `xml_ANOTACION` values are preserved
  verbatim in JSON output.

### Global flags and environment

- `--human`: sanitized human-readable output with a `Source:` footer and a loopback
  notice when `OEPM_BASE_URL` is active.
- `--timeout <duration>`: network and response-processing deadline (default `25s`).
- `OEPM_BASE_URL`: loopback-only test override (`http://localhost:<port>`,
  `127.0.0.1`, or `[::1]`). An explicit blank or non-loopback value fails closed with
  exit code `2`. Loopback overrides disable proxies and dial only loopback addresses.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, rate-limit (`403`/`429`), malformed response, or write error |
| `2` | Invalid arguments, flags, dates, CVEs, or invalid `OEPM_BASE_URL` |
| `3` | Publication or CVE not found |

## MCP Server

Run `oepm mcp` to expose a newline-delimited JSON-RPC 2.0 MCP server over stdio:

- `oepm_bopi_latest` — latest BOPI metadata (`tomo`)
- `oepm_bopi_by_date` — publication metadata for a Tomo and ISO date (`tomo`, `fecha`)
- `oepm_bopi_search` — structured annotation search (`tomo` plus filters)
- `oepm_bopi_catalog` — chapters, laws (Tomo 3), and modalities (`tomo`)
- `oepm_bopi_cve` — CVE verification (`cve`)

All tools declare `readOnlyHint: true`, `destructiveHint: false`,
`idempotentHint: true`, and `openWorldHint: true`. Tool arguments and JSON-RPC frames
are fully validated before any network I/O. The server performs a strict
`initialize` -> `notifications/initialized` handshake and rejects batch arrays,
hybrid request/response envelopes, duplicate keys, unpaired UTF-16 surrogates,
nesting above 64 levels, and oversized frames.

## Data Attribution and Reuse

Origen de los datos: Oficina Española de Patentes y Marcas

Reuse conditions: <https://sede.oepm.gob.es/eSede/datos/es/aviso-legal/>
(Ley 37/2007 and RD 1495/2011). Every JSON response carries a `source` object with
the attribution and legal-notice URL.

## Scope and Limitations

- The keyless API exposes metadata and summary information only. Authenticated
  document downloads (`/descargarDocumento*`) are out of scope and return `403`
  without a session token.
- The tool is strictly read-only and never writes PDFs or other documents to disk.
- See [`docs/reforma-digital-README.md`](docs/reforma-digital-README.md) for the
  Spanish-language reuse notice.

## Testing

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -o /tmp/oepm.test.exe ./cmd/oepm
OEPM_LIVE=1 go test -v -count=1 -run TestLive ./...
```

## License

MIT — Copyright 2026 AbrahamCete. See [`LICENSE`](LICENSE). Data reuse terms are
governed by the OEPM legal notice linked above.
