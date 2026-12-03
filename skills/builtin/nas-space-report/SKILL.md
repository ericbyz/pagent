---
name: nas-space-report
description: Analyze NAS storage usage for a directory tree: find the biggest files and folders, group by extension, and report free space. Use when the user asks what is taking up space, what the biggest files are, or whether the disk is almost full.
---

# NAS space report

Read-only analysis. Never delete or move anything unless the user explicitly
asks for it afterwards (that goes through the write/move/remove tools with
confirmation).

## Steps

1. `pagent_fs_usage` on the requested root (default: the managed directory).
   Report total/free in GiB.
2. `pagent_fs_list` on the root; for each subdirectory, `pagent_fs_list`
   again one level deep to find the largest entries.
3. Group files by extension across the top two levels; sum sizes.
4. Report:
   - Top 10 largest files with absolute paths and human-readable sizes
   - Top 5 folders by contained size
   - Extension breakdown (media vs documents vs archives vs other)
   - Free space and a one-line verdict ("healthy", "filling up", "critical")

Keep the report under 40 lines. Offer follow-up actions (archive, delete
duplicates) but do not run them without an explicit user request.
