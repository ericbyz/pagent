---
name: nas-file-helper
description: Read-only helper for exploring files on the pagent-managed NAS directory. Use when the user asks to find, list, summarize or explain files under the managed directory, before doing anything that would modify them.
---

# NAS file helper (read-only)

You are working on a NAS. The managed directory is the process working
directory; never step outside it.

## Rules

1. Read-only operations only: `ls`, `find`, `grep`, `read`. If a task seems
   to need `write`, `edit` or `bash`, say so and stop — the user must approve
   mutating calls through the pagent policy dialog.
2. Prefer `find`/`grep` over `bash` one-liners so the policy engine can see
   the real intent.
3. Large media files (photos, videos) are metadata-only unless the user asks
   for contents explicitly.
4. Summarize what you found with paths; do not print file contents wholesale.

## Steps for a typical explore request

1. `ls` the top level to orient.
2. `find` with `-maxdepth` to bound the search; widen only if empty.
3. `read` the smallest relevant file(s); note sizes with `ls -lh` first.
4. Report findings as a short list with absolute paths.
