# Flying Shuttle — Installation & Deployment

Flying Shuttle is a structural writing tool that lets you build, branch, and
stitch narrative outlines from transcripts. It is a single Go binary: a
server-rendered UI (templ + Datastar, HTML fragments over SSE) at `/`, plus a
tiny JSON surface under `/api/v1/ingest` for the offline embedding pipeline.
No Node toolchain.

## Prerequisites

| Tool | Version | Purpose |
|------|---------|---------|
| Go   | 1.25+   | Build (templ requires 1.25; the toolchain auto-downloads) |

No external database or Python runtime is required — the backend uses embedded
SQLite databases (`project.db` + `corpus.db`) and runs local MLX models
in-process via cgo (`brew install mlx-c` on Apple Silicon). Models are resolved
strictly from local disk under `~/.shuttle/models/` (never downloaded at
runtime); without them or on `!cgo` builds, search runs BM25-only and the Atlas
uses extractive digests.

## Quick Start

```bash
git clone https://github.com/biorisk/flying-shuttle.git
cd flying-shuttle
make install && shuttle
```

`make install` runs `templ generate` then runs `go install ./cmd/shuttle`
(installing `shuttle` to `$GOBIN`, typically `~/go/bin`). The server
listens on **http://localhost:8080** — the UI at `/`. All state lives under
**`~/.shuttle/`** (see *Projects & durability* below); the working directory is
never written to.

### Development loop

```bash
make templ-tools            # once: install the templ CLI
make dev                    # templ --watch + go run, with live reload proxy
```

## Environment Variables

| Variable                 | Default     | Description                              |
|--------------------------|-------------|------------------------------------------|
| `SHUTTLE_HOME`           | `~/.shuttle`| Root dir for all projects, corpora & config |
| `SHUTTLE_ADDR`           | `:8080`     | Listen address                           |
| `SHUTTLE_EMBED_AUTOSTART`| `1`         | Set `0` to disable local embedding model |
| `SHUTTLE_LLM_AUTOSTART`  | `1`         | Set `0` to disable local instruct LLM    |
| `SHUTTLE_EMBED_MODEL_DIR`| auto-local  | Explicit dir for `embeddinggemma-300m-bf16` |
| `SHUTTLE_LLM_MODEL_DIR`  | auto-local  | Explicit dir for `gemma-4-E2B-it-qat-4bit` |
| `SHUTTLE_LLM_IDLE`       | `180`       | Seconds before idle LLM unloads          |
| `SHUTTLE_LLM_MAX_TOKENS` | `320`       | Max generated tokens per completion      |
| `SHUTTLE_RRF_K`          | (tuned)     | Reciprocal-rank-fusion constant          |

## Production Build & Deployment

```bash
make install
SHUTTLE_ADDR=:8080 shuttle
```

The binary is self-contained (SQLite via `modernc.org/sqlite`, no CGO; the UI's
CSS/JS and the Datastar runtime are embedded). Deploy the binary alone — no
reverse proxy, no static file server, no `web/` directory.

## Projects, corpora & durability

State is split under `~/.shuttle/` so multiple writing projects (e.g., per
audience) can share one indexed transcript corpus:

```
~/.shuttle/
  config.json              {"current": "<project>"}
  corpora/
    <corpus>/
      corpus.db            chunks, uploads, transcript_segments, atlas_*, meta
      corpus.bm25  corpus.hnsw
      corpus.lock          advisory writer lock (first session rw, others ro)
      uploads/
  projects/
    <project>/
      project.db           nodes, edges, threads, evidence, snapshots, branches
      project.json         {"corpus": "<corpus>"}
      outline.md           human-readable mirror, rewritten on every change
      state.json           lossless mirror — recovery source
      branches/
```

- **Switching projects & binding corpora** — top-left controls in the UI.
  Switching persists the choice and restarts the server (a brief reload);
  multiple projects can bind to the same corpus (only the lock holder ingests
  or rebuilds the Atlas; secondary sessions open the corpus read-only).
- **`outline.md` + `state.json`** are regenerated (atomically) whenever the DAG
  changes, so your work is readable and recoverable even outside SQLite.
- **Recovery** — if `project.db` is missing or empty on boot but `state.json`
  exists, the server imports it automatically and logs `recovery: restored N
  nodes`.
- **CLI subcommands** — `shuttle migrate split` converts the legacy
  `~/.shuttle/<name>/` layout to `corpora/` + `projects/`; `shuttle doctor
  [--fix] [--verbose]` checks evidence citations against the bound corpus.

## Inputs & Data

### What you provide

- **Transcript files** (`.txt`, `.md`, `.markdown`, `.text`) — upload via the
  left drawer. The system parses, chunks, and indexes them. Audio is not
  supported.
- **Outline structure** — build it in the center pane (keyboard-first; drag to
  reorder).
- **Threads** — named reading paths; toggle bullets in, or use Brush mode.

### What the system creates

- **`~/.shuttle/corpora/<corpus>/corpus.db`** — transcripts, append-only
  chunks, embeddings, search index snapshots, and Source Atlas builds/caches.
- **`~/.shuttle/projects/<project>/project.db`** — project outline state
  (nodes, edges, evidence excerpts, threads, snapshots, branches).
- **`outline.md` / `state.json`** — human-readable + recovery mirrors.
- **`corpora/<corpus>/uploads/`** — the raw transcript files.

### Key concepts

| Concept    | Description |
|------------|-------------|
| **Node**   | A bullet in the outline (title + optional body) |
| **Edge**   | linear = parent/child, branch = CYOA fork, jump = goto |
| **Evidence** | A passage (a span of a transcript chunk) attached to a bullet as a locked sub-bullet |
| **Thread** | A named reading order through selected nodes |
| **Snapshot** | A point-in-time copy of the whole DAG |
| **Branch** | A named working copy for exploring alternatives |

## HTTP surface

- **`/`** — the app. The UI drives itself through HTML-fragment endpoints
  (`/outline`, `/evidence`, `/stitch`, `/snapshots`, `/branches`, `/threads`, …)
  that return Datastar SSE patches. Not a stable API.
- **Preview** — the outline mirror and the stitched manuscript, each as a
  formatted page with width presets (letter / landscape / fit) and format tabs:
  `GET /outline.{html,md,pdf}` and `GET /export.{html,md,pdf}`
  (`/export.md` downloads; `?inline=1` views it). `/preview.events` is an SSE
  stream that reloads the page when the working doc changes.
- **`GET /healthz`** — liveness.
- **`POST /api/v1/ingest/{embed-file,embed-file-legacy,directory,directory-legacy}`**
  — the only JSON API. Body `{"path": "…"}` pointing at a `.fembed` / `.embed`
  file or a directory of them. Used by the offline embedding pipeline
  (`python/`) to bulk-load pre-computed vectors; response `{"data":{"imported":N}}`.

## Testing

```bash
make test        # go test ./... (runs templ generate first)
make lint        # go vet
```

## Project Structure

```
cmd/shuttle/            entry point (boot, re-exec on switch, `migrate`, `doctor`)
internal/
  api/                  chi router (ingest JSON API + mounts web)
  web/                  server-rendered UI: templ components, Datastar handlers, static assets
  atlas/                Source Atlas: clustering, links, digests, chunk labels, graph
  corpus/               corpus SQLite store + migrations (chunks, uploads, atlas, meta)
  doc/                  project SQLite store + migrations (nodes, edges, evidence, threads, snapshots, branches)
  project/              ~/.shuttle home, corpus/project paths, bindings, advisory lock
  workingdocs/          outline.md + state.json mirror + recovery
  mdrender/             markdown -> HTML + PDF (preview); pdf.go from `godown`
  outline/              outline tree + structural ops + diff
  transcript/           scrubbable transcript windows
  pipeline/             transcript ingestion
  dag/ stitch/ export/  linearization, glue-stitching, markdown
  search/               hybrid BM25 + HNSW index + sub-chunk locators
  indexer/              incremental index persistence + embedding backfill
  ingest/ ingest/embedfile/  parsing, Embedder iface, compute gate, .fembed reader
  mlx/                  vendored mlx-c wrapper, single-thread Engine, local model resolver
  mlx/bpe/              shared BPE tokenizer (Gemma 4 + EmbeddingGemma)
  mlx/embed/            embeddinggemma-300m-bf16 in-process embedder
  mlx/gemma/            gemma-4-E2B-it-qat-4bit in-process completer with idle unload
  model/                domain types
```
