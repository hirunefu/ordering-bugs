---
name: ordering-bugs
description: Finds bugs in Go services that appear only with redelivery, retries, lost answers, reordering, expiry or mismatched settings (Spanner, Pub/Sub, BigQuery, Cloud Run, GKE, Terraform), confirms them on the real code and leaves regression tests. Arguments - the file with the guarantees, config files or directories, and Go package patterns.
argument-hint: "GUARANTEES.md terraform ./services/orders/..."
allowed-tools: Bash(go run *)
---

If you are not Claude Code, for example GitHub Copilot, follow [without-claude-code.md](without-claude-code.md) instead of this page.

A program does the work: it asks a model once in a separate call, then confirms every bug by running the code. Do not read the code yourself; that would only cost tokens.

1. If the arguments name no file with guarantees, or it does not exist, stop. Tell the user to write one or to run the `ordering-survey` skill.
2. Run this from the root of the Go module, in the background, and wait until it is done. It takes a few minutes.

   ```
   go run "${CLAUDE_SKILL_DIR}/scripts/ordering.go" find $ARGUMENTS
   ```

3. Tell the user in a few sentences how many bugs were confirmed, whether any failure is left or anything is suspected but not confirmed, and that the details are in `ordering/REPORT.md` and the tests in `ordering/bugs_test.go`. Do not open these files unless the user asks. The code has not been changed, so the tests fail until the bugs are fixed.

If the program stops with an error, show it. If `ordering` exists already, ask before you remove it, or pass `-dir` with another name.
