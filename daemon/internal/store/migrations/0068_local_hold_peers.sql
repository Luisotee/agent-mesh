-- The engines that share the held one's GPU, comma-separated: fixed when the hold is granted, and held with it.
ALTER TABLE local_holds ADD COLUMN peers TEXT NOT NULL DEFAULT '';
