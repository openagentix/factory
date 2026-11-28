-- Record 0003: new run fields, the key index, publish steps, counts and the
-- acceptance source. Columns repeat body fields so the database can find runs
-- and hold the key rule. The body stays the record.
ALTER TABLE runs ADD COLUMN held_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN end_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN conc_lock TEXT NOT NULL DEFAULT '';
-- claim_open is 1 while the run has a claim whose release was not posted.
ALTER TABLE runs ADD COLUMN claim_open INTEGER NOT NULL DEFAULT 0;
-- count_reset is 1 once a trusted person removed factory:needs-human after
-- this run ended with cut_off or claim_lost. It never touches attempts.
ALTER TABLE runs ADD COLUMN count_reset INTEGER NOT NULL DEFAULT 0;

-- Old rows. A failed run cut off by a restart (cut_off = 1) becomes the end
-- reason cut_off. Any other old failed run had no reason. Its work was a try
-- that failed, so it becomes bad_result. An old held run had no reason, so it
-- stays held with read_failed, which holds until a cycle reads again.
UPDATE runs SET end_reason = 'cut_off' WHERE phase = 'failed' AND cut_off = 1;
UPDATE runs SET end_reason = 'bad_result' WHERE phase = 'failed' AND cut_off = 0;
UPDATE runs SET held_reason = 'read_failed' WHERE phase = 'held';
-- A body that is not valid JSON is left as it is. It stays damaged and shows
-- as damaged. It must not stop the upgrade.
UPDATE runs SET body = json_set(body, '$.endReason', end_reason)
	WHERE phase = 'failed' AND json_valid(body) AND json_type(body) = 'object';
UPDATE runs SET body = json_set(body, '$.heldReason', held_reason)
	WHERE phase = 'held' AND json_valid(body) AND json_type(body) = 'object';

-- conc_lock is the concurrency key. The column is not named key, so the
-- credential guard test stays strict.
-- At most one unfinished run holds a key. An empty key holds nothing.
CREATE UNIQUE INDEX runs_key_unfinished ON runs (conc_lock)
	WHERE conc_lock <> ''
	AND phase NOT IN ('succeeded', 'failed', 'needs_human', 'cancelled');
CREATE INDEX runs_claim_open ON runs (created_at) WHERE claim_open = 1;
CREATE INDEX runs_end_reason ON runs (ticket, end_reason);

-- The steps of a publish. ord is the order they must run in.
CREATE TABLE publish_steps (
	run      TEXT NOT NULL REFERENCES runs (id),
	slot     TEXT NOT NULL,
	ord      INTEGER NOT NULL CHECK (ord >= 1),
	kind     TEXT NOT NULL CHECK (kind IN ('push', 'open_pr', 'comment', 'label')),
	state    TEXT NOT NULL CHECK (state IN ('planned', 'done')),
	host_ref TEXT NOT NULL DEFAULT '',
	-- Never done without the host's id for what the step made.
	CHECK (state = 'planned' OR host_ref <> ''),
	PRIMARY KEY (run, slot),
	UNIQUE (run, ord)
) WITHOUT ROWID;

-- Each reset of the cut-off and claim-lost counts of a ticket.
CREATE TABLE count_resets (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	ticket INTEGER NOT NULL,
	at     TEXT NOT NULL,
	runs   INTEGER NOT NULL
);

-- The commit the acceptance checks of a goal were made at, and the run that
-- made it.
CREATE TABLE acceptance_sources (
	goal   INTEGER PRIMARY KEY CHECK (goal >= 1),
	commit_id TEXT NOT NULL CHECK (length(commit_id) = 40),
	run    TEXT NOT NULL REFERENCES runs (id),
	at     TEXT NOT NULL
) WITHOUT ROWID;
