#!/bin/sh
# Tek düğümlü yerel küme kurar. Parola yalnızca yerel geliştirme içindir.
set -eu
host=couchbase
until curl -sf "http://$host:8091/ui/index.html" >/dev/null; do sleep 1; done

couchbase-cli cluster-init -c "$host" --cluster-username "$CB_USER" --cluster-password "$CB_PASSWORD" \
  --services data,index,query --cluster-ramsize 512 --cluster-index-ramsize 512 --index-storage-setting default ||
  echo "küme zaten kurulu"

couchbase-cli bucket-create -c "$host" -u "$CB_USER" -p "$CB_PASSWORD" --bucket icerik \
  --bucket-type couchbase --bucket-ramsize 512 --bucket-replica 0 --wait ||
  echo "bucket zaten var"

until curl -sf -u "$CB_USER:$CB_PASSWORD" "http://$host:8093/query/service" -d 'statement=SELECT 1' >/dev/null; do sleep 1; done
