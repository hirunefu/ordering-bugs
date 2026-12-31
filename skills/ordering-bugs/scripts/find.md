Above is Go code without imports and blank lines, after the guarantees it must keep. Find every place where some order of events breaks a guarantee. You suspect; a tool then runs your sequences on the real code, applies your fixes to copies, searches for more, and writes the tests and the report.

Go through the guarantees one by one and look for events that break each. Typical causes:

- A transaction function runs again after an abort, and something in it is not undone.
- A message arrives twice, late, out of order, or after the record that would catch the duplicate has expired.
- An outside call succeeds but its answer is lost, or the process stops between saving and sending.
- Expiry or cancellation meets a confirmation that is on its way.
- A key leaves out something that differs, or includes something that changes on a retry.
- A read does not see a write that is still buffered, or uses a value from before the transaction.
- Amounts or counts that must agree between services; one path that forgets to give something back.
- A constant, a Terraform value and an assumption that do not fit together.

Compare functions that do similar things; the odd one out is a suspect. Do not trace long sequences by hand. When you are unsure, write the suspicion down and let the tool decide.

Answer with two files in exactly this form, and nothing else:

=== replay_test.go
package PACKAGE

var eventList = []string{"order o1", "pay o1", "pay o1 lost", "deliver", "redeliver", "abort", "later 31m"}

func replay(seq []string) (broken []string) { … }
=== bugs.txt
# 1 G3 payment recorded twice when the first answer is lost
run: order o1 | pay o1 lost | pay o1
in services/pay/handler.go
-	the whole lines to remove
+	the lines to put there
note: services/pay/table.tf:12 a suspicion that replay cannot show

replay_test.go is a complete Go file in the directory DIRECTORY, with its imports. `replay` builds fresh real services the way the existing tests do, runs the events, and returns the names of the broken guarantees.

- `eventList` holds everything that can happen, for two or three customers, orders and so on, few enough to collide.
- Ignore an event that does not apply. The same sequence must always give the same answer.
- Check guarantees that always hold after every event. At the end switch off all injected failures, deliver until nothing is pending, however long that takes, and check those that hold eventually.
- Judge by the text of the guarantees and by results visible from outside. Cover all guarantees, also those that you think are safe.
- Where a guarantee can be read in two ways, take the reading that forbids less.
- Write it short: no comments, no helper that is used once.

bugs.txt has one entry per cause. Keep each fix as narrow as possible: a fix that forbids too much hides other bugs. An entry may have several `in` blocks. Removed lines must be whole lines that occur once in the file; indentation does not matter. If running the services cannot show a problem, for example because a fake does not enforce a limit, do not make `replay` imitate it: write one `note:` line at the end instead.

This is a first draft that the tool checks. Do not verify sequences, compile code or compare alternatives in your head. Answer directly without deliberating.
