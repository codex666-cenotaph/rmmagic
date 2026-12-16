-- Back to classical identities. Hybrid keys cannot be turned back into
-- Ed25519 keys: the older server cannot verify them, so devices and
-- collectors enrolled with them stop authenticating there (devices: their
-- credential is revoked; collectors: revoked) and must be enrolled again
-- with an older agent. The length checks come back NOT VALID so the rows
-- that keep their hybrid key (for the record) do not block the downgrade.
ALTER TABLE collectors
    DROP COLUMN tls_protocol, DROP COLUMN tls_cipher, DROP COLUMN tls_group,
    DROP COLUMN tls_seen_at, DROP COLUMN tls_client_protocol, DROP COLUMN tls_client_group;
ALTER TABLE devices
    DROP COLUMN tls_protocol, DROP COLUMN tls_cipher, DROP COLUMN tls_group,
    DROP COLUMN tls_seen_at, DROP COLUMN tls_client_protocol, DROP COLUMN tls_client_group;

UPDATE collectors SET status = 'revoked', revoked_at = COALESCE(revoked_at, now())
WHERE key_scheme <> 'ed25519' OR box_scheme <> 'x25519-sealedbox';
UPDATE bmc_targets SET collector_id = NULL, updated_at = now()
WHERE collector_id IN (SELECT id FROM collectors WHERE key_scheme <> 'ed25519' OR box_scheme <> 'x25519-sealedbox');
ALTER TABLE collectors DROP CONSTRAINT collectors_box_key_length_check;
ALTER TABLE collectors DROP CONSTRAINT collectors_key_length_check;
ALTER TABLE collectors DROP COLUMN box_scheme, DROP COLUMN key_scheme;
ALTER TABLE collectors ADD CONSTRAINT collectors_pubkey_check CHECK (length(pubkey) = 32) NOT VALID;
ALTER TABLE collectors ADD CONSTRAINT collectors_box_pubkey_check CHECK (length(box_pubkey) = 32) NOT VALID;

UPDATE device_credentials SET revoked_at = now()
WHERE key_scheme <> 'ed25519' AND revoked_at IS NULL;
ALTER TABLE device_credentials DROP CONSTRAINT device_credentials_key_length_check;
ALTER TABLE device_credentials DROP COLUMN key_scheme;
