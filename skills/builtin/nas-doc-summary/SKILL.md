---
name: nas-doc-summary
description: Summarize text documents on the NAS (txt, md, csv, json up to 1 MiB) and produce a structured digest with key points. Use when the user asks to summarize, review or extract key information from documents or notes.
---

# NAS document summarizer

## Steps

1. `pagent_fs_list` to find candidate documents matching the user's request
   (filter by extension and name).
2. For each document, `pagent_fs_read` it. Files over 1 MiB are refused by
   the tool — tell the user and skip them.
3. Produce for each document:
   - One-paragraph summary (<= 5 sentences)
   - 3-7 key bullet points
   - Any dates, amounts, names or action items found, as a short list
4. If the user asked to save the digest, propose a path inside the writable
   workdir (e.g. `<workdir>/summaries/<doc-name>.md`) and write it with
   `pagent_fs_write` after confirmation.

## Rules

- CSV/JSON: summarize columns/fields and row counts, not cell values wholesale.
- Never invent content that is not in the document; quote sparingly.
