# Without Claude Code

For GitHub Copilot and other agents. You suspect the bugs, and a program confirms them by running the code. In the commands below, replace SCRIPT with the full path of `scripts/ordering.go` in the directory of this file.

1. The user names a file with guarantees, config files or directories, and Go package patterns that start with `./`. If there is no file with guarantees, stop. Tell the user to write one or to use the `ordering-survey` skill.
2. Run this from the root of the Go module, with what the user named:

   ```
   go run SCRIPT ask GUARANTEES.md terraform ./services/orders/...
   ```

   It writes `ordering/question.md`: the guarantees, the code, and at the end what to look for and the form of the answer.
3. Read all of `ordering/question.md`, in several parts if it is long. Do not open the source files; everything is in there.
4. Do not answer in the chat. Write the two files that the question asks for, `ordering/replay_test.go` and `ordering/bugs.txt`, without the lines that start with `===`.
5. Run this and wait. It takes a minute or two.

   ```
   go run SCRIPT check -sandbox ordering
   ```

6. Correct the two files and run the check again, three times at most, as long as it reports one of these:
   - An entry or an edit does not fit: copy the lines to remove from the code, whole and in order.
   - A listed bug is not confirmed: correct its sequence or its fix.
   - A failure is left in the fixed code: add an entry for its cause, or correct the fix or `replay`.
   - The original code fails in an unlisted way: add an entry if the cause is a different one.
7. Delete `ordering/question.md`. Tell the user in a few sentences how many bugs were confirmed, whether any failure is left or anything is suspected but not confirmed, and that the details are in `ordering/REPORT.md` and the tests in `ordering/bugs_test.go`. The code has not been changed, so the tests fail until the bugs are fixed.

If a program stops with an error that you cannot correct in the two files, show it. Do not leave out `-sandbox` unless the user agrees: the tests are new and nobody has read them. If `ordering` exists already, ask before you remove it, or pass `-dir` with another name to `ask` and that name to `check`.
