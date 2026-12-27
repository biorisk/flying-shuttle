# Local MLX Sidecars (Embeddings + Instruct LLM)

Flying Shuttle runs two optional local MLX sidecars supervised by the Go binary:

- **Embeddings** (`embed_server.py`): **`mlx-community/embeddinggemma-300m-bf16`**
  (768-dim) for hybrid vector + BM25 search and Source Atlas clustering/affinity.
- **Instruct LLM** (`llm_server.py`): **`mlx-community/gemma-4-e2b-it-4bit`**
  (lazy-loaded, idle-sheds after 180s) for Source Atlas region/transcript digests
  and per-chunk labels.

## How it fits together

- `embed_server.py` — HTTP service holding the embedding model in memory:
  - `GET  /health` → `200` once loaded (`503` while loading)
  - `POST /embed` `{"texts": [...], "prompt": "query"|"document"}` → `{"embeddings": [[...]], "dim": 768}`
- `llm_server.py` — HTTP service holding the instruct model on a single MLX
  worker thread (starts on demand, exits when idle to free RAM):
  - `GET  /health` → `200` once loaded (`503` while loading)
  - `POST /complete` `{"system": "...", "user": "..."}` → `{"text": "..."}`
- The **shuttle** process spawns and supervises both servers automatically
  (disable via `SHUTTLE_EMBED_AUTOSTART=0` / `SHUTTLE_LLM_AUTOSTART=0`) and
  serializes heavy batches via a shared `ComputeGate`.
- A background **backfiller** in the corpus lock-holder embeds any chunk without
  a vector on startup, every 30s, and after each transcript upload.
- `embed.py` — offline batch tool (`--text-dir`, `--convert`) for bulk-embedding
  a directory into a `.fembed` file.

## Setup (one time)

```sh
make embed-setup            # creates python/.venv, installs requirements
```

`detectPython()` checks `$SHUTTLE_PYTHON`, then `python/.venv/bin/python`, then
`.venv/bin/python`, then `python3`. `./start.sh` uses `$HOME/.venv/bin/python`
with `HF_HUB_OFFLINE=1`.

## Environment variables

| var | default | meaning |
|-----|---------|---------|
| `SHUTTLE_PYTHON` | auto-detected | interpreter to run the sidecars with |
| `SHUTTLE_EMBED_AUTOSTART` | `1` | spawn/supervise `embed_server.py` |
| `SHUTTLE_EMBED_ADDR` | `127.0.0.1:8071` | embed server listen address |
| `SHUTTLE_EMBED_SCRIPT` | `python/embed_server.py` | embed server entrypoint |
| `SHUTTLE_EMBED_MODEL` | `mlx-community/embeddinggemma-300m-bf16` | MLX embedding model id |
| `SHUTTLE_LLM_AUTOSTART` | `1` | spawn/supervise `llm_server.py` |
| `SHUTTLE_LLM_ADDR` | `127.0.0.1:8072` | LLM server listen address |
| `SHUTTLE_LLM_SCRIPT` | `python/llm_server.py` | LLM server entrypoint |
| `SHUTTLE_LLM_MODEL` | `mlx-community/gemma-4-e2b-it-4bit` | MLX instruct model id |
| `SHUTTLE_LLM_IDLE` | `180` | idle seconds before `llm_server.py` exits |

Index snapshots live at `~/.shuttle/corpora/<corpus>/corpus.{bm25,hnsw}` and are
managed automatically by the corpus lock holder.
