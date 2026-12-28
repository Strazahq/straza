-- Downgrade: an older server reads none of the four columns, so they go.
-- Every session and every turn stays, and an inline turn keeps its text. A
-- turn with a body_hash loses the name of its object. An older server looks
-- for the object under content_hash and reports the text as missing when
-- none stands there. The object stays in the bucket until its lifecycle rule
-- removes it, and a later move up does not find the name again.
ALTER TABLE conversation_turns DROP COLUMN body_hash;
ALTER TABLE conversation_turns DROP COLUMN answer_at;
ALTER TABLE conversation_turns DROP COLUMN agent_id;
ALTER TABLE sessions DROP COLUMN conversation;
