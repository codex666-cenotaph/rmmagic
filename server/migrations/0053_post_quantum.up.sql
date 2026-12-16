-- Post-quantum identities and TLS observations (docs/CRYPTO.md).
--
-- 1. Device and collector identity keys are hybrid Ed25519 + ML-DSA-65
--    (shared/hybridsig, 1988-byte encoding) from now on. Keys enrolled
--    before are classical Ed25519 (32 bytes): there is no migration path
--    for a private key that lives on the device, so such devices and
--    collectors are refused at authentication with a "re-enroll" error and
--    shown as "must re-enroll" until they are enrolled again. key_scheme
--    records which kind each stored key is (the encoding says it too; the
--    column lets lists and the status page filter without parsing keys).
ALTER TABLE device_credentials
    ADD COLUMN key_scheme text NOT NULL DEFAULT 'ed25519'
        CHECK (key_scheme IN ('ed25519', 'ed25519+ml-dsa-65'));
-- Rows a downgrade left behind (0053 down keeps hybrid keys, revoked).
UPDATE device_credentials SET key_scheme = 'ed25519+ml-dsa-65' WHERE length(pubkey) = 1988;
ALTER TABLE device_credentials ALTER COLUMN key_scheme DROP DEFAULT;
ALTER TABLE device_credentials ADD CONSTRAINT device_credentials_key_length_check
    CHECK ((key_scheme = 'ed25519' AND length(pubkey) = 32)
        OR (key_scheme = 'ed25519+ml-dsa-65' AND length(pubkey) = 1988));

-- Collectors: hybrid signing key, and BMC passwords sealed with HPKE
-- X-Wing (ML-KEM-768 + X25519, shared/credbox; 1216-byte public key)
-- instead of the NaCl X25519 sealed box.
ALTER TABLE collectors DROP CONSTRAINT collectors_pubkey_check;
ALTER TABLE collectors DROP CONSTRAINT collectors_box_pubkey_check;
ALTER TABLE collectors
    ADD COLUMN key_scheme text NOT NULL DEFAULT 'ed25519'
        CHECK (key_scheme IN ('ed25519', 'ed25519+ml-dsa-65')),
    ADD COLUMN box_scheme text NOT NULL DEFAULT 'x25519-sealedbox'
        CHECK (box_scheme IN ('x25519-sealedbox', 'hpke-xwing-sha256-aes256gcm'));
UPDATE collectors SET key_scheme = 'ed25519+ml-dsa-65' WHERE length(pubkey) = 1988;
UPDATE collectors SET box_scheme = 'hpke-xwing-sha256-aes256gcm' WHERE length(box_pubkey) = 1216;
ALTER TABLE collectors ALTER COLUMN key_scheme DROP DEFAULT;
ALTER TABLE collectors ALTER COLUMN box_scheme DROP DEFAULT;
ALTER TABLE collectors ADD CONSTRAINT collectors_key_length_check
    CHECK ((key_scheme = 'ed25519' AND length(pubkey) = 32)
        OR (key_scheme = 'ed25519+ml-dsa-65' AND length(pubkey) = 1988));
ALTER TABLE collectors ADD CONSTRAINT collectors_box_key_length_check
    CHECK ((box_scheme = 'x25519-sealedbox' AND length(box_pubkey) = 32)
        OR (box_scheme = 'hpke-xwing-sha256-aes256gcm' AND length(box_pubkey) = 1216));

-- 2. TLS of each agent's current or last gateway connection and of each
--    collector's last request: as the server's TLS front observed it
--    (authoritative: protocol, cipher, key-exchange group), and as the
--    client reported it (informational). NULL: never observed.
ALTER TABLE devices
    ADD COLUMN tls_protocol        text,
    ADD COLUMN tls_cipher          text,
    ADD COLUMN tls_group           text,
    ADD COLUMN tls_seen_at         timestamptz,
    ADD COLUMN tls_client_protocol text,
    ADD COLUMN tls_client_group    text;
ALTER TABLE collectors
    ADD COLUMN tls_protocol        text,
    ADD COLUMN tls_cipher          text,
    ADD COLUMN tls_group           text,
    ADD COLUMN tls_seen_at         timestamptz,
    ADD COLUMN tls_client_protocol text,
    ADD COLUMN tls_client_group    text;

-- New columns of existing tables inherit their RLS policies and grants
-- (devices, device_credentials and collectors are tenant-scoped and
-- granted to rmm_app since 0003 / 0038); no new table, no new policy.
