#!/bin/bash

script_path=$(realpath $0)
script_dir=$(dirname $script_path)

cd $script_dir/..

mkdir -p .debug/certs
if [ ! -s .debug/certs/peer.pem ] || [ ! -s .debug/certs/peer-key.pem ]; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 \
    -keyout .debug/certs/peer-key.pem \
    -out .debug/certs/peer.pem \
    -subj '/CN=cloudping-hub.internal' \
    -addext 'subjectAltName=DNS:cloudping-hub.internal,DNS:localhost,IP:127.0.0.1' \
    -addext 'extendedKeyUsage=serverAuth'
fi

if [ -z "${CLOUDPING_MONGODB_URI:-}" ]; then
  ./e2e/start-mongodb.sh
  export CLOUDPING_MONGODB_URI="mongodb://127.0.0.1:${MONGODB_PORT:-27018}/?replicaSet=rs0&directConnection=true"
fi

go run ./cmd/globalping hub \
  --upstream-ipregistry-apiendpoint="https://api.ipregistry.co" \
  --upstream-ipregistry-apikey-env="IPREGISTRY_API_KEY" \
  --upstream-ip2loc-apikey-env="IP2LOCATION_API_KEY" \
  --server-cert=".debug/certs/peer.pem" \
  --server-cert-key=".debug/certs/peer-key.pem" \
  --public-http-listen-address=":8084" \
  --jwt-quic-listen-address=":18449" \
  --min-pkt-interval="30ms" \
  --max-pkt-timeout="3000ms" \
  --jwt-auth-secret-from-env="JWT_SECRET" \
  --maxmind-city-mmdb="GeoLite2-City.mmdb" \
  --maxmind-asn-mmdb="GeoLite2-ASN.mmdb"
