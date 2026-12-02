-- The user's secrets, kept on the home host: the value is encrypted (XChaCha20-Poly1305 under the key in the state
-- dir's secrets.key, `key_id` says which), and `data` is the secret's metadata (a SecretInfo: never the value).
-- No query reads `value` but the one that uses a secret.

CREATE TABLE secrets (
  name       TEXT PRIMARY KEY,
  key_id     TEXT NOT NULL,
  value      BLOB NOT NULL,
  updated_at INTEGER NOT NULL,
  data       BLOB NOT NULL
);
