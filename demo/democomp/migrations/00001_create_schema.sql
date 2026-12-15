-- +goose Up
CREATE SCHEMA democomp;

-- One row per email address: the customer as DemoComp identifies it.
CREATE TABLE democomp.customer (
    id      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email   TEXT NOT NULL UNIQUE,
    created TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- The customer service's records behind each customer.
CREATE TABLE democomp.customer_origin (
    origin_id       UUID PRIMARY KEY,
    customer_id     UUID NOT NULL REFERENCES democomp.customer(id),
    deleted         BOOLEAN NOT NULL,
    stream_sequence BIGINT NOT NULL,
    created         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE democomp.customer_history (
    id          BIGSERIAL PRIMARY KEY,
    customer_id UUID NOT NULL,
    email       TEXT NOT NULL,
    origin_id   UUID NOT NULL,
    operation   TEXT NOT NULL,
    origin      TEXT NOT NULL,
    timestamp   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE democomp.product (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source_id       UUID NOT NULL UNIQUE,
    product_id      TEXT NOT NULL,
    deleted         BOOLEAN NOT NULL,
    stream_sequence BIGINT NOT NULL,
    created         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE democomp."order" (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    origin_id         UUID NOT NULL UNIQUE,
    customer_id       UUID NOT NULL REFERENCES democomp.customer(id),
    product_id        UUID REFERENCES democomp.product(id),
    product_origin_id TEXT NOT NULL,
    deleted           BOOLEAN NOT NULL,
    stream_sequence   BIGINT NOT NULL,
    created           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Whether the pricing service defines a price, never the price itself.
CREATE TABLE democomp.price (
    source_id       UUID PRIMARY KEY,
    productnumber   TEXT NOT NULL UNIQUE,
    defined         BOOLEAN NOT NULL DEFAULT FALSE,
    stream_sequence BIGINT NOT NULL,
    created         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE democomp.event_outbox (
    sequence      BIGSERIAL PRIMARY KEY,
    id            UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    entity_type   TEXT NOT NULL,
    entity_id     UUID NOT NULL,
    event_type    TEXT NOT NULL,
    trace_context JSONB NOT NULL DEFAULT '{}',
    created       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION democomp.set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.customer
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.customer_origin
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.customer_history
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.product
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp."order"
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.price
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();
CREATE TRIGGER set_updated BEFORE UPDATE ON democomp.event_outbox
    FOR EACH ROW EXECUTE FUNCTION democomp.set_updated();

-- +goose Down
DROP SCHEMA democomp CASCADE;
