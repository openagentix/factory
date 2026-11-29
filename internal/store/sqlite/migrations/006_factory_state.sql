-- Record 0003, first version on a real repository: approved goals, factory
-- actions on a ticket, removals of factory:needs-human with their own numbers,
-- count resets by removal, the pause flag and the ids of the fixed labels.
-- Only new tables, triggers and one new column. Old rows stay valid.

-- The id of the removal of factory:needs-human that a reset answered. 0 is a
-- reset with no removal id: every old row, and ResetCounts.
ALTER TABLE count_resets ADD COLUMN removal INTEGER NOT NULL DEFAULT 0 CHECK (removal >= 0);
CREATE INDEX count_resets_removal ON count_resets (ticket, removal);

-- An approved goal. The lines are in goal_lines and are never rewritten.
-- echo_comment is 0 until the echo comment is posted, then set once.
CREATE TABLE goals (
	goal         INTEGER PRIMARY KEY CHECK (goal >= 1),
	approved     INTEGER NOT NULL CHECK (approved IN (0, 1)),
	event_id     TEXT NOT NULL CHECK (event_id <> ''),
	event_at     TEXT NOT NULL CHECK (event_at <> ''),
	echo_comment INTEGER NOT NULL DEFAULT 0 CHECK (echo_comment >= 0),
	at           TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE goal_lines (
	goal INTEGER NOT NULL REFERENCES goals (goal),
	n    INTEGER NOT NULL CHECK (n BETWEEN 1 AND 3),
	text TEXT NOT NULL CHECK (text <> ''),
	PRIMARY KEY (goal, n)
) WITHOUT ROWID;
CREATE TRIGGER goal_lines_no_update BEFORE UPDATE ON goal_lines
BEGIN SELECT RAISE(ABORT, 'goal lines are never rewritten'); END;
CREATE TRIGGER goal_lines_no_delete BEFORE DELETE ON goal_lines
BEGIN SELECT RAISE(ABORT, 'goal lines are never deleted'); END;

-- Each change of the approved flag.
CREATE TABLE goal_log (
	seq      INTEGER PRIMARY KEY AUTOINCREMENT,
	goal     INTEGER NOT NULL REFERENCES goals (goal),
	approved INTEGER NOT NULL CHECK (approved IN (0, 1)),
	at       TEXT NOT NULL
);

-- An add of the approval label that was refused, by label event id.
CREATE TABLE goal_refusals (
	event_id TEXT PRIMARY KEY CHECK (event_id <> ''),
	goal     INTEGER NOT NULL CHECK (goal >= 1),
	reason   TEXT NOT NULL CHECK (reason IN ('unreadable', 'changed_lines')),
	comment  INTEGER NOT NULL DEFAULT 0 CHECK (comment >= 0),
	at       TEXT NOT NULL
) WITHOUT ROWID;

-- Factory actions on a ticket that are not publish steps of a run. action is
-- the orchestrator's action key. removal is 0 when the action answers none.
CREATE TABLE ticket_actions (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	action     TEXT NOT NULL UNIQUE CHECK (action <> ''),
	ticket     INTEGER NOT NULL CHECK (ticket >= 1),
	kind       TEXT NOT NULL CHECK (kind <> ''),
	removal    INTEGER NOT NULL DEFAULT 0 CHECK (removal >= 0),
	state      TEXT NOT NULL CHECK (state IN ('planned', 'done')),
	host_ref   TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	done_at    TEXT NOT NULL DEFAULT '',
	-- Never done without the host's reference.
	CHECK ((state = 'planned' AND host_ref = '') OR (state = 'done' AND host_ref <> '' AND done_at <> ''))
);
CREATE INDEX ticket_actions_ticket ON ticket_actions (ticket, kind, removal);

-- The pause flag: one row, written at init. No row means never written.
CREATE TABLE pause_state (
	id     INTEGER PRIMARY KEY CHECK (id = 1),
	paused INTEGER NOT NULL CHECK (paused IN (0, 1)),
	at     TEXT NOT NULL
);
CREATE TABLE pause_log (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	paused INTEGER NOT NULL CHECK (paused IN (0, 1)),
	at     TEXT NOT NULL
);

-- The host ids of the fixed labels, written once at setup.
CREATE TABLE label_ids (
	name TEXT PRIMARY KEY CHECK (name <> ''),
	id   TEXT NOT NULL UNIQUE CHECK (id <> '')
) WITHOUT ROWID;
-- Each deliberate replacement of the ids. changed is how many names got a new id.
CREATE TABLE label_id_log (
	seq     INTEGER PRIMARY KEY AUTOINCREMENT,
	at      TEXT NOT NULL,
	changed INTEGER NOT NULL CHECK (changed >= 0)
);

-- The numbers the orchestrator compares are seq. An event id belongs to one
-- ticket and has one number.
CREATE TABLE removals (
	ticket   INTEGER NOT NULL CHECK (ticket >= 1),
	seq      INTEGER NOT NULL CHECK (seq >= 1),
	event_id TEXT NOT NULL UNIQUE CHECK (event_id <> ''),
	at       TEXT NOT NULL CHECK (at <> ''),
	PRIMARY KEY (ticket, seq)
) WITHOUT ROWID;

-- Every label event that approved a goal: the first one and each re-approval.
CREATE TABLE goal_events (
	seq      INTEGER PRIMARY KEY AUTOINCREMENT,
	goal     INTEGER NOT NULL REFERENCES goals (goal),
	event_id TEXT NOT NULL UNIQUE CHECK (event_id <> ''),
	event_at TEXT NOT NULL CHECK (event_at <> ''),
	at       TEXT NOT NULL
);
CREATE TRIGGER goal_events_no_update BEFORE UPDATE ON goal_events
BEGIN SELECT RAISE(ABORT, 'goal events are never rewritten'); END;
CREATE TRIGGER goal_events_no_delete BEFORE DELETE ON goal_events
BEGIN SELECT RAISE(ABORT, 'goal events are never deleted'); END;

-- INSERT OR REPLACE and ON CONFLICT DO UPDATE must not rewrite a line.
CREATE TRIGGER goal_lines_no_replace BEFORE INSERT ON goal_lines
WHEN EXISTS (SELECT 1 FROM goal_lines g WHERE g.goal = NEW.goal AND g.n = NEW.n)
BEGIN SELECT RAISE(ABORT, 'goal lines are never rewritten'); END;

-- One label event is not both an approval and a refusal.
CREATE TRIGGER goal_events_not_refused BEFORE INSERT ON goal_events
WHEN EXISTS (SELECT 1 FROM goal_refusals r WHERE r.event_id = NEW.event_id)
BEGIN SELECT RAISE(ABORT, 'the label event is a refusal'); END;
CREATE TRIGGER goal_refusals_not_approval BEFORE INSERT ON goal_refusals
WHEN EXISTS (SELECT 1 FROM goal_events e WHERE e.event_id = NEW.event_id)
BEGIN SELECT RAISE(ABORT, 'the label event is an approval'); END;

-- The registry is never edited, so a number cannot come back.
CREATE TRIGGER removals_no_update BEFORE UPDATE ON removals
BEGIN SELECT RAISE(ABORT, 'removals are never rewritten'); END;
CREATE TRIGGER removals_no_delete BEFORE DELETE ON removals
BEGIN SELECT RAISE(ABORT, 'removals are never deleted'); END;
