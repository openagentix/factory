# 0003. Running on one machine and in a team

- Status: proposed, 2026-11-27. Designed. The first version on a real repository is built: `oxf init --repo` and `oxf run --repo`. It has run only against a fake git host and a stub agent. No run on a real repository is recorded.
- Scope: `oxf init` and `oxf run` on one machine, and teammates' machines sharing one GitHub repository, in the first release. Record 0001 is the authority. Where this record changes it, "Changes to record 0001" says so, and 0001 was edited to agree.
- **(call)** marks a call by the assistant, open to change. **(owner)** marks the owner's call.

## Part 1. One machine

### The commands

```
oxf init --repo owner/name
oxf run  --repo owner/name [--once]
oxf run  --demo [--once]
```

- `--repo` is the only repository the factory reads, fetches and writes, and the git remote is built from it. `spec.repository` in `factory.yaml` must be equal in ASCII lowercase, and the propose token must have push permission on it, or nothing runs.
- **`oxf init`** is run once by a person, per machine and data directory. It checks the settings, the tokens and the trusted list. For each task with no level it prints the level it would write, `min(2, spec.autonomy.ceiling)`, and writes them only after the person types yes at a terminal, or with `--yes`. It never changes a level that exists, so a task added later gets a level the same way. If the default branch has no `.factory/`, it prints starter files instead: a `factory.yaml` whose `trustedLogins` holds only the token's own user, read from the host, and task files for `acceptance`, `implement` and `review`. It writes nothing into the repository.
- **`oxf run`** never writes a level. `--once` runs one poll cycle and exits: 0 when it completed, 1 when a read failed or the start was refused, 2 for a usage error. Without `--once` it polls until a signal. On the first interrupt or terminate signal it starts nothing new, lets the run in flight finish its stage and be recorded, within the run's own deadline, and exits. That is not a cut-off. A second signal, a kill, a crash or a power loss cuts the run off.
- `--demo` uses the fake git host, the stub harness, no token and a new temporary data directory. Every printed line starts with `DEMO`.
- No other flags.

**Configuration** comes from the default branch only. Each cycle fetches it into the factory's own repository and reads fixed paths from that commit: `.factory/factory.yaml`, `.factory/tasks/<task>.yaml` and the prompts the tasks name. Never a local file, a working copy or another branch. A failed read or validation starts nothing. The prompts of the `builtin` method ship in the binary and are always available. Task files are never taken from the binary: a repository with no `.factory/` runs nothing, and a missing task file means that task does not run. Until `onboard` is built, a person commits `.factory/` by hand.

**Locks.** One `oxf` process per operating system user. Both commands first take an exclusive, non-blocking lock on `<config dir>/oxf/oxf.lock`, then read the settings, then lock `<dataDir>/oxf.lock`. A second process exits 1, so `oxf init` cannot run while `oxf run` holds the locks. One cycle at a time. **One run at a time per machine** in the first version. **(owner)**

### Machine settings

`<config dir>/oxf/settings.yaml`, where the config dir is what Go's `os.UserConfigDir` returns (`~/Library/Application Support` on macOS, `$XDG_CONFIG_HOME` or `~/.config` on Linux). Written by hand for now.

```yaml
apiVersion: factory.openagentix.org/v1alpha1
kind: MachineSettings
machineId: alice-laptop                  # 1 to 64 of A-Z a-z 0-9 . _ -, unique per login
dataDir: /Users/alice/.local/share/oxf   # absolute
harnesses:                               # one or two; stub is refused
  - { name: claude-code, path: /usr/local/bin/claude }
  - { name: codex, path: /usr/local/bin/codex }
# webPort: <port>                       # optional; 1024 to 65535, the web app's port on 127.0.0.1 (record 0004)
```

- Strict: an unknown or missing field, a duplicate harness or a relative path stops the start.
- The file must belong to the user and not be writable by group or others.
- A value that every machine of a team must share, such as the claim expiry, belongs in `factory.yaml`, not here.

### Tokens

From the operating system's own credential tool, behind one interface, with no new dependency. **(call)**

| System | Read | Store, by hand |
|---|---|---|
| macOS | `/usr/bin/security find-generic-password -s oxf -a <account> -w` | `security add-generic-password -s oxf -a <account> -w`, `-w` last so it prompts |
| Linux | `/usr/bin/secret-tool lookup service oxf account <account>` | `secret-tool store --label=oxf service oxf account <account>`, from standard input |

- The account is `<owner>/<name>/propose` or `<owner>/<name>/accept`. **(call)** The tool path is fixed, so `PATH` is not used. Tests inject a fake tool.
- The propose token is required. The accept token is optional, and its absence is never an error. A missing or failing tool, or a missing propose token, stops the start.
- The token is read from the tool's output. It never appears in an argument list, a log, an event, the database or an error.
- Never from an environment variable, never from a file. No fallback.
- The accept token is refused when it equals the propose token, or when the propose token cannot be read at that moment. One token stored twice would give a worker a credential that can merge.
- The tool gets a fixed, small environment. On Linux it gets no `HOME`.
- On macOS only exit status 44 with no output means "not stored". On Linux exit status 1 with no output and no error text means "not stored". Anything else is a failure.

**Directories.** Every directory above the config directory and the data directory is checked. It must belong to the user or to root. One that others can write to is refused unless it has the sticky bit. One that its group can write to is also refused, with two exceptions: it has the sticky bit, or it belongs to the user and its group is the user's primary group and has the same name as the user. Only the name is checked, not who is in the group. A symbolic link is refused unless root owns it. The config directory and the data directory are never links. `webPort` is written as a plain decimal number with no leading zero.

**Redaction.** The filter is given the token values. It replaces them in text and in streams, also when a value is split across writes. It does not know encoded forms of a token, such as base64. A filter cannot learn a new value after it is made. So this is a rule for the code that will use it, not built yet: a stream is opened only after every token it could carry was read, and when the accept token is read later (record 0002), the filter and its streams are made again.

On macOS the first read after login can show a dialog, which stalls an unattended start. On Linux the tool needs a desktop secret service, which a headless server usually lacks. Headless Linux and other systems are not supported yet.

### `trigger.json`

Written by the orchestrator to `/factory/in/trigger.json`. Never read back.

```json
{
  "schemaVersion": 1,
  "run": "r_01JDQ8Z3K4M5N6P7Q8R9S0T1V2", "task": "implement", "attempt": 2,
  "trigger": { "kind": "issueLabeled", "ref": "#42" },
  "goal": { "number": 40, "criteria": [ { "id": 1, "text": "A customer can move a booking to another day" } ] },
  "ticket": { "number": 42, "title": "Move endpoint", "body": "Let a customer move a booking.", "truncated": false, "criteria": [1] },
  "answers": [ { "question": "Keep the old endpoint?", "answer": "Yes, for one release." } ],
  "rework": { "previousRun": "r_01JDQ7...", "reason": "check_failed",
              "checks": [ { "name": "test", "exitCode": 1, "timedOut": false } ],
              "reviewPoints": [ { "severity": "minor", "text": "The error message is vague", "file": "internal/booking/move.go" } ] }
}
```

- `trigger` is the same as in the run record of 0001.
- Every `title`, `body`, `text`, `question`, `answer` and `reviewPoints[].text` is untrusted. The prompt marks it so. `reviewPoints` has the schema of `points` in `review.json`.
- `body` is cut at 32 KiB, and `truncated` says so. **(call)** `answers` holds only answers that count (Part 2).
- `rework` is `null` on a first attempt. `reason` is one of `check_failed`, `protected_path`, `acceptance_regressed`, `review_disagrees`, `person_said_no` (record 0004), `no_change`, `bad_result`, `deadline`, `pull_request_closed`. It never holds check output.

### Run record additions

| Field | Meaning |
|---|---|
| `id` | Now a time-ordered random id (ULID style) made on the machine, so run ids are unique across machines |
| `heldReason` | Required in `held`, empty otherwise. One of `cap`, `throttle`, `staging_frozen`, `level_unset`, `level_off`, `level_guided`, `read_failed`, `key_busy`, `untrusted_trigger`, `too_many_cut_offs`, `needs_human`, `goal_not_approved`, `paused` (record 0004: Pause the line on this machine), `machine_busy` (one run at a time on this machine), `waiting_dependency` (a dependency or the acceptance manifest is not in staging yet) |
| `endReason` | Required in `failed`. A `rework.reason`, or `claim_lost`, `goal_not_approved`, `cut_off` or `no_process` |
| `concurrencyKey` | The resolved key. At most one unfinished run holds a key |
| `input.base` | The full commit id the work was built on |
| `input.subject` | For `review`: `{ run, commit, attempt }` of the subject |
| `claim` | `{ comment, released }`: the claim comment id, and whether its release was posted |
| `startedOnHost` | The host's time when the run started |

At start, before the first cycle:

- A `working` run is cut off. A `verifying` run is verified again from its stored commit. A `publishing` run continues its steps from the record.
- A finished run whose claim was not released is released now.
- A `working` run with no live process while `oxf` kept running ends `failed` with `no_process` and uses an attempt.

How the store keeps these (`internal/store`, built, not yet used):

- `heldReason` and `endReason` are empty outside `held` and `failed`. An unknown code is invalid.
- A run id is 1 to 31 characters with no dot, so `<run id>.<slot>` always fits a marker.
- `concurrencyKey`, `input.base`, `input.subject`, `input.promptHash`, `startedOnHost` and the claim comment are set once. One change is allowed for the key: from empty to a value, for a run that was held with `key_busy`. A queued or held run with a key holds that key. A run held with `key_busy` is stored with no key.
- `startedOnHost` is refused before the `working` phase.
- An ended run cannot change. The one exception is recording that its claim was released.
- Publish step kinds are `push`, `open_pr`, `comment` and `label`. The plan of a run is stored once; a different plan for the same run is refused.
- Every read compares the stored body with the stored columns. A row that does not agree is damaged. A damaged row is named in every list and count, and a ticket with one is held. A damaged unfinished row can be ended by a logged repair call. It then counts as an attempt if it had started, frees its key, and is listed apart.
- Counts of cut-offs and lost claims are reset by a logged call. The reset never changes attempts.

### Cut-off runs

A cut-off run still uses no attempt, as 0001 says. A separate limit is added: **three cut-offs per ticket, then `factory:needs-human`.** **(call)** Why: the agent runs as the same user as `oxf` and can stop it, so without a limit each stop is a free try.

- Every cut-off counts, whatever stopped the factory. The factory cannot tell who sent a signal. An ordinary stop is harmless because the first signal lets the run finish its stage (see The commands).
- Three `claim_lost` endings on one ticket hold it the same way.
- The counts are in the store. They reset only when a trusted person removes `factory:needs-human`.
- The cost: a laptop that sleeps often stalls a ticket sooner.

### The dial

- Only `oxf init` writes a first level. A missing or unreadable level means the task is held with `level_unset`. A lost store never means autopilot without a person seeing the levels and confirming them. `store.GetLevel` returns the default level for a missing row today; that must change.
- Level 1 (guided) is the engineering profile by design. **Interim limit:** until a guided output can be approved, a task at level 1 starts no work (`level_guided`).

### Labels

| Label | On | Counts when added by | Means |
|---|---|---|---|
| `factory:needs-human` | A ticket | The factory or a trusted person | The ticket stops for a person. A trusted person removes it to let the factory try again |
| `factory:approved` | A goal | A trusted person | The person confirms the acceptance lines. The plan is approved |
| `factory:ready` | A ticket | Any trusted person's login | The ticket may be claimed. A machine acts as its person |
| `factory:claimed` | A ticket | Anyone | A hint for people and for cheap filtering. It never decides a claim; only markers do |

- The **effective state** of a factory label, `factory:goal` included, is its state after its latest event by a trusted person (Part 2) or the factory, read from the issue's events. An add or removal by anyone else changes nothing for the factory, which restores the label on the host to the effective state at its next cycle.
- The label alone never starts a run. At claim time the claiming machine checks again the dependencies, the acceptance manifest, the cap, and that the goal is still approved.
- Removing `factory:needs-human` resets the cut-off count, never the attempts. When attempts run out, 0001's off-course rule applies.

### Approving a quick-lane goal

Until the web app exists, the goal issue body holds:

```markdown
## How we will know it works

1. A customer can move a booking to another day.
2. The customer gets an email after a move.
```

and a trusted person adds `factory:approved`. Parsing:

- `\r\n` and `\n` are accepted. Nothing else is changed first.
- Exactly one line equals `## How we will know it works`. The section runs to the next line starting with `#`, or the end.
- The section holds only blank lines and one to three lines starting `1. `, `2. `, `3. ` in order, each with 1 to 200 characters of text: printable characters only, the plain space as the only space, no leading or trailing space, no `<!--` and no `-->`. This refuses control and format characters, so an emoji that needs a joiner or a style selector, and text that needs a zero-width non-joiner, cannot be used in a line.

The factory reads, in one GraphQL response, the body, its `lastEditedAt` (null means never edited, so the creation time is used) and the label events with actor and time. The goal is approved only when it is open, `factory:goal` and `factory:approved` are in effect, the latest add of `factory:approved` is later than the body's last edit, and the section parses. A failed, partial or capped read means not approved.

- The lines are recorded from that same response, and never rewritten. On approval the factory posts one comment that repeats them exactly: "These are the lines the factory will build to:" and the list.
- Anything else means not approved. The factory posts one fixed comment per add of the label, "These lines could not be read, so the goal is not approved", and starts nothing.
- Removing `factory:approved`, or closing the goal, holds every unfinished ticket of the goal (`goal_not_approved`). Nothing already combined is undone.
- Adding the label again resumes with the recorded lines if the body's lines are unchanged. If they differ, the add is refused with one fixed comment: changed lines need a new goal.
- A run checks that its goal is still approved before each publish step, as it checks its claim. If not, it ends `failed` with `goal_not_approved`, uses no attempt and publishes nothing more.
- The echo comment and every fixed comment pass the same safe-text rule as other factory comments: no mentions, no closing keywords.

### When an agent ends with a question

**(owner)** The run ends `needs_human` and uses an attempt, as 0001 counts work-stage starts. That ticket stops and is labelled `factory:needs-human`. The questions go in one comment on the ticket issue, in a code block, with the run marker. Other work goes on.

The answers are the unedited comments by a trusted person on that ticket after the question comment and before the removal of `factory:needs-human`, read from the question's comment id onward. A comment whose last line is an `oxf:` marker is never an answer, except the `oxf:answer` marker the web app posts: that comment is an answer when its author is a trusted person and it is unedited (record 0004). Each one is one `answers` entry, with `question` set to the text of the question comment. If the label is removed and no answer remains, the factory puts it back with one fixed comment, "No answer was found", and starts nothing.

### Publish steps

Before each side effect the step is stored `planned`, with its slot. After it, `done`, with the host's id for what it made. Never `done` without one. The store is the main guard against a second post. On resume a `planned` step is done again:

- Push `factory/<run id>`: the recorded commit again.
- Pull request: update the open one for that branch. If a recorded one is now closed, the run ends `failed` with `pull_request_closed`, uses the attempt, and the ticket takes its normal rework path.
- Comment: the last line is `<!-- oxf:run id=<run id>.<slot> -->`. After a crash between the post and the record, the factory searches its own comments for that marker, from the run's `startedOnHost` onward.
- Label: repeating it changes nothing.

An answer posted from the web app has no run slot. It is found again by its exact body, by the propose token's user and unedited, after the question comment (record 0004).

Before each step the run checks its claim (Part 2). If the claim has expired or was lost, the run publishes nothing more. It ends `failed` with `claim_lost`, uses no attempt and releases. A branch already pushed is left, and named in the run record.

### The evidence bundle

- `worker` comes from the adapter the orchestrator started: its name, the version it read from the program, the model from the task file. `usage` comes from what the adapter read from the harness's event stream, with `source: harness`.
- `harness` and `usage` in the agent's `result.json` are its own report, never used as fact.
- The stub harness is refused outside tests and demo mode. A task file naming `stub` stops the start.

### The acceptance list

Designed, not built. Until the web app exists, one comment on the goal issue, updated after each staging state:

```markdown
How we will know it works, as of the latest version you can try:

1. A customer can move a booking to another day: Working
2. The customer gets an email after a move: Not working yet

<!-- oxf:run id=goal-40.list -->
```

Three states only: Working, Not working yet, Could not confirm. Plain words, never pull request, merge, diff, review, branch or commit. The factory finds the comment by its stored id.

### The first version on a real repository

Decided by the owner on 2026-11-29. The planner, the `acceptance` task, the review, the machine gate and the holding area are not wired to a real repository yet. Until they are, `oxf run --repo` does one thing: a ready ticket leads to one `implement` run, and that run ends in a draft pull request with the evidence, or in a comment with a fixed reason. These interim rules apply. Each one ends when the part it stands in for is built. None of this is built yet.

**A person may write the ticket. (owner)** This replaces, for now, the rule of 0001 that the factory creates each ticket and makes it ready when its goal's manifest is in staging.

- A ticket is an open sub-issue of an approved goal in the same repository. Its author must be a trusted person (Part 2), and so must the person who added `factory:ready`.
- The ticket's title, body, author and parent are read in one response with its label events. The ticket counts only when its body was last edited, and its title last changed, before the latest add of `factory:ready` by a trusted person. A failed, partial or capped read means the ticket does not count. If the host cannot give the time of a title change in that response, the ticket does not count until a real run shows how to read it.
- The factory reads no machine-read block from such a ticket. It has no dependencies, and its criteria are all the lines of its goal. The ticket text is still untrusted in the prompt.
- Why: the planner is not built, and this gets a first real run sooner. The cost: a trusted person can start work on a ticket that does not match the goal's lines.

**No checks for the acceptance lines yet. (owner)** This replaces, for now, the check that the acceptance manifest is in staging before a ticket starts.

- A goal has no acceptance manifest. Every line is "could not confirm". This is the rule of 0001 for when the `acceptance` attempts are used up, applied from the start.
- The comment that repeats the approved lines gains one fixed sentence after the list: "The factory has no checks for these lines yet. It will build, and it could not confirm any of them." The evidence says the same. The acceptance list comment is not posted in this version.

**The work is built on the default branch.** This replaces, for now, the staging state of 0001. Nothing is in the holding area, so a worker gets the files of the default branch commit that the cycle fetched.

**The draft pull request goes into the default branch.** This replaces, for now, the rule of 0001 that an agent pull request goes into `factory-staging`. The factory does not rebuild `factory-staging` yet, so a pull request into it would show old changes and could not be used. No `factory-staging` branch is needed in this version.

- The evidence shows the gate as `pending`. No review and no gate has judged the change. The pull request stays a draft. The factory combines and accepts nothing.
- **The factory has its own account on the git host. (owner)** The propose token belongs to that account, not to a person's account. The account is on the trusted list, as Trusted logins (Part 2) asks, so that its claims and markers count. It is never a trusted person: a ticket it wrote, a label it added or removed, an approval or an answer from it counts only as the factory's own act, never as a person's. The factory itself adds only `factory:needs-human` and its fixed comments. Why: the agent runs as the same user as `oxf` and could find the token. With its own account and the protection of check 5, a found token cannot merge a change that no other person approved at its latest commit.
- To use the work, a person marks the pull request ready, approves it and merges it. Commits are still made under the factory's author name; the factory's account only pushes and posts. The factory cannot merge it: it has no accept token in this version, and the default branch needs an approval from someone other than the author.
- Any person with write access can approve and merge. The trusted list does not limit who merges. No risk rule ran, so a change that edits an existing test is not flagged as high risk.
- Verify still runs before anything is pushed. A change to a protected path ends with a fixed comment and is never pushed. `oxf run --repo` refuses to start when `.github/**` is not in the protected paths, because no high-risk question exists in this version.
- The repository's CI runs code the agent wrote, on a branch of the same repository, with whatever secrets the repository gives such pull requests. Run this version only on a repository whose pull request workflows have no secrets that matter.
- A failed verify is a new attempt while attempts last, as 0001 says. When they are used up, the ticket gets `factory:needs-human`. `fix-ci` does not run in this version.
- The open pull requests that count toward the cap are the factory's own, from a `factory/` branch into the default branch or into `factory-staging`.

**`factory:needs-human`.** No part of the factory removes this label in this version. The web app is not used on a real repository yet. A removal by the factory's own account never counts, because an agent that took the token could make it (Limits).

**What a run posts.** A cut-off run and a run that ended with `no_process` have no publish steps. A run that ends with `claim_lost` or `goal_not_approved` publishes nothing more, as Publish steps says. Such a run posts nothing except the release of its claim. When a limit is reached, the label and its one comment come in the next cycle.

**Public repositories. (owner)** They are allowed. On a public repository this replaces Locked conversations (Part 2) for now, because locking is not built.

- The access control is the allow list, `spec.trustedLogins`. Only a person on that list, with write access, can make a ticket ready, approve a goal, answer a question or remove `factory:needs-human`.
- A label or a comment from anyone else never starts work, approves or answers. It can still delay or block a ticket: a flood of comments can cut the list the factory reads, and a cut list holds the ticket. If a reaction or hiding a comment counts as an edit on the host, an outsider could also void a claim or an answer. That is not tested (Not settled). `oxf run` prints this as a standing warning at start on every public repository, whatever the number of trusted logins.
- On a public repository `oxf run` starts only when `spec.lockTickets` is `false`. With it on, the factory refuses to start and says why, because it cannot lock.
- Visibility is read from the host at start and in every cycle. Unknown visibility is treated as public. A change of visibility stops new work until the next start. A run reads visibility again before each publish step. If it has changed, the run publishes nothing more and ends `failed` with `goal_not_approved`. **(call)** A reason of its own would be clearer and can come later.
- Everything the factory posts is public there: the machine id in a claim, the evidence in the pull request, the fixed comments. The redaction filter removes only the token values it knows. A public repository should use an API key for the harness, as 0001 advises.

**The commands in this version. (call)** `oxf init --repo` and `oxf run --repo [--once]` are built. They differ from The commands (Part 1) in these points.

- `oxf init` creates no labels. It reads the seven fixed labels and stores their ids. When one is missing it refuses and lists the labels to create by hand. It never replaces stored ids that differ.
- `oxf init` prints what it will write, then writes only after the yes: the file that ties the data directory to this one repository, the store, the local copy of the repository, the label ids, the levels, and the pause flag when it was unset. Before the yes it makes only the data directory and its lock file. Standard input that is not a terminal refuses without `--yes`. A data directory tied to another repository is refused.
- The starter files are a `factory.yaml` and one task, `implement`, with its prompt. The trusted list in it holds the factory's account. A person adds the people.
- `oxf run` needs a data directory that `oxf init` tied to this repository, with its store and its local copy in place. If one is missing it refuses and says to run `oxf init` again, which rebuilds what is missing.
- The checks at start run again before every start of a run, on the configuration of that cycle's commit and on the host as it is then. If one fails, nothing starts in that cycle and one line names the check. A run starts only on the commit whose configuration passed.
- If the visibility read from the host differs from the one at start, no new work starts until `oxf run` is started again. A visibility that cannot be read refuses that start and is read again in the next cycle.
- `--once` runs cycles until no run is working, being checked or being published, then exits. One cycle would leave a run half done. It exits 0 only when every cycle read the host cleanly, every start check passed and no run ended failed or cut off. Otherwise it exits 1 and the last line says why. A signal during `--once` exits 1.
- Without `--once`: exit 0 after a first signal, 1 for a refusal at start, a second signal or an unexpected fault, 2 for a usage error.
- After the first signal the run in flight records its stage and stops there. A run that was about to publish waits, and the next start goes on with it. The pull request does not open before the exit.
- The wait between cycles is `spec.pollInterval` of the checked commit, never under 30 seconds and never over 10 minutes.
- Every printed line is cleaned of control characters and then passed through the redaction filter. A fault inside `oxf` prints one fixed sentence, and a cleaned and redacted trace goes to `panic.txt` in the data directory.
- `oxf --version` prints the version.

**Checks at start.** `oxf run --repo` refuses to start unless all of these hold. A check that cannot be read counts as failed.

1. The machine settings and the two locks.
2. The propose token is in the credential store, and its user can push to the repository.
3. `.factory/factory.yaml` and at least one task that can run here load from the default branch, and `spec.repository` is this repository.
4. Each login on the trusted list has the listed id on the host, and the token's user is on the list.
5. The rules on the default branch that the propose token can read show that the branch cannot be updated without an approving review of the latest push, from someone other than the pull request's author and the latest pusher. A new push removes earlier approvals, and administrators have no bypass. If the token cannot read the rules, the start is refused. This is a refusal here, not a warning, because the draft goes into the default branch. The factory cannot see who else has a bypass. That is a limit.
6. The visibility and `lockTickets` rule above.
7. A level was written for the task by `oxf init`.

**By hand, before the first run:** an account for the factory on the git host with write access to the repository, its propose token in the credential store, the machine settings, `.factory/factory.yaml` and `.factory/tasks/implement.yaml` on the default branch, `oxf init`, and the protection of check 5 on the default branch.

## Part 2. A team

### Trusted logins

```yaml
spec:
  trustedLogins:              # required, 1 to 20
    - { login: alice, id: 1001 }
    - { login: bob, id: 1002 }
  claimExpiry: 2h             # default 2h
  lockTickets: true           # default true
```

- A missing or empty list is a validation error that stops the start. Nobody acts. Never everyone, never the token's own user.
- `login` is 1 to 39 ASCII letters, digits and `-`, with no `-` at either end and no `--`. `id` is the account's numeric id, above 0. No duplicate login or id. Logins are compared in ASCII lowercase, never with Unicode case folding.
- Bots and placeholders are refused: any login with `[bot]`, and `ghost`. At start the factory reads each id from the host. A login that does not match its id, or an account that is not a user, stops the start.
- The token's own user must be on the list, by id, or the start is refused.
- `onboard` may change `.factory/`, as 0001 says, but never `spec.trustedLogins`, `spec.claimExpiry` or `spec.lockTickets`. A change to those by any agent run fails verify. Only a person changes them, and a change takes effect only after Accept.

A **trusted person** is on the list, matched by id, and has write permission.

### Which comments count

A marker, an answer or an approval counts only when its author is a trusted person and it was not edited. A marker's body must also be exact. Anyone else's marker is plain text. An answer or approval from someone with write access who is not on the list is shown as context and does not count. **(owner)**

Edits are judged by GraphQL `lastEditedAt` of each candidate comment, read in one query. It is meant to change on body edits only. If a real run shows that a reaction or hiding a comment changes it, markers move to a hard lock, such as a ticket branch pushed without force, before team mode is used on a public repository. Until a recorded trial confirms it, team mode on a public repository is not proven, and `oxf run` on a public repository with more than one trusted login prints a standing warning at start: markers may be voidable by outsiders.

### Claims

```
Claimed by a factory run.

<!-- oxf:claim machine=<machine id> run=<run id> -->
```

```
Claim released by a factory run.

<!-- oxf:release machine=<machine id> run=<run id> -->
```

- Exact bodies, single ASCII spaces. An extra field, such as a time, is not a marker.
- A claim is **live** while it counts, its creation time plus `claimExpiry` is after the host's time, and no later release by the same login names its machine and run.
- **The lowest comment id among live claims wins.** Creation time is used only for expiry.
- After posting, the factory reads, waits five seconds and reads again. **(call)** It has won only when both reads agree and the winning marker names its own machine id and its own run id, and its author is its own user. A second machine of one login with the same `machineId` is that person's error; the run id still stops a double build.
- **The loser releases at once**, or its dead claim would win after the winner releases.
- **Every run releases its claim when it ends**, whatever the outcome. A release that fails is retried at the next start, from the run record.
- A run checks its claim again before work and before each publish step.
- Its own claim missing from a read is an error, never "free".
- Only the claimer's own login may release. One teammate cannot free another's ticket yet; a crashed machine's claim ends by expiry.
- The staging claim (not built) will follow the same rules, on the staging pull request, and its conversation is locked the same way.

**Expiry.** `claimExpiry` is in `factory.yaml`, so every machine agrees. Default 2 hours. **(owner)** It must exceed the longest task deadline plus 30 minutes, for verify and publish, or validation fails. Time is the host's: the `Date` header of the list response, and a missing header is an error. A time inside a marker is never read, and the local clock alone is never used.

### Reading markers

Comments are read ascending, with `since` at the host's time minus `claimExpiry` minus five minutes. A permission call is made only for authors on the list, at most 20, cached up to five minutes. A read that hits the page or size cap is an error: the ticket is blocked, never built twice.

The cost: the host has no author filter, so every comment in the window is downloaded. A flood costs rate limit and can block a ticket until it is locked.

### Locked conversations

With `lockTickets` (on by default; `false` turns it off), on a public repository the factory locks each ticket it creates, and the goal issue once it is approved. Then only collaborators with write access can comment. A failed lock call holds the ticket or the approval; the factory never goes on unlocked. This stops floods and hidden text from people without write access. It does not stop writers who are not on the list, edits of old comments, or reactions, and outsiders lose a place to comment.

### Commits and logins

A commit a teammate's machine makes is signed off in that teammate's own name, from their own git configuration. No machine signs off for another person. No login or token leaves a machine.

## Changes to record 0001

1. **Triggers**: an event counts only from a trusted person or the factory, not from any writer. This resolves the contradiction with "Team work".
2. **Claims**: lowest comment id wins, not the earliest marker, and the marker must name this machine and run. Every run releases its claim. `factory:claimed` is a hint only. The expiry moves to `factory.yaml`, default 2 hours. The staging claim follows the same rules.
3. **`maxAttempts`**: three cut-offs, or three `claim_lost` endings, per ticket stop it.
4. **Questions**: the ticket stops until a trusted person answers on the ticket and removes `factory:needs-human`. No run waits.
5. **The dial**: only `oxf init` writes a first level; a missing level holds the task. Level 1 starts nothing for now.
6. **Run record**: run ids are unique across machines, new fields, and `held` and `failed` have reason codes.
7. **Worker contract**: `worker` and `usage` in the evidence never come from `result.json`.
8. **Propose token**: it may also update its own comments and lock the conversations named above.
9. **Configuration**: task files never come from the binary; a repository with no `.factory/` runs nothing. The `factory.yaml` example has the new fields.
10. **Protected paths**: no agent run, `onboard` included, may change `spec.trustedLogins`, `spec.claimExpiry` or `spec.lockTickets`.

## Limits

- Designed. The first version on a real repository is built, and the two commands use the machine settings with their locks, the token source and the redaction filter. No rule here is tested by a run on a real repository. The token source has been tested with a fake tool only, never with the real credential tool.
- On Linux, "not stored" is told from a failure only by exit status 1 with no output. Whether a dismissed unlock prompt looks the same is not checked. If it does, it reads as "no accept token", which gives less power.
- A directory above the settings or the data that a shared group can write to is refused. The message names the directory. A user known only through a network directory service, in a build without cgo, is treated the same way, because the group's name cannot be looked up.
- The guard test that keeps these packages from reading the environment or starting other programs is a source scan. It does not catch everything.
- One `oxf` per user and one run at a time: work is serial, one repository per machine.
- **A hostile agent running as the same user can read the propose token through the credential tool.** With it, it can do anything the token's trusted login can do on the host: approve, answer, claim, release, add or remove a label. It could also run `oxf init` itself. Running `oxf` under its own operating system user, or on a dedicated machine, narrows this. Neither is built. In the first version on a real repository the token belongs to the factory's own account. That account's labels, approvals and answers do not count as a person's. A found token can still claim, release, comment and add `factory:needs-human`.
- The cut-off limit holds against an agent that stops the factory. It does not hold against one that also takes the token, because it can remove the label as the token's user. Deleting the store also loses the count.
- The factory cannot tell who sent a signal. One signal from an agent only ends the factory after the run in flight finishes its stage. Two signals or a kill from an agent cut the run off, and that counts toward the three.
- Writers not on the list can edit or delete comments and cause wasted work. They cannot win a claim.
- Removing a login from the list does not revoke its token. The permission cache adds up to five minutes.
- A trusted person's own typed or pasted marker counts, because the person and their machine share a login.
- A dead loser that never released blocks the ticket until its claim expires. When `claimExpiry` is lowered, machines may disagree for one old expiry period and double work is possible; the check before each publish step still stops a double publish.
- A lost store can post a second acceptance-list comment.
- A machine's sign-off says its person takes responsibility. Whether that meets a project's own sign-off rules is for that project.
- **The read of one issue and the reads for the checks at start (`internal/githost`), built, used by `oxf run --repo` only against a fake git host so far.** A label event carries the label's current name, so a renamed label would rewrite history. The read therefore returns the id of each label, and the caller must match by ids it stored at setup, never by name. Storing them is not built. Only the newest 100 label and title events are read; when older ones exist, a factory label with no event among those 100 is unknown, and the caller must hold. An event by a deleted account, or of a deleted label, is returned as unknown and never counts for a trusted person or a factory label. Times have one-second precision: an edit in the same second as a label add counts as after it. Check 5 has two sources. With classic branch protection the token's user must not be an administrator, and such a user often cannot read the rules, so the start is refused. With rulesets the factory reads whether its own user can bypass, and cannot read who else can. A custom role that may edit rules without being an administrator is not noticed. Whether pull requests approved by the host's own automation satisfy the rule is not read. A stranger's pull request on a `factory/` branch blocks that branch until a person closes it. On a private repository on a free plan the host may not offer draft pull requests or these rules; this is not confirmed. One real issue was read with the query, read-only. Nothing else here has run against a real host.
- **Reads of the git host built so far (`internal/githost`), used by `oxf run --repo` only against a fake git host so far.** Who last put a label on an issue is read from the issue's events, in a second request after the issue itself, not in the one response this record asks for. The answer is "unknown" when the label is not on the issue, when the latest event is a removal, when events are out of order or cut short, and when the actor is `ghost` or a `[bot]` login. Label names are compared in ASCII lowercase only. The read also says whether the actor can write to the repository or is the factory's own user. That is not the list of trusted logins: the caller must check the list.
- **The factory's own pull requests are found by author, branch prefix, base and the head repository's name**, not by a label and not by the host's fork flag. A list that is cut short means the count is unknown, and the caller must hold. A pull request closed while the list is read can be missed or seen twice.
- **A repository that was renamed or moved** is noticed from the names in the host's answers and stops these reads. One case is not noticed: between the two requests that read the default branch, the repository is renamed and a new one is made at the old name.
- None of these reads has run against a real host. What the host sends for a label put on when an issue is made, for a forked repository and for a bot's permission is not confirmed.
- **Fetching the default branch (`internal/githost`, `internal/repo`), built, used by `oxf run --repo` only against a fake git host so far.** Memory is not bounded by the size limit: git inflates each object to check it, and a small pack can hold a very large object. Only the time limit stops that. If `oxf` itself is killed outright, git's helper programs can live for about two more minutes with the token in their environment. Each fetch that moves the mirror adds one pack, and nothing repacks them yet. A push that runs longer than one hour can have its work directory removed by another `oxf` that starts; it then fails. A crash can leave one unfinished copy, at most the size limit, until the next clean-up. A mirror ref that an agent running as the same user turned into a symbolic ref is followed (record 0002). A default branch that was force-pushed is taken as it is. Only one `oxf` process per factory repository is covered.
- **Checking and publishing a run (`internal/engine`), built, used by `oxf run --repo` only against a fake git host so far.** With it a ready ticket ends, on a fake host, in a draft pull request into the default branch with the evidence, in one fixed comment with the reason, or in a comment with the agent's question. Nothing calls it yet. Before anything is pushed the factory checks the stored commit: the changed paths against the protected paths of the base commit, the task's checks, and the contents and names of the changed files for the secrets it knows. The redaction filter runs last on every text that leaves the machine, and a text that still holds a known secret is not sent. This catches a secret split by spaces or by characters that are not printed. It does not catch a secret split by a hyphen or a combining mark, split over two files or two texts, or encoded on purpose; an agent that knows a secret and wants to leak it can also use the network. The scan starts several git processes for each changed file and runs again when a check is repeated, so a change of many thousand files is slow. A symbolic link or a submodule in a change fails the check and uses the attempt. The evidence has a fourth part for the acceptance lines, which all read "could not confirm"; 0001 names three parts. A ticket whose run succeeded is left alone until a trusted person puts `factory:ready` on it again after that run ended; attempts go on counting. If the events of that label can no longer be read, the ticket stays out until a new add is seen. A failure on the factory's own side, such as a store, repository or host error, uses no attempt and posts nothing; after ten cycles in a row with the same failure the run is cut off, and three cut-offs stop the ticket for a person. On a public repository a flood of comments can cause this. A run that is stopped after it pushed its branch or opened its draft leaves them on the host and names them in the run record; the factory has no way to close a pull request, so the next attempt opens another draft. A pull request that a person closed is never opened again by that run. The id of a run is public in its claim, so a person with write access can end that run: a branch pushed under its name first makes the push fail until the run is cut off, and a pull request opened from that branch ends the run and uses its attempt. The factory's own pull requests are told by login, not by account id. The factory's own comment that was edited is not taken as posted, and the run waits.
- **Starting the work of a run (`internal/engine`), built, used by `oxf run --repo` only against a fake git host so far.** The driver recovers at start, runs one cycle at a time, and carries a ready ticket up to the end of its work stage: claim, check again, start the agent, wait, and store what came out. Nothing calls the driver yet. **The factory never ends a process after a restart.** When `oxf` was stopped hard while an agent worked, that agent may still run. The factory then starts no new work on that machine and names the process and a record file; a person ends the process or deletes the file. An agent that stops the factory can so keep running past its deadline until a person sees it. If the factory is stopped in the short time before that record is written, the agent is not noticed at all. Nothing in the driver stops a second `oxf` on the same data; that is the lock of the command, which is not built. The agent gets the files of the default branch, a prompt and an input file, and an environment with no token, no credential helper and no agent socket; it runs as the same user, so it can still read what that user can read (Limits above). The harness runs on the person's own login: the task's cost limit and an API key are not passed to it yet. The version of the harness is read by running its program with `--version`; if that fails, the ticket is held and nothing is claimed. Text the worker writes back is passed through the redaction filter before it is stored; a token split over two fields is not caught. After three cancelled starts in a row a ticket waits 8, 16, 32 and then at most 60 cycles; the count is kept in memory, so a restart forgets it. The first stop signal lets a start that already reached its last store write go on. A claim also puts `factory:claimed` on the ticket. The text of a question given to the next attempt holds the factory's own marker line.
- **The ticket checks (`internal/engine`), built, used by `oxf run --repo` only against a fake git host so far.** With them the decisions can be made from end to end on a fake host. Nothing carries them out yet. At most 50 tickets are read in a cycle: tickets with a run under way first, then ready tickets written by a listed login by rising number, and tickets held because of an untrusted trigger last. The rest wait and are named. The order does not rotate: a person with write access who is not trusted can make 50 old tickets by a trusted author unreadable and ready, and newer real tickets then wait until those are closed. A ticket's parent can be changed after a trusted person made it ready, and this is not noticed; the ticket is then built to the lines of the other goal, which must itself be approved. A question comment that was edited makes its ticket stay held: answers to an edited question never count, and a person closes the ticket and writes a new one. A found token can do this to any ticket that asked a question. When `factory:needs-human` was already on a ticket before the factory asked its question, and a person who is not trusted then takes it off, the factory does not put it back; a trusted person adds the label, answers and removes it. Answers are read only after a trusted person removed the label, and only comments made before that removal count. More than 100 label and title events on a ticket, or a list of comments that is cut, hold the ticket. A removal of `factory:needs-human` by a listed person who had no write permission at the time is never counted later. Whether a comment was edited is judged by its update time, which the host may also move for other reasons; this is not confirmed. The author of a comment is taken to be a person, never a bot, because the read does not say which.
- **Gathering the facts and the approval of a goal (`internal/engine`), built, used by `oxf run --repo` only against a fake git host so far.** Each cycle reads the open goals by the label's name and every goal the store holds as approved by its number; each costs one request, and beyond 200 stored goals the rest are unknown for that cycle. The goals left out are always the same ones, those with the highest numbers that the list did not return, so past that size such a goal stays unknown until others are closed. A goal counts as approved only when this cycle's read was complete, the store agrees and the comment that repeats the lines was posted; any failed write or read makes it unknown, and the caller must hold. Whether a trusted person has write permission is read when the factory looks, not when the label was put on: a listed person who added the label with less than write permission counts from the moment they get it. A listed person without write permission counts as anyone else. The comment repeats each line exactly, except that `@` is shown as a full-width sign. A goal by an author without write access is not found by the list until it is stored. The runs of every ticket are read each cycle, which grows with time.
- **The store for the first version on a real repository (`internal/store`), built, used by `oxf run --repo` only against a fake git host so far.** The host gives a label event an id with no order, so the store numbers each removal of `factory:needs-human` itself, in the order the caller notes them. The caller must note them oldest first. A removal whose time is before the latest one noted is refused. A removal noted once with a wrong, later time blocks older real ones until a person repairs the database; the git host read refuses times more than ten minutes after the host's own time, which limits this. A goal line holds printable characters only (see Approving a quick-lane goal), so some emoji, a no-break space, `-->` and some scripts cannot be used in a line; such a goal is refused as "could not be read". A goal that is closed and opened again with `factory:approved` still on stays held until a person removes the label and adds it again. A run that started and has no host start time counts in every time window, which would matter for a task with a daily limit. An unset pause flag is not "not paused": the caller must hold. The stored label ids are checked only for shape; that they are the right labels is the caller's check at setup. The time of a removal must come from the host, never from the machine's clock. A database edited by hand can still swap a numbered removal or an approval for another through a replacing insert, and a damaged time or a very large number in it blocks that ticket's removals with an error that does not name the damage.
- **The store additions (`internal/store`), built, used by `oxf run --repo` only against a fake git host so far.** A row that ended and was damaged later cannot be repaired: its ticket stays held and the Floor screen cannot read the store until a person edits the database. A later version that makes a stored rule stricter would cause this for old rows, so such a change needs a migration. The repair call now also reads the start time column; a row whose phase, `worked` and start time columns were all changed by hand still loses its attempt. A damaged row from before the claim comment had its own column cannot have its release recorded. The store does not enforce the order of publish steps. Keys that differ only in letter case are different keys. Commit ids are 40 characters only. Cut-offs from before the upgrade count toward the limit. Old review runs have no subject and read as damaged; only the demo wrote them.
- **Claims (`internal/githost`), built, used by `oxf run --repo` only against a fake git host so far.** The caller gives the list of identities whose claims count. Two machines that are given different lists can both win one ticket, and both keep reading their claim as held. This happens when a person is taken off the trusted list while their machine holds a claim, until that machine loads the new list. The check before each publish step does not catch it. A list entry with the right id and a wrong login, or the right login and a wrong id, has the same effect. A comment from the factory's login under another account id reads as a person's comment from a writer; the part that decides which comments count must match people by id. After any error from a claim call, the caller must post a release; without it a claim can stay on the ticket until it expires. Edits are still judged by the comment's update time, not by `lastEditedAt`. Whether the host keeps a posted comment body byte for byte is not confirmed; `\r\n` is read as `\n`. Reading the host's time costs one extra request. None of this has run against a real host.
- **The first version on a real repository** is designed, not built. Matching a trusted login by account id is not built, and the id of a label's actor has not been read from a real host. Whether the host gives the time of a title change in one response is not known. Whether a propose token without administrator rights can read the protection rules of the default branch is not known.
- **The decisions of the run engine (`internal/orchestrator`), built, used by `oxf run --repo` only against a fake git host so far.** The package decides and writes fixed texts. Nothing carries its decisions out yet. It decides only for the `implement` task. Where this record has no held reason, an existing one is used: a default branch that moved during the read, a configuration from another commit, an unreadable count and a label removal whose counts are not reset yet all hold with `read_failed`, and three lost claims hold with `too_many_cut_offs`. The `throttle` window is taken as 24 hours of host time. At most 20 answers reach a run, each cut at 8 KiB. A ticket with answers and its label off, where no removal of the label was seen, waits with `needs_human` and the factory does nothing; a person adds the label and removes it again. When attempts are used up and a person removes `factory:needs-human`, the factory puts the label back with no second comment. The decisions trust the facts they are given: whether a login is trusted, whether a question is open and which answers count are worked out by the part that is not built yet.
- **The configuration loader, the harness set and the evidence facts (`internal/config`, `internal/harness`, `internal/verify`), built, used by `oxf run --repo` only against a fake git host so far.** Task files are read only for the seven fixed task names; a task file with another name is never read. A load can succeed with no task able to run here, so the caller must look at the list of tasks that cannot run. A task that cannot run still has its prompt read and its deadline counted for the `claimExpiry` rule. Not served yet, and marked so per task: a schedule trigger, the `brainstorm` and `decompose` tasks, a `plugin:` method and a method given as a file path. `claimExpiry` has no upper limit. Only the shape of a harness program path is checked, not what the file is. No adapter reads a program's version yet, and the bundle refuses a version with a newline or more than 64 characters, so the run engine must read and trim it. Whether each trusted id matches its login on the host is not checked yet. The factory file and the task files refuse YAML tags, anchors, aliases and keys that are not plain text; a bare `!` tag is not noticed, and no case was found where it changes what is read. Only the factory file has its numbers and true or false values checked as written: in a task file a number such as `2.9` is still cut to 2, which never raises a limit. A factory read from JSON is checked less strictly than one read from YAML; nothing reads one from JSON.

- **The commands `oxf init` and `oxf run --repo` (`cmd/oxf`), built, and run so far only against a fake git host and a stub agent.** No run against a real git host, a real credential store or a real agent is recorded yet. Between the checks before a start and the end of the work, the host can change: the trusted ids, the protection of the default branch and the push access are not read again for a run in flight. Only visibility, the goal, the claim and the ticket are read again before each publish step. `oxf init --yes` writes a level for every task on the default branch that has none, so a script can turn on a task no person looked at. A failed read in one cycle makes `--once` exit 1 even when the run finishes in a later cycle. A fault in a background part of another package is not caught by the fixed sentence, and its trace goes to standard error through no cleaner. The check that no token is on disk does not read inside compressed git objects. The start checks make three host reads and one more for each trusted login before every start, so a long trusted list meets the host's rate limit sooner.

## Not settled

- Whether a reaction, hiding a comment, locking or a transfer changes `lastEditedAt`, and whether the GraphQL read of body, edit time and label events behaves as described. To be confirmed by a real run before team mode is merged.
- Whether comment ids are strictly ordered by posting time. This record assumes so.
- A second hard lock, such as a ticket branch pushed without force.
- Signed markers, with a key per machine.
- The five-second settle time and the 32 KiB cut.
- A trial of the edit-time behaviour will be recorded under `docs/trials/` before team mode is called working.

## History

On 2026-11-27 record 0004 changed these rules: an `oxf:answer` comment from a trusted person, unedited, is an answer; `paused` is a held reason; `person_said_no` is a rework reason; machine settings have an optional `webPort` field.

On 2026-11-28 the Limits gained the git host reads built for the orchestrator: label actor, the factory's own pull requests, the default branch.

On 2026-11-28 the Limits gained the fetch of the default branch.

On 2026-11-29 the run record rules of the store were written down, and the Limits gained the store additions.

On 2026-11-29 the Limits gained the configuration loader, the harness set and the evidence facts.

On 2026-11-29 the held reasons gained `machine_busy` and `waiting_dependency`, and the Limits gained the decisions of the run engine.

On 2026-11-29 the owner decided the interim rules for the first version on a real repository: a person may write the ticket, building goes ahead with every acceptance line as could not confirm, and public repositories are allowed with `lockTickets` off and the trusted list as the access control. For now the draft pull request goes into the default branch, and the factory has its own account on the git host so that a found token cannot merge.

On 2026-11-29 the Limits gained the claims built in `internal/githost`.

On 2026-11-29 the Limits gained the read of one issue and the reads for the checks at start.

On 2026-11-29 the Limits gained the store for the first version on a real repository.

On 2026-11-29 the rule for a goal line became printable characters only, and the Limits gained the gathering of facts and the approval of a goal.

On 2026-11-29 the Limits gained the ticket checks.

On 2026-12-01 the Limits gained the start of the work of a run. The factory never ends a process after a restart.

On 2026-12-02 the Limits gained checking and publishing a run.

On 2026-12-02 the commands of the first version on a real repository were written down, and the Limits gained them.
