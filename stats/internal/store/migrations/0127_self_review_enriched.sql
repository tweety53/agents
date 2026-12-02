-- 0127_self_review_enriched.sql: the decision-ready self-review row. A finding the read-only pass
-- files now carries its kind (fix, cut or simplify), quantified impact, evidence, root cause,
-- proposal and the files it touches; the note is its title. Older rows keep NULL here and read as
-- before. The files index serves the recurrence count, derived on read from overlapping files.
ALTER TABLE self_review_findings
    ADD COLUMN IF NOT EXISTS kind TEXT CHECK (kind IN ('fix', 'cut', 'simplify')),
    ADD COLUMN IF NOT EXISTS impact TEXT,
    ADD COLUMN IF NOT EXISTS evidence TEXT,
    ADD COLUMN IF NOT EXISTS root_cause TEXT,
    ADD COLUMN IF NOT EXISTS proposal TEXT,
    ADD COLUMN IF NOT EXISTS files TEXT[];
CREATE INDEX IF NOT EXISTS self_review_findings_files ON self_review_findings USING GIN (files);
