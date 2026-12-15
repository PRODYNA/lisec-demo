-- +goose Up
CREATE SCHEMA seed;

-- The one seed run: its generated plan, so an interrupted run resumes with
-- the same data.
CREATE TABLE seed.job (
    id        BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    plan      JSONB NOT NULL,
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    created   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Keeps updated at the time of the last change of the row.
-- +goose StatementBegin
CREATE FUNCTION seed.set_updated() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated = statement_timestamp();
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER set_updated BEFORE UPDATE ON seed.job
    FOR EACH ROW EXECUTE FUNCTION seed.set_updated();

-- +goose Down
DROP SCHEMA seed CASCADE;
