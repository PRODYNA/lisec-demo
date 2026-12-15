-- One database per service, named after it (Compose only; the postgres chart
-- creates them as CloudNativePG Database resources). The container creates
-- democomp, the democomp service's, from POSTGRES_DB; the services create their
-- schemas themselves. Runs only when the data volume is empty.
CREATE DATABASE calculator;
CREATE DATABASE customer;
CREATE DATABASE "order";
CREATE DATABASE pricing;
CREATE DATABASE product;
CREATE DATABASE seed;
