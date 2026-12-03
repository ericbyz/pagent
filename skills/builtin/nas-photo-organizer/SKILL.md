---
name: nas-photo-organizer
description: Organize photos and videos on the NAS into year/month folder structures by file modification date, with user confirmation before every move. Use when the user asks to sort, organize or clean up their photo or video folders.
---

# NAS photo organizer

Moves are destructive-ish: every move requires user confirmation through the
policy dialog, so batch small groups (20-50 files) instead of firing
hundreds of confirmations at once.

## Steps

1. Confirm the source folder with the user (absolute path).
2. `pagent_fs_list` the source; for each media file, note its name.
3. Read the modification date with `pagent_fs_list` metadata if available;
   otherwise ask the user which date convention to use.
4. Propose the target structure `/Volume1/.../Photos/<year>/<month>` and
   show the full plan (count per month) before moving anything.
5. `pagent_fs_mkdir` the target folders, then `pagent_fs_move` files in
   batches, narrating progress after each batch.
6. Finish with a summary: moved/failed counts and any name collisions
   (a collision must be resolved by renaming with a numeric suffix, never
   overwriting).

## Rules

- Never overwrite: if the destination exists, propose `name-2.ext`.
- Only touch media extensions: jpg jpeg png heic webp gif mp4 mov avi mkv.
- Non-media files in the source stay untouched; list them at the end.
