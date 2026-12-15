-- Downgrade: both unique indexes on pending rows return to their baseline
-- form without set_name. The baseline indexes refuse two pending rows that
-- differ only in their set, so before they are made, every pending row that
-- has a newer pending twin is set to expired. A twin is a pending row with
-- the same key columns of the baseline index and another set name. This
-- runs once for the ticket index and once for the hold index, each with the
-- index's own WHERE clause. Newer means a later created_at, to the
-- microsecond, and of two rows with the same created_at the row with the
-- greater id, compared byte by byte, whose leading part is its creation
-- time. The newest row of each group stays pending, so this step never
-- fails on such rows. An expired request is safe, because its call asks
-- again. A row expired here gets no audit record of its own and keeps an
-- empty decided_at. See the sqlite twin.
UPDATE approvals SET state = 'expired'
WHERE state = 'pending' AND class = 'ticket'
  AND EXISTS (SELECT 1 FROM approvals AS newer
    WHERE newer.state = 'pending' AND newer.class = 'ticket'
      AND newer.user_id = approvals.user_id AND newer.rule_id = approvals.rule_id
      AND newer.argv_hash = approvals.argv_hash AND newer.set_name <> approvals.set_name
      AND (newer.created_at > approvals.created_at
        OR (newer.created_at = approvals.created_at AND newer.id COLLATE "C" > approvals.id COLLATE "C")));
UPDATE approvals SET state = 'expired'
WHERE state = 'pending'
  AND EXISTS (SELECT 1 FROM approvals AS newer
    WHERE newer.state = 'pending'
      AND newer.session_id = approvals.session_id AND newer.rule_id = approvals.rule_id
      AND newer.argv_hash = approvals.argv_hash AND newer.set_name <> approvals.set_name
      AND (newer.created_at > approvals.created_at
        OR (newer.created_at = approvals.created_at AND newer.id COLLATE "C" > approvals.id COLLATE "C")));
DROP INDEX idx_approvals_pending_ticket_user;
CREATE UNIQUE INDEX idx_approvals_pending_ticket_user ON approvals USING btree (user_id, rule_id, argv_hash) WHERE ((state = 'pending'::text) AND (class = 'ticket'::text));
DROP INDEX idx_approvals_pending_key;
CREATE UNIQUE INDEX idx_approvals_pending_key ON approvals USING btree (session_id, rule_id, argv_hash) WHERE (state = 'pending'::text);
