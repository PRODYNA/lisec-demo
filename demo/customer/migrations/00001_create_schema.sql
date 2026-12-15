-- +goose Up
CREATE SCHEMA customer;

CREATE TABLE customer.customer (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name       TEXT NOT NULL,
    email      TEXT NOT NULL,
    phone      TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted    BOOLEAN NOT NULL DEFAULT FALSE,
    created    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION customer.set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON customer.customer
    FOR EACH ROW EXECUTE FUNCTION customer.set_updated();

-- +goose Down
DROP SCHEMA customer CASCADE;
