# ordering-bugs

English | [日本語](README.ja.md)

Finds bugs in Go services that show up only when a message arrives twice, an answer gets lost, a transaction runs again, a reservation expires at the wrong moment, or a constant and a Terraform value do not fit together. Confirms each one on your real code and leaves a regression test.

Built for Go and Terraform on Google Cloud (Spanner, Pub/Sub, BigQuery, Cloud Run, GKE). The tool itself needs only Go 1.25 or later, git, and [Claude Code](https://code.claude.com) or [GitHub Copilot](#with-github-copilot). The `go` line in your `go.mod` has to say 1.22 or later.

## How it works

1. You write down what must always hold, for example "G1: an order is never charged twice".
2. The tool prints the code of one flow in a compact form, and Claude reads it once.
3. Claude writes a list of suspected bugs, each with a sequence of events and a small fix, and one function that replays a sequence on your real services and says which guarantee broke.
4. From there on no model is involved. The tool applies the fixes to temporary copies of your repository and keeps only the bugs whose sequence breaks its guarantee now and is cured by its own fix alone. If a sequence does not fit, it looks for a better one. It then tries many thousands of random sequences on the code with all fixes, growing them from those that reach new code, and writes the tests and a report.

If something is left or not confirmed, Claude gets the result in the same conversation and corrects its answer, four calls at most. The code is sent once and read from the prompt cache after that.

## Use it

Install the plugin from a shell:

```
claude plugin install ordering-bugs --marketplace hirunefu/ordering-bugs
```

Then start Claude Code in the root directory of your Go module:

```
/ordering-bugs:ordering-bugs GUARANTEES.md terraform ./services/orders/...
```

The arguments are the file with the guarantees, the configuration files or directories, and Go package patterns, which have to start with `./`. Packages of the same module that they import are added by themselves.

The same without the plugin, from a shell:

```
go run <this repository>/skills/ordering-bugs/scripts/ordering.go find GUARANTEES.md terraform ./services/orders/...
```

It takes two to six minutes for about 4,000 lines of Go and writes `ordering/REPORT.md`, `ordering/bugs_test.go` and the two files that Claude wrote. Your code is not changed. The tests fail until you fix the bugs. [`examples/shop`](examples/shop) is a small module to try it on.

The guarantees may be written in Japanese; the report is in English. That has been tried twice, on the example only, and both of its bugs were confirmed each time.

Useful flags of `find`: `-model` (default `sonnet`, whatever model your Claude Code uses), `-effort` (default `low`), `-calls` (default 4), `-seconds` for the search (default 20), `-dir` (default `ordering`), `-log` to keep the prompts and answers.

You need a way to build the services in a test, with fakes for the database, the queue and the outside calls. Without that, write it first; the tool cannot replay anything otherwise.

Not sure where to start? `/ordering-bugs:ordering-survey` lists the flows that change state, ranks them, checks ten common mistakes, and drafts the guarantees. It has been tried only once, on one of our own test repositories: it took 3 minutes and 1.08 dollars at list price, and its list of suspected problems contained all 8 planted bugs.

## With GitHub Copilot

This does not need Claude Code. Copilot reads the code and writes the list of suspected bugs itself, and the tool checks it in the same way.

It has not been tried in Copilot itself yet. The installation steps follow the documentation of [Copilot CLI](https://docs.github.com/en/copilot/how-tos/copilot-cli/customize-copilot/plugins-finding-installing) and [VS Code](https://code.visualstudio.com/docs/copilot/customization/agent-plugins). As a stand-in, Claude Code with Sonnet 5.6 at `medium` effort followed the same skill by itself, twice on each of the two modules [below](#results). It found all 10 planted bugs each time, without false reports, in 3 to 5 minutes and for 0.55 dollars on average at list price.

For Copilot CLI, install the plugin from a shell:

```
copilot plugin marketplace add hirunefu/ordering-bugs
copilot plugin install ordering-bugs@ordering-bugs
```

In VS Code, run "Chat: Install Plugin from Source" from the Command Palette and enter `https://github.com/hirunefu/ordering-bugs`. If your organization does not allow plugins, copy the skills instead. Copilot CLI and VS Code both read this directory:

```
git clone https://github.com/hirunefu/ordering-bugs
mkdir -p ~/.copilot/skills
cp -R ordering-bugs/skills/* ~/.copilot/skills/
```

To share them with everybody who works on a repository, copy them to `.github/skills/` there.

Then start Copilot in the root directory of your Go module, in agent mode in VS Code, and ask:

```
Use the /ordering-bugs skill with GUARANTEES.md terraform ./services/orders/...
```

In VS Code the name of a skill from a plugin starts with the name of the plugin: `/ordering-bugs:ordering-bugs`. `/skills list` in Copilot CLI shows whether the skill is there and under which name. Unless you have allowed it already, Copilot asks before it runs `go run`. The results are the same files in `ordering/`. To find flows to start with, use the `ordering-survey` skill in the same way.

What is different:

- You choose the model in Copilot. The options of `find` do not apply.
- The table with the results below does not cover this way.
- The code goes to Copilot instead of Claude Code. The skill tells Copilot to read only `ordering/question.md`, which holds what the tool has packed, but nothing keeps it from opening other files.
- The tests run in the same sandbox as below. Copilot CLI has a sandbox of its own, which is off by default. If it is on, the one of this tool may not start inside it.

## What leaves your machine

`find` sends the packed text to Claude through your own Claude Code, with the account or cloud provider that it is set up with. The conversation is not saved on your machine. Look at it first:

```
go run <this repository>/skills/ordering-bugs/scripts/ordering.go pack GUARANTEES.md terraform ./services/orders/...
```

In the directories that you name, files whose names suggest state or secrets are skipped, but nothing looks at the contents. Do not name files with secrets.

`find` runs the test that Claude wrote without you seeing it first. It does so in a sandbox (`sandbox-exec` on macOS, bubblewrap on Linux): no network, no writing outside a temporary directory, no reading in your home directory. If the sandbox does not start, `find` stops before it asks Claude. Read `replay_test.go` before you run the tests yourself or commit them.

- On Linux, only the tests of this repository have been run, on Ubuntu 24.04 and 26.04, and not yet `find` with Claude. With its default settings, Ubuntu 24.04 does not let bubblewrap start. `sudo sysctl kernel.apparmor_restrict_unprivileged_userns=0` changes that until the next boot, but it lifts the restriction for all other programs too.
- It has not been tested with the sandbox of Claude Code itself switched on. If that gets in the way, run `find` from a shell.

## Results

Measured on 31 December 2026 with Claude Code 2.1.358 on two Go modules of about 3,600 and 4,200 lines: a wallet and a clinic, each with five services, fakes for Spanner, Pub/Sub and BigQuery, Terraform files and ten planted bugs. Each setup ran five times on each module, so there were 100 bugs to find. What counts as success was written down before the first run, and the tool was frozen before its author had seen the modules.

| Setup | Found | False reports | Right cause | Cost, all 10 runs | Time, all 10 runs |
|---|---|---|---|---|---|
| Claude Code alone, Opus 5.6, `medium` | 100 | 0 | 100 | $13.96 | 65 min |
| Claude Code alone, Sonnet 5.6, `medium` | 100 | 0 | 100 | $6.53 | 39 min |
| Claude Code alone, Sonnet 5.6, `low` (added after the result was known) | 100 | 1 | not judged | $5.80 | 31 min |
| This tool, Opus 5.6, `low` | 100 | 0 | 100 | $10.02 | 47 min |
| **This tool, Sonnet 5.6, `low` (the default)** | **100** | **0** | **100** | **$4.27** | **35 min** |

- The default costs 0.31 times as much as Claude Code alone with Opus 5.6 (95% interval 0.27 to 0.36). Most of that comes from the cheaper model and the lower effort. Against Claude Code alone with Sonnet 5.6 and `low`, the tool costs 0.73 times as much (0.65 to 0.82) and takes as long.
- Costs are computed from list prices with the prompt cache that lasts five minutes. They cover the tool only. The Claude Code session that calls it adds its own turns, 0.06 dollars with Sonnet 5.6 and 0.14 with Opus 5.6 in a new session, and more in a long one. With the 0.14 dollars, little is left of the advantage over Sonnet 5.6 alone, so run the tool from a shell if cost matters.
- Every setup found every bug, so the modules were too easy to show whether the tool misses more than Claude Code alone on harder code.
- The modules were written by a model and the bugs were planted. Real code will differ.
- The tool says little about problems that break none of your guarantees. In the clinic module, Sonnet 5.6 alone noticed in 3 of 10 runs that an outbox job sends every event again and again, which nobody had planted, and in 6 of 10 a missing BigQuery permission in Terraform. The tool mentioned neither.

## Limits

- The random search is a sample, not a proof. "Nothing left" means that nothing was found in the time given.
- Claude decides how to judge a guarantee. Read `replay_test.go` before you rely on it.
- Fakes behave the way you wrote them. The real Spanner, Pub/Sub and BigQuery are never touched.
- The code has to fit into one request. Take one flow at a time.

## License

[MIT](LICENSE)
