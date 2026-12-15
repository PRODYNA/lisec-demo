#!/bin/sh
# Imports the bundled dashboards into OpenObserve once; dashboards whose title
# already exists are left untouched so user edits survive restarts.
set -eu

base="$OPENOBSERVE_URL/api/default"
auth="$OPENOBSERVE_EMAIL:$OPENOBSERVE_PASSWORD"
# The dashboards filter on "demo"; import them for this environment instead.
environment="${DEPLOYMENT_ENVIRONMENT:-demo}"

until curl -fs -o /dev/null "$OPENOBSERVE_URL/healthz"; do
  echo "Waiting for OpenObserve"
  sleep 2
done

existing=$(curl -fsS -u "$auth" "$base/dashboards")
for file in /dashboards/*.dashboard.json; do
  title=$(sed -n 's/^  "title": "\(.*\)",$/\1/p' "$file" | head -n 1)
  if printf '%s' "$existing" | grep -Fq "\"title\":\"$title\""; then
    echo "Dashboard \"$title\" already exists"
    continue
  fi
  sed "s/deployment_environment_name=\\\\\"demo\\\\\"/deployment_environment_name=\\\\\"$environment\\\\\"/g" "$file" |
    curl -fsS -o /dev/null -u "$auth" -X POST "$base/dashboards?folder=default" \
    -H "Content-Type: application/json" --data-binary @-
  echo "Imported dashboard \"$title\""
done

# Stay alive so `docker compose up --wait` treats the provisioner as healthy.
touch /tmp/provisioned
trap 'exit 0' TERM INT
sleep 2147483647 &
wait
