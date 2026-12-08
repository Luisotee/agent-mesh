-- A direct notification (`mesh send user --type notify`) is its own class in app.notify.events and notifies until the
-- user chooses otherwise. A host that saved that setting before the class existed has it added once, so the new push
-- works there too; a value that is not a JSON array is left as it is (the daemon uses the default).
UPDATE settings
SET value = json_insert(value, '$[#]', 'notify')
WHERE key = 'app.notify.events'
  AND json_valid(value)
  AND json_type(value) = 'array'
  AND NOT EXISTS (SELECT 1 FROM json_each(settings.value) WHERE json_each.value = 'notify');
