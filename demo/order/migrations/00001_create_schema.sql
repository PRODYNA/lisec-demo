-- +goose Up
CREATE SCHEMA "order";

CREATE TABLE "order"."order" (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email      TEXT NOT NULL,
    product_id TEXT NOT NULL,
    amount     INTEGER NOT NULL CHECK (amount > 0),
    deleted    BOOLEAN NOT NULL DEFAULT FALSE,
    created    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION "order".set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON "order"."order"
    FOR EACH ROW EXECUTE FUNCTION "order".set_updated();

-- +goose Down
DROP SCHEMA "order" CASCADE;
