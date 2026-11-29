-- Rework of 006. The host's label event ids have no order, so the store gives
-- each removal of factory:needs-human its own growing number per ticket. Every
-- approving label event of a goal is kept. Only new tables and triggers.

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
INSERT INTO goal_events (goal, event_id, event_at, at) SELECT goal, event_id, event_at, at FROM goals ORDER BY goal;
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
