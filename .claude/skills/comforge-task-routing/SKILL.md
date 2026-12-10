---
name: comforge-task-routing
description: Use at the start of an unfamiliar task in a repository with a Comforge routing manifest, to learn which kind of task it is and which files and checks it touches.
---

# Routing a task

1. `comforge context --task "<the task in one sentence>" --agent` (MCP: `comforge_context` with `task`).
2. Read `intent`: the task class, where to start, when the suggested entry point is the wrong tool, and what to verify. `ambiguous` or no class means: proceed with your own tools.
3. Read `match`: the repository's own files, guidance and validation for the area, when its manifest has one.
4. Run the area's validation before you claim a change works.

Not for: trivial or single-file tasks. Routing is a suggestion; your own search, read and git are always available.
