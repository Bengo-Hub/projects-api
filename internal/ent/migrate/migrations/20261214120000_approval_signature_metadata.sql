-- Approver signatures: a tender section keeps the reviewer's signature version and the key of its
-- fixed private copy in object storage when approved (change requests use their existing metadata).
-- Read only, never filtered, so no index.
-- Modify "tender_sections" table
ALTER TABLE "tender_sections" ADD COLUMN "metadata" jsonb NULL;
