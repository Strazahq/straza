-- Downgrade: the schema below this migration knows no server of the runtime
-- kind rest, so every rest server, a removed one included, is deleted with
-- what the removal of a server deletes: its access rows, credential rows,
-- object list and objects, and its admin role and the roles it owns, with
-- their memberships, edges, access rows and pack bindings. The step deletes
-- them and does not fail on them, because a down step that failed part way
-- would leave the database marked dirty.
DELETE FROM objects WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM object_lists WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM credentials WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM tool_bindings WHERE app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM role_assignments WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM role_implications WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'))
    OR implies_role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR implies_role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM pack_bindings WHERE role_id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR role_id IN (SELECT id FROM roles WHERE owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest'));
DELETE FROM roles WHERE id IN (SELECT admin_role_id FROM apps WHERE runtime_kind = 'rest')
    OR owner_app_id IN (SELECT id FROM apps WHERE runtime_kind = 'rest');
DELETE FROM apps WHERE runtime_kind = 'rest';
ALTER TABLE apps DROP CONSTRAINT apps_runtime_kind_check;
ALTER TABLE apps ADD CONSTRAINT apps_runtime_kind_check
    CHECK ((runtime_kind = ANY (ARRAY['oci'::text, 'command'::text, 'remote'::text])));
