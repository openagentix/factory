# 0004. The web app and its read model

- Status: proposed, 2026-11-27. Built and tested: the read model (`internal/floor`), the collector that fills it (`internal/floor/collect`), the server with its actions (`internal/server`: answer, yes or no, approve, Accept, Cancel, Undo, the undo preview and the piece detail), the Floor, Needs you and Goals screens with the piece drawer, and the demo (`oxf run --demo`). Undo after Accept, the dial, Pause and the other screens are not built. The demo has been run. Nothing here has been run on a real repository.
- Scope: the web app of the first release. Records 0001, 0002 and 0003 are the authority. Where this record changes them, "Changes to records 0001, 0002 and 0003" says so, and each was edited to agree.
- **(owner)** marks the owner's call. **(call)** marks a call by the assistant, open to change.

## Context

Record 0001 asks for an outcome view in plain words and an engineering view one step away. The owner approved a design for both: `docs/design/factory-floor-mockup.html`, a mockup with made-up data.

The approved design is the contract for look, words and behaviour. **(owner)** It is a plant control screen. Its home is the Floor: a signal tower with one plain sentence, five gauges, the line with seven numbered stations and work as tags that move, hazard stripes and a reason on a stuck station, goals as lanes, "Needs a person" answered in place, and a shift log. A page of cards with checklists was rejected as looking like a toy: the screen must show a factory at work. **(owner)**

The web app comes forward in the build order. It is built side by side with the rest of the backend, fed first by demo mode driving real factory code. Then each backend piece makes one more station real. **(owner)**

**Where the real app differs from the mockup**, this record wins:

| The mockup | The real app |
|---|---|
| Accept per goal | One Accept for the whole holding area |
| "Stop the line" on Autonomy | "Pause the line", the one name |
| Queued pieces count as moving | Only `working` pieces move |
| The sentence names the first stuck piece | It names the oldest stuck piece |
| Record shows usage in tokens | Allowed: Record and Runs and changes may name usage units |
| The drawer shows route, rulings, unconfirmed items | Read from `GET /api/v1/pieces/{id}` |
| Team shows a switched-off machine; Live shows a teammate's feed and "Now: <step>" | Another machine is known only from its claim |
| Inline styles; made-up numbers on Plant and Record | Classes only; Plant and Record show a description and no numbers |

Also different: bundled fonts, decoration-only reduced motion, numbers in sentences with titles in their own element, and one fixed phrase per risk reason. Each is set where it applies below.

## The screens

The Floor, Needs you and Goals screens are built and shown with the demo's data only. Answer, yes or no, Approve, Accept, Cancel and Undo work. The other buttons are switched off until their actions are built. The other screens say they are not built.

| Group | Screen | Status |
|---|---|---|
| Factory | Floor (home) | Built, with the demo's data only; no actions yet |
| Factory | Needs you | Built, with the demo's data only; no actions yet |
| Factory | Goals | Built, with the demo's data only; no actions yet |
| Factory | Live | Designed, not built |
| Factory | Team | Designed, not built |
| Engineering | Runs and changes | Designed, not built |
| Engineering | Autonomy | Designed, not built |
| Organisation | Plant | Designed, not built. A description only in the first release **(call)** |
| Organisation | Record | Designed, not built. A description only in the first release **(call)** |

"Outcome view" in record 0001 means Floor, Needs you and Goals. "Engineering view" means Runs and changes and Autonomy.

The seven stations are a view of the first release from goal to Accept: 01 Plan, 02 Write checks, 03 Build, 04 Check, 05 Second opinion, 06 Holding area, 07 Accepted. They are not the seven phases of the pipeline in the design.

## The read model

`GET /api/v1/floor` returns one snapshot; `GET /api/v1/pieces/{id}` returns one piece in detail. Other screens have their own routes, built the same way.

The snapshot is **computed only, never stored**: one pure function of the run records, staging states, gate decisions, acceptance reports, dial levels and git host reads, tested for purity as the gate is. A stored copy would drift from the run record. Only a journal of what happened keeps new state, for the shift log and live updates. The function is built as `internal/floor`. It takes plain values that the caller already read and returns the snapshot. It reads no file, clock or network. It is not wired to a server.

```ts
type Floor = {
  schemaVersion: 1;
  journalSeq: number;          // highest journal number seen; never binds an action
  generatedAt: string;         // server time, RFC 3339 UTC
  hostTime: string | null;     // the git host's time at the last successful read
  mode: "demo" | "live" | "unknown";
  demo: null | { story: string; note: "made_up_project_fake_host" };
  repository: string;
  machine: { id: MachineId };
  sources: Record<SourceKey, "ok" | "not_built" | "read_failed">;
  signal: {
    lamp: "red" | "amber" | "green" | "off" | "unknown";
    word: "could_not_read" | "stuck" | "needs_a_person" | "running" | "paused" | "idle";
    inputs: { moving: number; movingElsewhere: number | null; stuck: number; waitingForPerson: number;
              inHoldingArea: number | null;
              oldestStuck: null | { piece: string; station: StationNo; since: string };
              paused: boolean; projectChecksFailing: boolean; unknownSources: SourceKey[] };
  };
  holdingArea: null | { stagingSeq: number; commit: string; published: boolean; frozen: boolean;
                        pendingAccept: null | { since: string | null; mode: "merge" | "developer";
                                                pullRequest: number } };
  gauges: Gauge[];             // always five
  stations: Station[];         // always seven
  pieces: Piece[];
  goals: Goal[];
  calls: Call[];               // oldest first
  log: JournalEntry[];         // the latest 50
};
type SourceKey = "host" | "store" | "staging" | "gate" | "acceptance" | "trajectory" | "team" | "config";
type StationNo = 1 | 2 | 3 | 4 | 5 | 6 | 7;
type StationKey = "plan" | "write_checks" | "build" | "check" | "second_opinion" | "holding_area" | "accepted";
type Fact = number | ReasonCode | MachineId | StationKey | "contract" | "security" | "dependency" | "test_changed";   // each validated; never a free string
type Gauge = {
  key: "in_work" | "accepted_today" | "right_first_time" | "goal_to_holding" | "attention";
  state: "ok" | "not_enough_yet" | "not_built" | "read_failed";
  value: number | null;        // a whole number
  samples: number | null; window: "now" | "today" | "7d" | "30d";
  series?: number[];           // accepted per day, last 7 days
  machines?: number;           // in_work only
};
type BayState = "stuck" | "waiting_person" | "working" | "waiting_machine" | "ready" | "empty" | "unknown" | "not_built";
type Station = { no: StationNo; key: StationKey; who: "person" | "agent" | "factory";
                 source: "real" | "partly_real" | "scripted" | "not_built";
                 state: BayState; count: number | null; oldestStuck: string | null };
type PieceState = "working" | "waiting_machine" | "waiting_person" | "stuck" | "ready";
type Piece = {
  id: string;                  // "t57" ticket, "p40" plan of goal 40, "k40" checks of goal 40
  kind: "plan" | "checks" | "ticket";
  goal: number; ticket: number | null; title: Untrusted;
  station: StationNo; state: PieceState;
  reason: null | { code: ReasonCode; attempt?: number; maxAttempts?: number; count?: number; criteria?: number[] };
  since: string | null;        // when it entered this state
  blockedBy: string | null;    // the piece it waits on
  rootBlocker: string | null;  // end of the blockedBy chain
  machine: null | { id: MachineId; mine: boolean };
  claim: null | { since: string; expires: string };   // the git host's time
  run: string | null; call: string | null;
};
type PieceDetail = {
  piece: Piece;
  route: { station: StationNo; at: string | null }[];   // a time per station where known
  rulings: Untrusted[];        // at most 20
  unconfirmed: Untrusted[];
  undo: null | { change: string; stagingSeq: number; commit: string };
};
type Goal = {
  goal: number; title: Untrusted; lane: "quick" | "standard" | null;
  course: "on_course" | "drifting" | "off_course" | "not_started" | null;  // null: not built
  lines: { id: number; text: Untrusted; state: "working" | "not_working" | "could_not_confirm";
           note: null | { code: ReasonCode; ticket?: number } }[] | null; // null: not built
  linesAsOf: null | { stagingSeq: number };
};
type Call = {
  id: string;                  // "q-<ticket>-<comment id>", "c-<ticket>-<run id>", "p-<goal>", "a-<stagingSeq>", "s-project-checks"
  kind: "question" | "consequence" | "plan" | "accept" | "statement";
  who: "anyone_trusted" | "this_machine" | "a_developer";
  since: string | null; goal: number | null; ticket: number | null;
  question: Untrusted | null;  // the agent's own question, for a question only
  facts: Record<string, Fact>; // fills the fixed sentence for this kind
  actions: ActionName[]; version: string;
};
type Untrusted = { text: string; truncated: boolean };   // a question is cut at 1,000 characters
type JournalEntry = { journalSeq: number; time: string | null; kind: JournalKind | "unreadable";
                      goal?: number; ticket?: number; facts?: Record<string, Fact> };
```

**Three honest states**: "Not built yet", "Could not read", "Not enough yet"; never a zero, a default or a green lamp. A station whose `source` is `not_built` is a dashed, empty bay with "Not built yet", and never a count. A number whose source is not ok is `null`. A time that is unknown, or later than the server's clock, is `null`.

**When a source is not ok.** A source missing from `sources` is `read_failed`. So is a source marked ok with a field unknown, and every source when the server's clock is unknown. `unknownSources` lists every `read_failed` source, and `host`, `store` and `config` when `not_built`. Any entry makes the lamp `unknown`. Another `not_built` source does not.

When `host`, `store` or `config` is not ok, or `team` is `read_failed`, every piece is `read_failed`, no call is made, and no bay shows a count.

**Clocks.** Claim ages and expiries are as of `hostTime`, and the screen says "as of <time>". Run ages use the server's clock. One subtraction never mixes the two. The browser adds only the time since the fetch. A last host read older than two poll intervals, or later than the server's clock, makes `sources.host` `read_failed`. **(call)**

**The lamp**, in this order, with its word:

1. `unknown`, "Could not read": `unknownSources` is not empty.
2. `red`, "Stuck": a piece is stuck or the project's own checks fail.
3. `amber`, "Needs a person": a call is open, or a piece is `waiting_person` for any reason other than `paused`.
4. `green`, "Running": at least one piece is working on this machine and the line is not paused.
5. `off`: "Paused" with "The line is paused on this machine", or "Idle".

`signal.inputs.moving` counts pieces working on this machine only; `movingElsewhere` counts pieces claimed by other machines. The sentence says them apart: "1 moving. 1 claimed by another machine." A queue is not moving.

**Counting by root blocker.** A piece that took its blocker's state is not counted again: a chain of ten pieces behind one stuck piece is one stuck piece. A paused root does not turn the lamp amber, nor do the pieces behind it. `oldestStuck` comes from roots only.

### Piece states

**Precedence.** A piece with a run in `working`, `verifying` or `publishing` is `working`, unless it is past its deadline (below). Otherwise it is `stuck` if any rule makes it stuck; otherwise `waiting_person`; otherwise `ready` if it is applied on the latest published staging state (06) or accepted (07); otherwise `waiting_machine`. A piece that matches no rule is drawn "Could not read", never `ready`.

Each reason code maps to one state:

| State | Reason codes |
|---|---|
| stuck | `check_failed`, `protected_path`, `acceptance_regressed`, `review_disagrees`, `person_said_no`, `no_change`, `bad_result`, `deadline`, `pull_request_closed`, `no_process`, `no_review`, `invalid_facts`, `setup_not_finished`, `acceptance_unconfirmed`, `attempts_used_up`, `taken_out`, `untrusted_trigger`, `too_many_cut_offs`, `too_many_claim_lost`, `read_failed`, `unknown` |
| waiting_person | `needs_human`, `question_open`, `consequence_open`, `plan_waits`, `accept_pending`, `project_checks_failing`, `level_off`, `level_guided`, `level_unset`, `goal_not_approved`, `paused` |
| waiting_machine | `queued` (ready with no run yet, or a run queued with no held reason), `planned` (not ready yet, no run), `waiting_review` (the run succeeded and the second opinion has not come), `not_built` (the next step is not built), `cap`, `throttle`, `key_busy`, `staging_frozen`, `machine_busy`, `waiting_dependency`, `waiting_checks`, `waiting_combine`, `cut_off`, `claim_lost`, `claim_expired` |
| ready | None: only the two station rules above |

A code the Floor does not know becomes `unknown`.

- **Waiting on another piece.** `waiting_dependency` and `waiting_checks` name the piece in `blockedBy`. When it is stuck or waits for a person, this piece takes that state, keeps its own code and sets `rootBlocker`. With several blockers it takes the worst. No other code takes a blocker's state.
- **Level and pause.** Only the tasks `implement`, `review` and `acceptance` run, and only at level 2. Level 0 is `level_off`, level 1 `level_guided`, and no level or level 3 `level_unset`. These replace a waiting code that is about starting a task. While the line is paused those pieces show `paused`.
- **Approval and questions.** A waiting ticket of a goal that is not approved is `goal_not_approved`, with the goal's plan call. A goal that is absent, closed or listed twice makes its tickets stuck with `invalid_facts`. A ticket with an open question or flagged `needs_human` is `waiting_person`; the question with the lowest comment id is shown.
- **Dependencies.** A dependency is met when its ticket was accepted or its change is on a published staging state. A dependency cycle, a self-dependency, or a dependency that is missing, or closed and never accepted, makes the ticket stuck with `invalid_facts`.
- **Facts that disagree** make a piece stuck with `invalid_facts`: a ticket listed twice; runs that share an attempt number but differ; attempt order against creation order; two runs in progress, or one that is not the latest; a run of another machine; a time in the future; a claim with an unreadable machine or time; a live claim by another machine beside a run here; a change in the holding area with no run; a run with no phase time; a phrase with an open slot.
- **The latest run** is the one with the highest attempt number, not the newest by time.
- **Past its deadline.** A run in progress for more than its deadline plus ten minutes (24 hours when the deadline is unknown) is stuck with `no_process`, and never counts as moving. A second-opinion run is judged the same way.
- **After a succeeded run.** With no change: `no_change`. A gate fact counts only for the run and attempt it names; a fact for another run, or two for one run, is `invalid_facts`. With no fact the piece waits for a second opinion (`waiting_review`) at 05. It becomes stuck with `no_review` after 24 hours from the run's last phase change, or when the latest second-opinion run for this build run (highest attempt) failed; the code is that run's end reason when it is a stuck code. A second-opinion run in progress is work on this machine at 05.
- **Sources not built.** When acceptance is not built, no ticket waits on checks. When the gate is not built, a succeeded run stops at 05 with `not_built`. It waits for a machine, is never working, and never moves the lamp.
- **A failed try** leaves the piece `stuck` at its station until a later try runs; with no tries left the code is `attempts_used_up`. A run cut off by a restart is `cut_off` and starts again, until three cut-offs make it `too_many_cut_offs`. `claim_lost` works the same way.
- **Taken out.** A removal from the holding area counts when no later run exists and the change is not applied again. The code is `taken_out`, or `attempts_used_up` with no try left.
- **Another machine's claim.** A ticket claimed by another machine, with no run, holding-area entry or removal here, sits at 03 and is `working`, with `machine.mine = false` and `claim` from the git host's time. The screen says "claimed by <machine> since <time>" and never shows a step. An expired claim makes it `waiting_machine` with `claim_expired`.
- **Pending Accept.** While an Accept is pending on a published holding area, every ready piece at 06 is `waiting_person` with `accept_pending`. In developer mode the call says a developer must finish the step.
- **The project's own checks** failing is a line fact, not a piece state. It turns the lamp red, adds the statement "The project's own checks are failing. A developer is needed.", and makes every piece at 03 to 06 that is waiting for a machine or ready `waiting_person` with `project_checks_failing`.
- A piece with `unknown` or `read_failed` is drawn with "Could not read", never as moving.

### Stations

A goal before approval, with no open ticket, is one `plan` piece at 01. Its checks are one `checks` piece at 02, while the manifest is not on staging.

| Station | A ticket is here when |
|---|---|
| 02 | Its goal's acceptance manifest is not yet on staging |
| 03 | It is ready, building or reworking |
| 04 | Its run is `verifying`, or the gate's verify step failed |
| 05 | The gate waits for the review, a consequence is open, another exception holds it (stuck, with its code), or it passed the gate and is not yet on a published staging state (`waiting_combine`). A run that is publishing or succeeded stays here until the gate has passed and the change is applied on a published staging state |
| 06 | It passed the gate, is applied on the latest published staging state and is not covered by an accept |
| 07 | An accept today covers its latest content |

A stuck piece sits at 04 for `check_failed`, `protected_path` and `acceptance_regressed`, at 05 for `review_disagrees`, `person_said_no`, `no_review` and `acceptance_unconfirmed`, and otherwise at 03.

**An accept covers the latest content** when the latest accept time is known and not in the future, is not before the latest run's last phase change, and no applied entry is later than it or lacks a time. A piece is at 07 only then, and only for an accept since midnight. Accepted before today with nothing newer, a piece is finished and not shown. A ticket accepted today that the host no longer lists keeps its 07 piece.

**A stale applied entry.** An applied entry whose ticket was accepted at or after the entry's time is dropped: it is not in the holding area count or the Accept call. An entry with no time stays.

**Bay state.** The worst piece wins: stuck, waiting for a person, working, waiting for a machine, ready, empty. A bay that cannot be read is `unknown`; one whose source is not built is `not_built`. A stuck bay shows hazard stripes and its oldest stuck piece's reason.

An unknown reason code reads "The factory could not say why", never a pass.

### The five gauges

Every gauge with a threshold needs five cases. **(call)**

| Gauge | Definition | "Not enough yet" when |
|---|---|---|
| In work | Pieces at stations 01 to 06, with `machines`: this one, plus others with a live claim. | Never; it is a count. `read_failed` or `not_built` when a source is |
| Accepted today | Changes in Accepts finished since midnight, server time, with the last 7 days as a line | Never; "Not built yet" until staging is built. `read_failed` when an accepted change has no ticket or time |
| Right first time | Of every ticket whose first attempt ended in 30 days, whatever stage it failed at, the share (whole percent) whose first attempt reached the holding area | Fewer than 5 tickets |
| Goal to holding area | Median seconds over 30 days from goal approval to the goal's first change on a published staging state | Fewer than 5 goals |
| Your attention | Person actions per goal with an accepted change, over 7 days, in hundredths | Fewer than 5 goals. "Not built yet" until the journal is stored and actions taken directly on the git host are counted |

### What the caller must supply

The caller reads every source and passes plain values:

- Every gate fact carries the run id and attempt it judged. A fact for another run, or with no run, does not count.
- Attempt numbers of one ticket never repeat across its build tasks: `implement` and `fix-ci` share one counter. A second-opinion run names the build run and attempt it judged.
- Every applied entry and every accepted entry carries its time and its ticket. An accepted change with no ticket or time cannot be counted.
- Times are in one clock per source: claims and the host's time are the host's clock, runs and everything else the server's. Every run carries its task's deadline, or zero when unknown.
- A source that is ok has all its fields known. An unknown field makes the whole source `read_failed`.

A caller that breaks these rules gets `invalid_facts` on the affected pieces. The function does not guess.

## Sentences and untrusted text

Every sentence, call text, reason line, log line and status line comes from one table of fixed phrases, keyed by code or kind, filled with `Fact` values only: "Ticket 57: the checks failed. Try 2 of 3." A phrase has a singular form for a count of one ("it was cut off 1 time"). A piece whose phrase would have an open slot is `invalid_facts`; a log entry that cannot be shown appears as `unreadable`, with only its number and time. It refers to a goal or ticket by its number. It never contains a title or any agent text.

A title may appear only in these places, each its own element, text only: on the Floor, tags and lanes (cut at 120 characters) and the drawer heading (250); on Goals, a goal's row heading (120); on Live, the job line and the waiting table (120); on Runs and changes, the ticket column (120); on Needs you, beneath a call's sentence (120). **(call)** These count as quoted places. Goal lines are the person's own words, shown as text in their own list element under a label that says so; that is a quoted place too. Other `Untrusted` text, such as an agent's question or rulings, appears only in a quoted box that says who wrote it. All of it is text, never markup. The server cuts it, shows control and direction characters visibly, and redacts known secrets. No link is made from it; host links are built from the repository and a number.

## Events

`GET /api/v1/events` is a stream of server-sent events read with `fetch`, so the key travels in a header and never in a cookie or a URL query. **(call)** The client reconnects by itself, with back-off.

| Event | Carries |
|---|---|
| `hello` | `journalSeq`, `mode` |
| `journal` | One journal entry; the event id is its `journalSeq` |
| `floor` | `journalSeq`: a hint, merged with others, to fetch the snapshot again |
| `live` | `run`, `time`, `kind`, `text` as `Untrusted`; only with `?topics=live` |
| `reset` | Fetch the snapshot again |
| `: ping` | A comment every 15 seconds |

- **Resume.** `Last-Event-ID` that is not a number, or older than the kept 1,000 entries, gets `reset`. The client refetches at most every 250 ms.
- **No secrets.** Codes, numbers and redacted `Untrusted` text only; never an error's text, check output or a command line.
- **Limits.** 8 streams; a write deadline of 10 seconds; slow readers are dropped; a stream closes after 30 minutes.
- **Journal kinds** **(call)**: `plan_approved`, `checks_written`, `entered_holding_area`, `check_failed`, `taken_out`, `question_asked`, `answered`, `consequence_answered`, `could_not_confirm`, `accepted`, `accept_cancelled`, `undone`, `dial_moved`, `paused`, `resumed`. An entry with an unknown kind, or whose phrase would have an open slot, is shown with the kind `unreadable`.
- The journal is kept in memory first, and in a store table later. **(call)**

## Actions

**The key rule.** Every `/api/v1/` route needs the login token, reads included, also on the person's own laptop. **(call)** Only static files and `/healthz` do not. The plain screens call the login token "the key".

- The key is 32 random bytes, made fresh in memory at each start and never stored. **(call)**
- When standard error is a terminal, the link `http://127.0.0.1:<port>/#t=<key>` is printed there once. Otherwise nothing with the key is printed: the link is written to a file made with exclusive create and mode 0600, inside the data directory, which must be mode 0700. Only the file's path is printed. The file is removed at exit and at the next start. The key never goes to a log file, an event, a response body, an error or the store.
- The page moves the key from the fragment into session storage and clears the address bar.
- Constant-time compare. 429 after 10 requests with a wrong key in a minute, counted per remote address. A request refused for its `Host`, `Origin` or fetch site does not count, and gets no detail.

| Action | Route | The client sends | Written to the git host, so a teammate's machine sees it |
|---|---|---|---|
| Answer a question | `POST /calls/{id}/answer` | `text`, `version` | A comment ending with `<!-- oxf:answer -->`, then removal of `factory:needs-human` |
| Yes or no on a consequence | `POST /calls/{id}/yes`, `/no` | `version` | The consequence answer (below) |
| Approve a plan, quick lane | `POST /calls/{id}/approve` | `version` | The label `factory:approved`, as in record 0003 |
| Accept | `POST /holding-area/accept` | `stagingSeq`, `commit`, `version` | Record 0001's Accept: a merge with the accept token, or the developer step |
| Cancel a pending Accept | `POST /holding-area/cancel` | `stagingSeq`, `commit`, `version` | The staging freeze ends |
| Undo a change, before Accept | `POST /changes/{id}/undo` | `stagingSeq`, `commit`, `change`, `alsoRemoved` | Staging is rebuilt and pushed |
| Move a dial | `PUT /autonomy/{task}` | `level`, `from` | Nothing: the level is per machine |
| Pause and resume | `POST /line/pause`, `/line/resume` | Nothing | Nothing: a flag on this machine; new runs are held with `paused` |

- **Two numbers.** `journalSeq` is in memory and only orders events. `stagingSeq` is the stored staging state number. Accept, Cancel and Undo are refused unless `stagingSeq` and `commit` match the latest published state; Undo also needs its removal list to match the preview.
- **Undo.** `{id}` is the staging entry id. The page first reads `GET /api/v1/changes/{id}/undo-preview`, the changes that depend on this one and leave with it, shows that list, and sends it back as `alsoRemoved`. Preview, removal and rebuild run under the rebuild lock, so a change that passes meanwhile waits. Undo sends no `version` on purpose. It is refused with `stale` unless the holding area is published, not frozen, not pending and held by this machine, `stagingSeq` and `commit` match, and the removal list matches the preview, all under the rebuild lock.
- **The `undo` field of `PieceDetail`** is set only for a piece at 06 when the holding area is published, not frozen, not pending and held by this machine. `undo` on `PieceDetail` is `{change, stagingSeq, commit}`. `change` is the staging entry id: the ticket's first applied entry. `GET /api/v1/changes/{id}/undo-preview` returns an `UndoPreview`. `alsoRemoved` holds the staging entry ids that depend on `change`, not `change` itself, in the order they stand in the holding area, oldest first. The server compares in the same order. `tickets` has one entry for `change` first, then one per `alsoRemoved` entry, in the same order. The body's `change` must equal the route's `{id}`, or it is `bad_request`. The plain screens show ticket numbers, never entry ids.

```ts
type UndoPreview = { mode: "demo" | "live"; change: string; stagingSeq: number; commit: string;
                     alsoRemoved: string[]; tickets: { change: string; ticket: number }[] };
```
- **Version.** A call's `version` is a SHA-256 over what the person was shown, including a question's full text beyond the cut, and what the action depends on: for a plan, the lane, the lines as read from the goal body and the body's last edit time; for a question, the comment id; for a consequence, run, attempt, commit, risk and the machine that holds the decision; for an Accept, `stagingSeq`, commit, the pending flag, mode, pull request, frozen, published, who holds staging and the tickets at 06. Before any action the server reads the host and computes it again; a difference is refused with "This changed. Look again."
- **Accept is one action for everything in the holding area**, listing each goal inside it. To leave a goal out, undo its changes first. **(call)** Accept and Cancel send `stagingSeq`, `commit` and the Accept call's `version`. The server builds the current Accept call again from the host and the stores. It refuses with `stale` unless that call has the id `a-<stagingSeq>`, the same `commit` and `version`, and lists the action. The Accept call is built from the pieces ready at 06 only. It offers Accept only when the holding area is published, not frozen, not pending, and held by this machine. While an Accept is pending it offers Cancel, on the machine that holds staging; in developer mode it names a developer and offers nothing.
- **In the page.** Accept asks once more, "Accept now" or "Back", before it sends. Undo is in the piece drawer. It sends only after the preview is shown, with the preview's own `stagingSeq`, `commit` and list, and asks "Undo now" or "Back". A preview that does not name the offered change is refused by the page. **(call)**
- **The preview is a read and never waits for running work.** If it cannot answer within its time, for example while a rebuild holds the holding area, it answers 503 `unavailable`. If the latest state is not published it is `stale`. The person looks again.
- **A step the git host cut short is finished by the factory, not by the person.** If the push after an Undo fails, the removal is recorded and not yet published. If recording an Accept fails after the host merged, the merge is done and not yet recorded. The press answers `host_failed`. Before the next Accept, Cancel or Undo, and on every round of its own work, the factory publishes or records what is missing, once. Until then the holding area offers no Accept. After it, the calls come back for the new state, and a repeat of the same Undo is `stale`, because the change is already out. Nothing is removed or accepted twice.
- Accept, Cancel and Undo run only on the machine that holds staging; elsewhere they are disabled.
- A plan call offers Approve only for a quick lane goal whose one to three lines were read.
- A level above the ceiling, level 3 or an unknown task gets 422 `bad_level`, and nothing changes. The ceiling stays shared in the repository. **(call)**
- **Pause the line** stops this machine only, and says so. It is the one name on every screen. **(call)**
- **Idempotency.** Every write carries an `Idempotency-Key`. Its record is kept in memory, not in the store (see Idempotency key below). A write that was done writes a journal entry.
- **Action replies.** A write that was done answers 200 with `{"mode": <mode>, "result": "done" | "pending", "journalSeq": <n>}`. In a `done` reply `journalSeq` is the highest entry the write wrote. `pending` is an Accept that waits for a developer. Its `journalSeq` is the latest at the time, and no `accepted` entry is written until the change is part of the product. A write still running after 8 seconds answers 202 with `{"mode": <mode>, "result": "running"}`, and finishes. A write that fails after a 202 keeps its key in the state failed. The page keeps the key, fetches the snapshot, and a repeat press sends the same key. The page drops the key when the snapshot shows the result, or when the person leaves the call. The picture never changes from a reply: the page fetches the snapshot again and draws what it says. **(call)**
- **Refusals.** An error body is `{"error": <code>}` only, with one fixed sentence per code on the screen: **(call)**

| Code | Status | Sentence |
|---|---|---|
| `stale` | 409 | This changed. Look again. |
| `in_progress` | 409 | This is being done already. Look again in a moment. |
| `host_failed` | 502 | The git host did not answer. Part of it may be done. Look at the line, then press again if the call is still there. |
| `unprocessable` | 422 | The answer is empty or holds characters that cannot be sent. |
| `bad_level` | 422 | That level cannot be set. |
| `payload_too_large` | 413 | This is too long. |
| `unavailable` | 503 | The factory is busy or not ready. Try again in a moment. |
| `unauthorized` | 401 | The key is not valid any more. Open the newest link the factory printed. |
| `too_many_requests` | 429 | Too many tries. Wait a minute. |
| `read_failed` | 500 | The factory could not read this. Look again in a moment. |
| `internal` | 500 | Something went wrong in the factory. Look at the line before you try again. |
| `not_found` | 404 | This is not there any more. Look again. |
| `bad_request`, `bad_idempotency_key`, `idempotency_mismatch` | 400, 400, 422 | The factory refused this. Look again. |
| `forbidden`, `misdirected`, `method_not_allowed`, `unsupported_media_type` | 403, 421, 405, 415 | The factory refused this. Look again. |

  An action on a call that no longer exists, whose version differs, or whose `actions` no longer list it is `stale`. So is an Accept, Cancel or Undo that staging refuses. An id whose prefix does not fit the route is `not_found`.
- **Idempotency key.** One `Idempotency-Key` header, 16 to 64 characters from `A-Z a-z 0-9 _ -`. The page makes a fresh random key for each press and reuses it only to send the same press again. The server keeps the route, the id, a hash of the body, the state and the reply in memory, at most 1,024 keys, until the next start; the key of the web app changes at start too. The same key with the same body: a finished write gives the same reply again, a running one `in_progress`, one that failed at the git host carries on from its last finished step. The same key with another route or body is `idempotency_mismatch`. **(call)** A failed write frees its target at once. At 1,024 keys the oldest done key is dropped; if none is done, the oldest failed key. A running key is never dropped. If all 1,024 are running, a new write gets `unavailable`. A press whose failed key was dropped is judged as a new press, and the rules of the call keep it from being done twice. A retry after its key was dropped may get `stale`. A refused write is not kept: the same key is judged again. Carrying on after a git host failure first reads the host again and checks the version, or `stagingSeq` and `commit`, as for a new press; a difference is `stale`.
- **One write at a time on a target.** A target is one question, one consequence, one plan, the holding area, one dial, or the pause flag. A second write on a target while one is running is refused with `in_progress`, whatever its key. An answer is refused with `stale` if a comment that counts as an answer, with a different body, already stands after the question comment. A yes or no is refused with `stale` if a consequence comment that counts already stands for the same run, attempt and commit.
- **Journal.** A write that was done writes its journal entry just after its last effect, in the same call: `answered`, `consequence_answered`, `plan_approved`, one `accepted` per goal, `accept_cancelled`, `undone` per change taken back, `dial_moved`, `paused` and `resumed`. The kinds `checks_written`, `entered_holding_area`, `check_failed`, `taken_out`, `question_asked` and `could_not_confirm` are written by the factory, never by a write. So are `accepted` and `accept_cancelled` when the factory reads that a pending Accept ended on the host. A refused or failed write writes none. A pause while paused, or a resume while not paused, answers `done` and writes no entry.
- **After an action** the factory acts on what it reads back from the git host and the stores, not on the request. In the demo this happens in the same step: an answer starts a new try once the label is gone and an answer is found; a yes or no is applied from the lowest marker that matches the open exception; an approval is read from the label.
- Actions not built are shown disabled with "Not built yet": Try it, Keep planning, Plan a new goal, Undo after Accept. **(call)**

**Answers from the web app** pass the same safe-text function as other factory comments and are at most 4 KiB; more gets 413. The `oxf:answer` marker line must be the last line and exact. The text before it is free. The answer counts when its author is a trusted person and the comment is unedited. **(call)** It is posted as the propose token's user, who must be trusted (record 0003). Text is refused with `unprocessable` if, after removing white space at both ends, it is empty, or it is not valid UTF-8, or it holds any of these: a control character other than line feed and tab, a direction character, a zero-width character. A carriage return is refused: the page sends line feeds. A zero-width joiner is refused too, though some scripts and emoji use it. **(call)** 4 KiB is 4,096 bytes of the decoded text, before the safe-text function. The 1,000 character cut of a question and the 120 and 250 cuts of a title count Unicode code points. Before it posts, the server reads every comment after the question comment, in all pages. If one has the same body, the marker line included, is by the propose token's user and is unedited, the server does not post again. It carries on with the next step, the removal of the label, and answers as for a new post. A comment that is edited, by someone else, or with another body is not a match. If the read fails, the answer is refused with `host_failed`. The text posted and compared is the trimmed text after the safe-text function.

### Consequences

The gate keeps no state. The machine that ran the gate stores the sealed decision with the run record; only it can apply an answer.

The question is posted on the ticket as a factory comment with the run marker, so every machine's Floor can show the call. Its code block holds exactly five lines, single ASCII spaces, nothing else: **(call)**

```
<fixed phrase>
run=<run id>
attempt=<n>
commit=<full commit id>
machine=<machine id>
```

Any machine can then build the answer and name who applies it. The phrase follows the risk reason:

| Risk reason | Phrase |
|---|---|
| A contract path changed | This changes how other programs talk to yours. Is that what you want? |
| A security path changed | This changes who may do what in your product. Is that what you want? |
| A dependency changed | This changes a part your product is built from. Is that what you want? |
| An existing test was changed or deleted | This changes or removes a check that already existed. Is that what you want? |

Any trusted person may answer, from any machine, with this exact comment ("No, send it back." and `answer=no` for a no): **(call)**

```
Yes, that is what I want.

<!-- oxf:consequence run=<run id> attempt=<n> commit=<full commit id> answer=yes -->
```

It counts only when its author is a trusted person, it is unedited, and run, attempt and commit match the open exception. Only one answer counts: the lowest comment id. After a mistaken no, the ticket is reworked and asks again. After a mistaken yes, the person uses Undo. The machine that holds the decision applies it at its next cycle. If that machine is gone, the call stays open and names the machine that must come back. A no is rework with `person_said_no` and uses an attempt; with no attempt left the goal is off course, as the gate already does.

## Code that must change

Checked against `internal/` on 2026-11-27:

- Markers count only from the factory's own user, not from trusted people. `oxf:answer` is recognised only for the factory's own login.
- The earliest claim is picked by creation time, not by lowest comment id. There is no parser for claim releases.
- Edit detection uses an update time that record 0003 lists as unproven.
- Runs have no phase-change time. They have a held reason and an end reason since 2026-11-29, and a missing level reads as off; the read model does not use the reasons yet.
- Risk reasons are free text with paths, not codes, so a phrase cannot be chosen from them yet.
- Not stored anywhere: the sealed gate decision, the accept time, the pause flag, a goal's approval time, and the lane (quick until the standard lane exists). A goal's course needs trajectory rules, added to the backend order; until then the chip reads "Course: not built yet".

## Stack and dependencies

The stack is Svelte 5 with runes, SvelteKit as a static single-page app, Vite and strict TypeScript, installed with pnpm on Node 22, with no Tailwind for now. **(call)** The design's CSS variables are the tokens.

All are `devDependencies`, used at build time, pinned exactly, installed from the lockfile with install scripts off. Only the runtime of the framework and its router ships in the binary. **To be confirmed at install time against the lockfile.**

- MIT: `svelte` 5.59.1, `@sveltejs/kit` 3.4.0, `@sveltejs/adapter-static` 4.0.1, `@sveltejs/vite-plugin-svelte` 7.3.2, `vite` 8.3.8, `svelte-check` 4.7.8, `vitest` 5.1.1, `jsdom` 31.0.1, `@testing-library/svelte` 5.4.2, `@testing-library/user-event` 14.6.13, `prettier` 3.10.1, `prettier-plugin-svelte` 3.5.2.
- Apache-2.0: `typescript` 6.0.3, `@playwright/test` 1.65.1.
- Left out: `axe-core` (MPL-2.0; role queries and our own checks instead) and `tailwindcss` (pulls in an MPL-2.0 build tool).

Any other licence in the lockfile is listed in `THIRD-PARTY.md` as build-time only, or replaced. No accessibility library with a licence outside the rule. **(call)**

**Fonts** ship as bundled data files under the SIL Open Font Licence 1.1, never fetched. This is an exception to the MIT and Apache-2.0 rule, for fonts only. **(call)**

- Barlow Condensed 500, 600, 700: OFL-1.1, no reserved name; a Latin subset is allowed.
- IBM Plex Sans 400, 500, 600 and IBM Plex Mono 400, 500: OFL-1.1, reserved name "Plex". The publisher's own unmodified files are used, because our own subset could not keep the name.

The fonts and both runtimes are listed in `THIRD-PARTY.md`; their notices ship with the binary.

**Files in the binary.** The built web files are embedded with `go:embed` and not committed. **(call)** A plain `go build` embeds a placeholder page that says how to build the web app, and the API still works. `make build` and `make test` need Go only. A `go install` user gets the placeholder. This is decided again before the first release.

## The server

**Headers on every response:** `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin`, and `Cache-Control: no-store` on the API. Never an `Access-Control-Allow-*` header.

**No inline script.** A build step moves the start script into its own file. A test parses the built page and fails on any inline script or `style` attribute.

**Listening.** In the first release the web app listens on loopback only, `127.0.0.1`, on a fixed default port that `webPort` in the machine settings can change, from 1024 to 65535. A busy port stops the start; `oxf` never picks another. Any other listen address is refused at start as not built. **(call)** To reach a dedicated machine, a person sets up a tunnel, for example over ssh. `--demo` uses the same rules.

**Request checks**, before routing:

- The `Host` header is exactly `127.0.0.1:<port>`, `localhost:<port>` or `[::1]:<port>`, or 421. This stops a hostile name that resolves to loopback.
- `Origin` is absent or this host. `Sec-Fetch-Site` is absent, `same-origin` or `none`.
- A write needs `Content-Type: application/json`. Bodies are at most 16 KiB, decoded strictly: an unknown or repeated key is refused.
- Ids match a strict pattern, or 404. Errors are fixed codes only.

## Demo marking

`oxf run --demo` (record 0003) serves a made-up project, `demo/booking`, on the fake git host, with no token. Real factory code moves the line, with a small driver in place of the orchestrator until it exists. The demo waits for the person: it never answers or accepts by itself, and does not loop. **(call)**

- A band on every screen: "DEMO. A made-up project on a fake GitHub. The factory code that moves this line is real, except stations marked scripted."
- In the demo the sealed gate decision is kept in memory.
- A DEMO plate, a page title starting with "DEMO", `mode: "demo"` in every reply that carries `mode`, which is every reply but an error body, the chip "demo/booking (fake)", and a "scripted" tag on each scripted station.
- Every printed line starts with `DEMO`. The link, or the path of the link file, is printed within 2 seconds of start.
- **The story follows the real code.** Each step of the story names the exact result it expects from the real parts, by code. When the real result differs, the story stops, the command says "the story did not go as written", and the screen keeps showing what really happened. A fact is recorded only after the real call it describes has succeeded.
- **Exit.** `--demo --once` plays the story to its waiting point and exits 0. It exits 1 when the story did not go as written, when it was stopped before the end, or when the start was refused. A demo that serves exits 0 on a signal, and 1 after a story that did not go as written or a failed write to its output. An output that is closed counts as a stop: the data directory and the link file are removed.
- **What a terminal is.** Standard error counts as a terminal only when it is a character device that answers as a terminal. Anything else, `/dev/null` included, gets the link file.
- **Left by a killed demo.** A killed demo cannot clean up. The next demo, once it holds the port, removes data directories an earlier demo left in the same temporary directory: only real directories with the demo's own name pattern, owned by the same user, with mode 0700, never through a link. A demo refused for a busy port removes nothing.

## Words

The plain screens (Floor, Needs you, Goals, Live, Team, Plant, Record) never use: pull request, merge, diff, review, branch, commit, staging, gate, harness, run id, token, evidence. One exception: Record may name usage units, such as tokens, as Runs and changes may. A quoted place shows what someone else wrote, as written. Runs and changes and Autonomy use engineering words and say so.

| Inside the factory | On the plain screens |
|---|---|
| Staging | Holding area |
| Review | Second opinion |
| Rulings | Decided for you |
| Acceptance criterion | Line |
| Attempt | Try |
| Merged into the default branch | Part of the product |
| Undo, revert | Undo a change, take back |
| Removed on a rebuild | Taken out of the holding area |
| Login token | The key |

## Accessibility

The aim is WCAG 2.2 AA.

- **State is never shown by colour alone.** Each state has an icon shape and a word. A stuck station has hazard stripes and a reason in words.
- **Keyboard.** Every tag is a button. The drawer traps focus, closes on Escape and returns focus. The dial is a radio group.
- **Reduced motion** stops decoration only, the belt and the arrival animation, never the factory.
- **Forced colours** are supported. Lamps and stripes keep an outline and their words.
- **One announcement per change of signal.** The sentence is a polite live region, never one announcement per moving tag.

## Designed, not built

Beyond the screens above: listening on another address, with encryption; Plant and Record with data; Try it; planning (Keep planning, Plan a new goal); Undo after Accept; the goal's course; the attention gauge; a stored journal; Settings and Tasks screens, which the approved design leaves out. Notifications for what needs a person: off by default, a browser notification first, only a count and no ticket text. The live activity line on Live: a short plain status from the agent's own event stream, with agent text only in its own quoted place. Another machine is shown from its claim only, such as "claimed by laptop-b since 12:40", with no progress notes on tickets. **(call)**

## Changes to records 0001, 0002 and 0003

1. **0001, Two views**: mapped to screens as above.
2. **0001, Triggers**: an approval in the web app is the `factory:approved` label, not an answer marker.
3. **0001, Demo mode**: the local runner with the stub harness, not a fake runner; the story waits for the person.
4. **0001, Listening**: loopback only in the first release; every data route needs the login token; another machine is reached by a tunnel the person sets up.
5. **0001, Configuration**: the login token is made fresh at each start and never stored. Machine settings hold the web app's port, not a listen address.
6. **0001, The dial**: the level is per machine; the ceiling stays shared.
7. **0001, Stack**: no utility style framework, CSS variables as tokens, events read with `fetch`, bundled OFL-1.1 fonts.
8. **0002, threats 11 and L5**: the web app listens on loopback only in the first release.
9. **0003, When an agent ends with a question**: a comment ending with the `oxf:answer` marker is an answer when its author is a trusted person and it is unedited.
10. **0003, Run record additions**: `paused` joins the held reasons.
11. **0003, `trigger.json`**: `person_said_no` joins the rework reasons.
12. **0003, Machine settings**: an optional `webPort` field, 1024 to 65535.

## Limits

- **An agent running as the same user can find the key**: in the link file, session storage, browser history or the terminal. A terminal session that is itself recorded to a file records the link. With it, it can answer its own question or press Accept. An Accept is still bound to `stagingSeq` and commit and journaled. As record 0002 says, running `oxf` as its own user narrows this.
- **The dial and Pause the line are per machine.**
- **A consequence waits for the machine that ran the gate**, which may never come back.
- **The demo is a made-up project** and proves nothing about a real job.
- The journal is in memory at first; a restart loses the shift log.
- **A host that hides a ticket.** When a run or a change in the holding area names a goal or ticket the git host does not list, the host counts as not read. One case stays unseen: a host that stops listing a ticket whose changes were all accepted.
- A killed `--demo --once` run leaves its data directory. It holds no key.
- A question's comment may end with the run marker in its plain form or its slot form (record 0003). A marker look-alike inside the agent's own text is shown as plain text.
- Until the list of trusted logins is built, the first build counts a consequence answer, and an answer from the web app, only from the propose token's user. The rule that any trusted person may answer is the design, not the first build.
- Cancel appears only when a merge started and did not finish. In the demo that happens only when the git host fails.
- Retrying after a crash relies on what the factory reads from the git host: the search for the same answer text, a standing consequence comment, a label already set, `stagingSeq` and `commit`. It does not rely on a stored record.
- **Built for the demo only.** Answer, yes or no, Approve, Accept, Cancel and Undo are built against the demo's driver and the fake git host. No action has been run against a real git host.
- **An answer must show something.** An answer with no letter, number, punctuation mark or symbol a person can see is refused with `unprocessable`, in the page and in the server.
- **After a press that was done, the picture is never older than that press.** While other work runs, the screen may still show the last whole picture for a short time.
- **A factory ticket edited by a person during a failed Approve** is refused with `stale`. The person looks again; the demo does not merge the edit into the plan.
- **A preview that ran out of time keeps waiting inside the server** until the holding area is free, one small task per request. They end by themselves. A fault inside such a task would stop `oxf`; none is known.
- **The repair after a git host failure is kept in memory.** A restart of the demo loses it, with everything else in the demo. On a real repository it must be read back from the host and the store; that is not built.
- **Accept, Cancel and Undo have run only against the fake git host**, where a merge is one call. Cancel has been reached only by making the fake host fail.
- **A press at the moment of stopping** may be refused with `unavailable` or end as `internal`. It is never reported done with nothing written.
- **A plan edit can slip through.** An edit between the server's re-read and the label reaching the host is caught only by the factory's comment that repeats the recorded lines.

## Not settled

- The default port number.
- Whether the build minifies with an MPL-2.0 tool by default; if so, it is switched off or recorded.
- Whether to commit the built web files before the first release.

## History

- 2026-11-27: the record was aligned with the built read model (`internal/floor`) after three review rounds.
- 2026-11-27: the status and the demo's rules were aligned with the built demo line (`internal/floor/collect`, `internal/demo`, `oxf run --demo`) after three review rounds.
- 2026-11-27: action replies, refusal codes, the idempotency key, the undo preview and the answer text rules were added before the actions are built.
- 2026-11-28: answer, yes or no, and Approve were built for the demo after two review rounds. The limits found are listed above.
- 2026-11-28: Accept, Cancel, Undo, the undo preview and the piece detail were built for the demo after two review rounds. Three limits from the first actions were fixed and removed from the list. The limits found are listed above.
