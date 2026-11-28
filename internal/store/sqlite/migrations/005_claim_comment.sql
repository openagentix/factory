-- The claim comment id, kept in a column too. A run that EndDamaged ended has
-- a body nobody can trust. The column still says which claim is owed.
ALTER TABLE runs ADD COLUMN claim_comment INTEGER NOT NULL DEFAULT 0;
UPDATE runs SET claim_comment = json_extract(body, '$.claim.comment')
	WHERE json_valid(body) AND json_type(body) = 'object' AND json_type(body, '$.claim.comment') = 'integer';
