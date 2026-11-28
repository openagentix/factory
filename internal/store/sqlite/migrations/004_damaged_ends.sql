-- A damaged run that was ended by hand (EndDamaged). The row stays damaged
-- for ever, so counts keep naming it. was_phase is the phase column before.
CREATE TABLE damaged_ends (
	run       TEXT PRIMARY KEY REFERENCES runs (id),
	at        TEXT NOT NULL,
	was_phase TEXT NOT NULL,
	problem   TEXT NOT NULL
) WITHOUT ROWID;
