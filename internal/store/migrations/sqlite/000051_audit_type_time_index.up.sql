-- ce_type is the record's type, the top-level type member of ce, so a read
-- of one type and a read of a time window use an index instead of reading
-- every record. NULL means the record is not filed yet. strazad files the
-- existing records in Go at start, and each chain append files the records
-- an older server wrote meanwhile. No statement here reads ce as JSON, as
-- in the Postgres twin, where a \u0000 escape makes the cast throw.
ALTER TABLE audit_log ADD COLUMN ce_type TEXT;
CREATE INDEX idx_audit_type_seq ON audit_log(ce_type, seq);
CREATE INDEX idx_audit_created_seq ON audit_log(created_at, seq);
