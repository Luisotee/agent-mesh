-- A GPU hold made with the device token may name the project it is for (`mesh local-hold --project`): `local.order`
-- ranks it like that project's runs. Empty: the user's own hold, which never yields.
ALTER TABLE local_holds ADD COLUMN project TEXT NOT NULL DEFAULT '';
