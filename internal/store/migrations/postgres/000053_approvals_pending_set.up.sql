-- A rule id is unique only inside one policy set, so the pending dedupe of
-- a hold and of a ticket matches the set name as well, and a request under
-- another set's rule of the same id waits as a record of its own before
-- that set's approvers. Both unique indexes on pending rows gain set_name,
-- and each keeps its WHERE clause. Adding a column only loosens a unique
-- index, so no existing row can make this step fail. See the sqlite twin.
DROP INDEX idx_approvals_pending_key;
CREATE UNIQUE INDEX idx_approvals_pending_key ON approvals USING btree (session_id, rule_id, argv_hash, set_name) WHERE (state = 'pending'::text);
DROP INDEX idx_approvals_pending_ticket_user;
CREATE UNIQUE INDEX idx_approvals_pending_ticket_user ON approvals USING btree (user_id, rule_id, argv_hash, set_name) WHERE ((state = 'pending'::text) AND (class = 'ticket'::text));
