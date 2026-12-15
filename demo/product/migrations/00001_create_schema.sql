-- +goose Up
CREATE SCHEMA product;

CREATE TABLE product.product (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id TEXT NOT NULL,
    name       TEXT NOT NULL,
    deleted    BOOLEAN NOT NULL DEFAULT FALSE,
    created    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION product.set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON product.product
    FOR EACH ROW EXECUTE FUNCTION product.set_updated();

-- +goose Down
DROP SCHEMA product CASCADE;
