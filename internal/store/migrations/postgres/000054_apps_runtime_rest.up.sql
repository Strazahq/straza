-- A server may be of the runtime kind rest, whose tools are requests to a
-- REST API that the server's manifest describes.
ALTER TABLE apps DROP CONSTRAINT apps_runtime_kind_check;
ALTER TABLE apps ADD CONSTRAINT apps_runtime_kind_check
    CHECK ((runtime_kind = ANY (ARRAY['oci'::text, 'command'::text, 'remote'::text, 'rest'::text])));
