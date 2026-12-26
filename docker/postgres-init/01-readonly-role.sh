#!/bin/sh
set -eu

# Provision dedicated read-only verification role parameterized from .env / environment.
# Uses psql variable quoting (:"ident" and :'literal') to prevent SQL injection on identifiers/passwords.
psql -v ON_ERROR_STOP=1 \
  --username "$POSTGRES_USER" \
  --dbname "$POSTGRES_DB" \
  -v ro_user="${POSTGRES_RO_USER:-gitea_ro}" \
  -v ro_pass="${POSTGRES_RO_PASS:-gitea_ro_secret}" \
  -v rw_user="$POSTGRES_USER" \
  -v db_name="$POSTGRES_DB" <<'EOSQL'
CREATE ROLE :"ro_user" WITH LOGIN PASSWORD :'ro_pass';

GRANT CONNECT ON DATABASE :"db_name" TO :"ro_user";
GRANT USAGE ON SCHEMA public TO :"ro_user";
GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"ro_user";
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO :"ro_user";

ALTER DEFAULT PRIVILEGES FOR ROLE :"rw_user" IN SCHEMA public
    GRANT SELECT ON TABLES TO :"ro_user";

ALTER DEFAULT PRIVILEGES FOR ROLE :"rw_user" IN SCHEMA public
    GRANT SELECT ON SEQUENCES TO :"ro_user";

ALTER ROLE :"ro_user" SET default_transaction_read_only = on;
EOSQL
