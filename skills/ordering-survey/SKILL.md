---
name: ordering-survey
description: Surveys a Go and Terraform repository on Google Cloud (Spanner, Pub/Sub, BigQuery, Cloud Run, GKE) for flows that redelivery, retries, lost answers, reordering or mismatched settings can break, ranks them, checks ten common mistakes, and drafts the guarantees that the ordering-bugs skill needs. Read-only. Use it before ordering-bugs, or when asked which flows are risky.
argument-hint: "[directory ...]"
allowed-tools: Bash(grep *) Bash(git grep *) Bash(git ls-files *)
---

# Survey the flows that change state

Write only into `ordering/`: the survey goes to `ordering/SURVEY.md`. Do not change code, deploy, run Terraform, or read secrets, `.env` files or Terraform state. Write "unknown" where the code does not tell; do not guess. Give file and line for every claim.

If the user named directories, look only at those: $ARGUMENTS

## 1. Find the places without reading whole files

Run these together, then read only the functions they point to and what those call. Adapt the names if the repository wraps the clients.

```
git grep -nE 'ReadWriteTransaction|\.Apply\(|BufferWrite|\.Update\(ctx' -- '*.go' ':!*_test.go' | cut -c1-160
git grep -nE '\.Publish\(|\.Receive\(|CreateTask|Inserter\(|AppendRows|\.Put\(ctx|http\.(Post|NewRequest)|HandleFunc|Register[A-Z]\w+Server' -- '*.go' ':!*_test.go' ':!*.pb.go' | cut -c1-160
git grep -nE 'ack_deadline_seconds|message_retention_duration|enable_exactly_once_delivery|enable_message_ordering|max_delivery_attempts|dead_letter|retry|timeout|deadline|max_instance|concurrency|termination_grace|schedule' -- '*.tf' '*.tfvars' '*.yaml' '*.yml' | cut -c1-160
git grep -nE 'const .*(TTL|Timeout|Retention|Window|Deadline|MaxRetr)|(TTL|Timeout|Retention|Window|Deadline) *[:=]+ *[0-9]' -- '*.go' ':!*_test.go' | cut -c1-160
```

## 2. List and rank the flows

One line per flow: entry point; services and where they run; Spanner transactions and tables; effects outside the transaction or inside it (publish, API call, mail, BigQuery); how duplicates are caught, where that is stored and for how long; retry and timeout values in Go and in Terraform.

Rank by points: money, stock, contracts or messages to customers change (3); it both saves to Spanner and has an effect elsewhere (3); no protection against duplicates, or unknown (2); known incidents (2); it crosses services or both Cloud Run and GKE (1).

## 3. Check ten common mistakes

For each, write "problem", "fine" or "unknown", and for a problem one sequence of events with its result.

1. The function given to `ReadWriteTransaction` runs again after an abort. Does it publish, call an API, or add to a variable outside?
2. `BufferWrite` is not visible to reads in the same transaction, and DML runs before buffered mutations. Does the code expect otherwise?
3. Under repeatable read, does a transaction decide by rows that it only read?
4. After the save and before the send, the process can stop. Is the message lost? If the send comes first, what if the save fails?
5. The Pub/Sub acknowledgement deadline (10 seconds by default) against the longest processing time, with the client library's extension if there is one.
6. The time that duplicate records are kept against the message retention (7 days by default) and replays from a dead letter topic.
7. The default stream of the Storage Write API, `insertId` and BigQuery subscriptions can write a row twice, and BigQuery does not enforce primary keys. Do the queries remove duplicates?
8. Cloud Run stops an instance 10 seconds after SIGTERM, Kubernetes after 30 by default. Does shared shutdown code fit the shorter one?
9. Cloud Scheduler and CronJob can run twice for one time, and CronJob can skip one. Is the result right?
10. Instances times sessions or connections against the limit of what they connect to.

## 4. Draft the guarantees

For the five highest flows, write five to eight guarantees each into `ordering/GUARANTEES-<flow>.md`: results that a user or an operator can see, when each must hold (always, or once everything is delivered), and whether it comes from a document or was guessed from the code. Number them G1, G2, … Name the Go packages of the flow.

Then stop, and tell the user to correct the guarantees and run `/ordering-bugs:ordering-bugs ordering/GUARANTEES-<flow>.md terraform ./services/orders/...` for one flow at a time, with the real directories. The Go packages have to start with `./`.
