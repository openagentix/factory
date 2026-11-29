# Changelog

All notable changes are written here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Releases use [semantic versioning](https://semver.org/) and a git tag `vX.Y.Z`. The changelog is updated before a release is made.

There is no release yet. While the version is 0.x, minor releases can change interfaces.

## [Unreleased]

### Changed

- The evidence bundle takes the worker's name, version, model and usage from the factory, never from what the worker wrote about itself.
- A task with no stored level now reads as off and not set. Before, it read as level 2.
- At start, only a run that was working is cut off. A run that was verifying or publishing is left to be continued.
- An old database is upgraded when it is opened. An old failed run becomes `bad_result`, or `cut_off` if a restart cut it off. An old held run becomes `read_failed`.
- Decision record 0004 now fixes the replies, the refusal codes and sentences, the idempotency key, the undo preview and the answer text rules for the actions. Design only: the actions are not built.
- The audience is now small engineering teams first, then larger organisations. Solo founders who are not engineers are not the audience.
- Team work is part of the core design, and the v0.1 build order has a team basics step.
- The outcome view opens first for everyone. The engineering view is one deliberate step away.
- The wording on agent logins and plan terms is now one position, in record 0001, "Not settled".
- Design for OpenAgentix: the factory maps onto planned platform resources. Designed, not built.

### Fixed

- After a press that was done, the screen no longer shows the old picture with the button offered again.
- Approve pressed again after its label was removed by hand no longer queues the builds twice.
- A factory ticket that a person edited during a failed Approve is now refused with "This changed. Look again." and is not left behind.
- A press at the moment of stopping no longer races with the stop.

### Added

- The decisions of the run engine are built, and nothing carries them out yet. Given what was read from the store and the git host, they say which ticket may start, which must wait and why, when a person is needed, and which interrupted run to continue. They also write the fixed texts the factory posts, and the input file a run gets. Only the `implement` task is decided.
- Two new reasons for waiting: `machine_busy` and `waiting_dependency`.
- The factory can load its configuration from one commit: `.factory/factory.yaml`, the task files with the fixed task names, and the prompt each task names. It reads nothing else. A failed read or a file that is not valid stops the whole load. A task whose harness is not installed on the machine, or that the factory cannot serve yet, is loaded and marked as not able to run. Nothing uses the loader yet.
- `factory.yaml` now has `trustedLogins`, `claimExpiry` and `lockTickets`, as records 0001 and 0003 describe them. `trustedLogins` is required. The factory file and the task files now refuse YAML tags, anchors and aliases.
- One place decides which harness programs may start. It uses the program paths from the machine settings. The stub is offered only in the demo, and the demo offers only the stub.
- The store now holds what the run engine needs, and nothing uses it yet. A run record has a held reason, an end reason, a concurrency key, the commit it was built on, the subject of a review, its claim and the host's start time. At most one unfinished run can hold a key. Publish steps are stored as planned, then done with the host's id. Cut-offs, lost claims, attempts per ticket and per goal are counted, and a damaged row is named, never left out of a count. A goal's acceptance source is stored. Run ids are now time-ordered random ids.
- The factory can fetch a project's default branch. It fetches that one branch with the propose token into a new temporary repository, with no hooks, no redirects and no submodules, and within a time and a size limit. The head must equal the head the host reports. The history is then checked strictly, kept as one pack inside the size limit, and the factory's mirror moves only if it still has the value the caller read. Git's helper programs are stopped with git at a time limit. Work directories that a crash left are removed by a sweep. Tested with local repositories and a local test server only. Nothing calls it yet.
- The git host layer can now read the default branch name and head, tell who last put a label on an issue, and list the pull requests the factory opened. A list that is cut short, an answer from a repository that seems to have moved, a look-alike label name, and an actor that is `ghost` or a bot all give "unknown" or an error, never an answer. The fake git host now refuses a pull request whose head or base branch is missing. Built and tested on the fake and on a local test server. Not run against a real host, and nothing uses it yet.
- Accept, Cancel and Undo work in the demo. Accept asks once more before it acts. Undo is in a piece's detail panel: it first shows which changes would leave the holding area, then asks. Cancel is offered only when a merge started and did not finish. Each press is tied to the state the screen showed and is refused with a plain sentence when that changed. When the git host fails half way, the factory finishes or repairs the step by itself on its next round. Undo after Accept is not built.
- `internal/settings`, `internal/tokens` and `internal/redact`: the machine settings file with its two locks, the propose and accept tokens read from the system credential tool, and a filter that removes known secrets from text and streams. Nothing uses them yet. The token source is tested with a fake tool only.
- Three buttons work in the demo: answer a question, yes or no on a risky change, and approve a plan. Each press is checked against what the screen showed, and is refused with a plain sentence when that changed. Accept, Cancel and Undo are not built.
- `oxf run --demo`: the first thing to watch. It serves the Floor screen for a made-up project on a fake git host, on this machine only, with no login and no token. Real factory code moves the line: the runner with a stub agent, the checks, the machine gate and the holding area. The second opinion is scripted and marked so. Every printed line starts with `DEMO`. The story waits where a person would act. If the real code does not do what the story expects, the story stops and says so. `--once` plays the story and exits. Build it with `make web` and `make build-web`. It proves nothing about a real job.
- `internal/floor/collect`: fills the Floor's read model from the run store, the git host and the holding area. A source that fails is shown as "could not read". So is a git host that does not list a goal or ticket that a run or a change in the holding area names. One case stays unseen: a host that stops listing a ticket whose changes were all accepted.
- Design only: a document-project example, a standing planted-defect test, tries and usage per accepted change, a rerun of failed checks, a scan for secrets and new dependencies, an agent guide written at onboarding, and a lead-time baseline.
- The web app, first part: the Floor, Needs you and Goals screens, built to the approved design and fed by the read model. They show the signal, the line with its seven stations, goals as lanes and what needs a person. A source that is not built or could not be read says so and never shows a number. Every update from the server is checked as a whole; a bad one is refused and the last good picture is marked with its time. Action buttons are shown switched off. The other six screens say they are not built. It is built with `make web` and is not in a plain `go build`. It has been shown with sample data only.
- Design only: notifications for what needs a person, live activity of the agent on this machine, failed checks going back as the next instruction, the next workspace prepared early, and a question that blocks only its own ticket.
- `internal/server`: the local web server. It listens on this machine only. Every data route needs the key made at start. It checks where each request comes from, limits request size and time, caps open connections, and sends live events. No action routes yet, and it serves a placeholder page until the web app is built. Known limits are in the package documentation.
- `internal/floor`: the read model of the Floor screen. One pure function turns plain input values into one snapshot: the signal lamp and its word, five gauges, seven stations, pieces, goals, calls and the shift log. The screen never shows an unknown source as a number, as moving or as a green lamp. It is pure and not wired to a server yet. Record 0004 now matches it.
- `internal/staging`: the holding area. It rebuilds the staging branch from the default branch plus each passed change, one commit per change, and checks every step again. A change that conflicts, fails a check, breaks a working acceptance line or touches a protected path is taken out with a reason. Accept takes the exact state a person saw. While an Accept is pending nothing changes. Undo takes a change and what depends on it. A merge the factory did not start is noticed. Its state is kept in memory for now, and it is not wired to a command. Known limits are in the package documentation.
- Decision record 0004, the web app and its read model: the approved Floor design (in `docs/design/`) and nine screens, a read model computed from existing records, live events, actions with the key on every data route and the web app on loopback only, the stack, fonts under the SIL Open Font Licence 1.1, demo marking and accessibility rules. The web app is now built alongside the backend. Designed, not built. A proposal.
- Parts the staging branch will need: `internal/repo` can replay one change onto another base with no working directory and reads commit headers in git's own order; `internal/gate` can say whether a sealed decision passed one exact change and for which task; `internal/githost` refuses to push staging when staging is the default branch, and refuses branch names that differ from it only by case or that have a part starting with a dot.
- `internal/runner`: the local runner. It runs one work stage as a process in a plain workspace directory with a deadline, a scrubbed environment and no git host credential, then imports the files as one commit. The workspace is held by an opened directory, so an agent that swaps its directory for a link to another run's gets nothing. Known limits are in the package documentation. Not wired to a command yet.
- Decision record 0003, running on one machine and in a team: the `oxf init` and `oxf run` commands, machine settings, tokens from the operating system's credential tool, `trigger.json`, run record additions, a limit on cut-off runs, approving a goal by label, and the list of trusted logins with claims ordered by comment id. Designed, not built. A proposal.
- Design, not built: a list of trusted logins, claims across teammates' machines, and review on a different machine.
- Three rules the first build established, in record 0001 and `AGENTS.md`.
- The position on outside review services: the factory opens ordinary pull requests and does not depend on a review service.
- Design, not built: observe mode for rules, who-must-act notes, recorded undo for publish actions, and a spending limit per task kind.
- `internal/repo`: the factory's own bare git repository, with export and import of files through a plain directory, and a guard that refuses a repository holding any unknown configuration or layout entry.
- `internal/acceptance`: runs the acceptance checks of a goal and turns the results into three states: working, not working yet and could not confirm.
- `internal/gate`: the machine gate as pure decisions over values, where a blank or unknown value always means no.
- `internal/store`: run records and dial settings behind an interface, with a pure Go SQLite implementation. A finished run cannot be changed.
- `internal/harness`: adapters that start Claude Code and Codex unattended under a permission policy and read their events, a prompt renderer with the unattended contract, and a stub agent for tests.
- `internal/githost`: the fixed list of git host actions, with two tokens kept apart, a GitHub client and an in-memory fake.
- `internal/verify`: reads a change, enforces protected paths, runs checks on a clean copy, rates risk by rules and builds the evidence bundle. It works only on a repository the factory created.
- The core record now says how the factory keeps its own repository and how changes to the factory are reviewed, from what the first build showed.
- Design document for OpenAgentix Software Factory (`docs/design.md`), a draft. Nothing in it is proven by a run.
- Decision record 0001, core contracts, as one consolidated record: three moments for a person and an outcome view in plain words; acceptance checks written before building that the builder cannot change; a machine gate of verify, independent review and rule-based risk; a staging branch that is rebuilt on every event, with Accept and Undo; a propose token and an optional, separate accept token; interactive planning with no limit, then unattended work; quick and standard lanes; methods including installed plugins; the dial with autopilot as the default; trust from outcomes after Accept; trajectory per goal, with off course re-planned with the person. A proposal.
- Decision record 0002, threat model for the single-machine factory, matching record 0001. A proposal.
- Go package `internal/api`: shared types for the factory configuration, task files, run records and worker results, with strict parsing and validation. Unit tests included. It matches record 0001: result, issues, review and acceptance manifest files, acceptance states, task method, permissions and autonomy ceiling, factory risk paths, run record and evidence bundle, run phases and dial levels. Examples under `examples/` cover every file type.
- `oxf version`, the only command in `cmd/oxf`.
- `Makefile` targets `test`, `lint` and `build`.
- Community and governance files: Apache-2.0 licence, code of conduct, contributing guide with DCO sign-off, governance, maintainers, security policy, adopters list, roadmap, and a guide for AI coding agents (`AGENTS.md`).
- Issue and pull request templates, label list, code owners, Dependabot configuration, and the `ci` and `dco` workflows.
