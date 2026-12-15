-- +goose Up
CREATE SCHEMA pricing;

CREATE TABLE pricing.price (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    productnumber TEXT NOT NULL UNIQUE,
    price         DOUBLE PRECISION NOT NULL DEFAULT 0,
    defined       BOOLEAN NOT NULL DEFAULT FALSE,
    created       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Projection of the product service's products.
CREATE TABLE pricing.product (
    id              UUID PRIMARY KEY,
    productnumber   TEXT NOT NULL,
    deleted         BOOLEAN NOT NULL,
    stream_sequence BIGINT NOT NULL,
    created         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE pricing.event_outbox (
    sequence      BIGSERIAL PRIMARY KEY,
    id            UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    price_id      UUID NOT NULL REFERENCES pricing.price(id),
    operation     TEXT NOT NULL,
    trace_context JSONB NOT NULL,
    created       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION pricing.set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON pricing.price
    FOR EACH ROW EXECUTE FUNCTION pricing.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON pricing.product
    FOR EACH ROW EXECUTE FUNCTION pricing.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON pricing.event_outbox
    FOR EACH ROW EXECUTE FUNCTION pricing.set_updated();

-- +goose Down
DROP SCHEMA pricing CASCADE;
