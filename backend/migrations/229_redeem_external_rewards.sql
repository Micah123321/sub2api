-- Permanent business-key ledger, independent of expiring HTTP idempotency records.
CREATE TABLE IF NOT EXISTS redeem_external_rewards (
    external_ref VARCHAR(200) PRIMARY KEY,
    amount_cents BIGINT NOT NULL CHECK (amount_cents > 0 AND amount_cents <= 100000000),
    redeem_code_id BIGINT NOT NULL UNIQUE REFERENCES redeem_codes(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (external_ref ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$')
);

-- Keep issuance identity and value stable even through normal admin mutations.
CREATE OR REPLACE FUNCTION guard_external_reward_identity() RETURNS TRIGGER AS $$
BEGIN
    IF TG_TABLE_NAME = 'redeem_external_rewards' THEN
        RAISE EXCEPTION 'external reward bindings are permanent' USING ERRCODE = '23514';
    END IF;
    IF (NEW.code, NEW.type, NEW.value) IS DISTINCT FROM (OLD.code, OLD.type, OLD.value)
       AND EXISTS (SELECT 1 FROM redeem_external_rewards WHERE redeem_code_id = OLD.id) THEN
        RAISE EXCEPTION 'external reward issuance identity is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS external_reward_binding_immutable ON redeem_external_rewards;
CREATE TRIGGER external_reward_binding_immutable BEFORE UPDATE OR DELETE ON redeem_external_rewards
    FOR EACH ROW EXECUTE FUNCTION guard_external_reward_identity();
DROP TRIGGER IF EXISTS external_reward_code_immutable ON redeem_codes;
CREATE TRIGGER external_reward_code_immutable BEFORE UPDATE OF code, type, value ON redeem_codes
    FOR EACH ROW EXECUTE FUNCTION guard_external_reward_identity();
