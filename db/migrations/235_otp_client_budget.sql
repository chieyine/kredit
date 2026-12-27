-- +goose Up
-- A keyed digest of the caller that asked for a code. Limits per caller stop
-- one stranger from using up everything another person may receive.
ALTER TABLE app.otp_challenges ADD COLUMN client_hash bytea;
COMMENT ON COLUMN app.otp_challenges.client_hash IS 'Keyed digest of the requesting network address; NULL when unknown.';

-- +goose Down
ALTER TABLE app.otp_challenges DROP COLUMN client_hash;
