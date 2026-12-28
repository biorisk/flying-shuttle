# Agent Instructions

This project uses **bd** (beads) for issue tracking. Run `bd onboard` to get started.

## Quick Reference

```bash
bd ready              # Find available work
bd show <id>          # View issue details
bd update <id> --status in_progress  # Claim work
bd close <id>         # Complete work
bd sync               # Sync with git
```

## Landing the Plane (Session Completion)

**When ending a work session**, you MUST complete ALL steps below. Work is NOT complete until `git push` succeeds.

**MANDATORY WORKFLOW:**

1. **File issues for remaining work** - Create issues for anything that needs follow-up
2. **Run quality gates** (if code changed) - Tests, linters, builds
3. **Update issue status** - Close finished work, update in-progress items
4. **PUSH TO REMOTE** - This is MANDATORY:
   ```bash
   git pull --rebase
   bd sync
   git push
   git status  # MUST show "up to date with origin"
   ```
5. **Clean up** - Clear stashes, prune remote branches
6. **Verify** - All changes committed AND pushed
7. **Hand off** - Provide context for next session

**CRITICAL RULES:**
- Work is NOT complete until `git push` succeeds
- NEVER stop before pushing - that leaves work stranded locally
- NEVER say "ready to push when you are" - YOU must push
- If push fails, resolve and retry until it succeeds

# Flying Shuttle Architecture Baseline
- **Concept**: A DAG-based writing engine for transforming transcripts into books by writing an outline and finding existing text that fills in the outline.
- **Data Model**: Directed Acyclic Graph (DAG) for non-linear and multi-linear narratives, paired with a separate Source Atlas region/link network over the transcript corpus.
- **Stack**: Go end-to-end — chi API + server-rendered UI (templ + Datastar, SSE
  fragments); in-process MLX via cgo (`libmlxc`, vendored in `internal/mlx/`):
  `embeddinggemma-300m-bf16` (768-dim vectors) + BM25 (lexical),
  `gemma-4-E2B-it-qat-4bit` (Atlas digests/labels). No Python runtime. SQLite storage.
- **UI**: `internal/web` (templ components, Datastar wiring, `app.js` + `atlas_graph.js`).
  No Node build. `make generate` runs `templ generate`. There is no React app.
- **State**: split under `~/.shuttle/`:
  - Shared corpora in `~/.shuttle/corpora/<corpus>/` (`corpus.db`, `corpus.bm25`,
    `corpus.hnsw`, `uploads/`, advisory `corpus.lock`).
  - Writing projects in `~/.shuttle/projects/<project>/` (`project.db`,
    `project.json` corpus binding, `outline.md`, `state.json`, `branches/`).
  - Multi-project; top-bar dropdown switches projects (server re-execs) and binds
    corpora. Secondary sessions on a locked corpus open it read-only.
  - Packages: `internal/corpus`, `internal/doc`, `internal/project`, `internal/workingdocs`.
- **Core Principles**:
  - Immutability: Raw transcript chunks are append-only (soft-deleted on re-ingest); per-project quote edits live only in `project.db`.
  - Synthesis: AI only provides "glue" text between excerpts.
  - Audience Threads: Separate paths allow audiences to read different chapter sequences through the DAG.
- **Workflow**: Outline nodes -> Retrieval (Hybrid + Source Atlas) -> Evidence Bullets -> Synthesis.

<!-- BEGIN BEADS INTEGRATION -->
## Issue Tracking with bd (beads)

**IMPORTANT**: This project uses **bd (beads)** for ALL issue tracking. Do NOT use markdown TODOs, task lists, or other tracking methods.

### Why bd?

- Dependency-aware: Track blockers and relationships between issues
- Git-friendly: Dolt-powered version control with native sync
- Agent-optimized: JSON output, ready work detection, discovered-from links
- Prevents duplicate tracking systems and confusion

### Quick Start

**Check for ready work:**

```bash
bd ready --json
```

**Create new issues:**

```bash
bd create "Issue title" --description="Detailed context" -t bug|feature|task -p 0-4 --json
bd create "Issue title" --description="What this issue is about" -p 1 --deps discovered-from:bd-123 --json
```

**Claim and update:**

```bash
bd update <id> --claim --json
bd update bd-42 --priority 1 --json
```

**Complete work:**

```bash
bd close bd-42 --reason "Completed" --json
```

### Issue Types

- `bug` - Something broken
- `feature` - New functionality
- `task` - Work item (tests, docs, refactoring)
- `epic` - Large feature with subtasks
- `chore` - Maintenance (dependencies, tooling)

### Priorities

- `0` - Critical (security, data loss, broken builds)
- `1` - High (major features, important bugs)
- `2` - Medium (default, nice-to-have)
- `3` - Low (polish, optimization)
- `4` - Backlog (future ideas)

### Workflow for AI Agents

1. **Check ready work**: `bd ready` shows unblocked issues
2. **Claim your task atomically**: `bd update <id> --claim`
3. **Work on it**: Implement, test, document
4. **Discover new work?** Create linked issue:
   - `bd create "Found bug" --description="Details about what was found" -p 1 --deps discovered-from:<parent-id>`
5. **Complete**: `bd close <id> --reason "Done"`

### Auto-Sync

bd automatically syncs via Dolt:

- Each write auto-commits to Dolt history
- Use `bd dolt push`/`bd dolt pull` for remote sync
- No manual export/import needed!

### Important Rules

- ✅ Use bd for ALL task tracking
- ✅ Always use `--json` flag for programmatic use
- ✅ Link discovered work with `discovered-from` dependencies
- ✅ Check `bd ready` before asking "what should I work on?"
- ❌ Do NOT create markdown TODO lists
- ❌ Do NOT use external issue trackers
- ❌ Do NOT duplicate tracking systems

For more details, see README.md and docs/QUICKSTART.md.

<!-- END BEADS INTEGRATION -->
