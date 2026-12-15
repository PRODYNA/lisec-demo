BEGIN;

INSERT INTO customer.customer(id, name, email, phone)
VALUES ('00000000-0000-0000-0000-000000000001', 'Test', 'test@example.test', '1');
INSERT INTO product.product(id, product_id, name)
VALUES ('00000000-0000-0000-0000-000000000002', 'SKU', 'Test');
INSERT INTO pricing.product(id, productnumber, deleted, stream_sequence)
VALUES ('00000000-0000-0000-0000-000000000002', 'SKU', false, 1);
INSERT INTO pricing.price(id, productnumber)
VALUES ('00000000-0000-0000-0000-000000000007', 'SKU');
INSERT INTO pricing.event_outbox(price_id, operation, trace_context)
VALUES ('00000000-0000-0000-0000-000000000007', 'created', '{}');
INSERT INTO "order"."order"(id, email, product_id, amount)
VALUES ('00000000-0000-0000-0000-000000000003', 'test@example.test', 'SKU', 1);
INSERT INTO democomp.customer(id, email)
VALUES ('00000000-0000-0000-0000-000000000004', 'test@example.test');
INSERT INTO democomp.customer_origin(origin_id, customer_id, deleted, stream_sequence)
VALUES ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000004', false, 1);
INSERT INTO democomp.customer_history(customer_id, origin_id, email, operation, origin)
VALUES ('00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000001', 'test@example.test', 'created', 'customer');
INSERT INTO democomp.product(id, source_id, product_id, deleted, stream_sequence)
VALUES ('00000000-0000-0000-0000-000000000005', '00000000-0000-0000-0000-000000000002', 'SKU', false, 1);
INSERT INTO democomp.price(source_id, productnumber, defined, stream_sequence)
VALUES ('00000000-0000-0000-0000-000000000007', 'SKU', false, 1);
INSERT INTO democomp."order"(id, origin_id, customer_id, product_id, product_origin_id, deleted, stream_sequence)
VALUES ('00000000-0000-0000-0000-000000000006', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000005', 'SKU', false, 1);
INSERT INTO democomp.event_outbox(entity_type, entity_id, event_type)
VALUES ('customer', '00000000-0000-0000-0000-000000000004', 'created');

DO $$
DECLARE
  item record;
  original_created timestamptz;
  initial_updated timestamptz;
  final_created timestamptz;
  final_updated timestamptz;
BEGIN
  FOR item IN
    SELECT table_schema, table_name FROM information_schema.tables
    WHERE table_schema IN ('customer', 'product', 'pricing', 'order', 'democomp')
      AND table_type = 'BASE TABLE'
  LOOP
    EXECUTE format('SELECT created, updated FROM %I.%I LIMIT 1', item.table_schema, item.table_name)
      INTO STRICT original_created, initial_updated;
    IF original_created IS NULL OR initial_updated IS NULL OR original_created <> initial_updated THEN
      RAISE EXCEPTION 'Invalid initial timestamps for %.%', item.table_schema, item.table_name;
    END IF;
    PERFORM pg_sleep(0.01);
    EXECUTE format('UPDATE %I.%I SET updated = created', item.table_schema, item.table_name);
    EXECUTE format('SELECT created, updated FROM %I.%I LIMIT 1', item.table_schema, item.table_name)
      INTO STRICT final_created, final_updated;
    IF final_created <> original_created OR final_updated <= initial_updated THEN
      RAISE EXCEPTION 'Invalid updated timestamps for %.%', item.table_schema, item.table_name;
    END IF;
  END LOOP;
END $$;

ROLLBACK;
