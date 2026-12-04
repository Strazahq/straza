-- Downgrade: an older server reads no ce_type and filters by the record
-- text, so both indexes and the column go. The records keep their text and
-- their chain hashes, which never covered ce_type.
DROP INDEX idx_audit_created_seq;
DROP INDEX idx_audit_type_seq;
ALTER TABLE audit_log DROP COLUMN ce_type;
