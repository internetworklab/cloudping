#!/bin/bash

script_path=$(realpath $0)
script_dir=$(dirname $script_path)

cd $script_dir/..

HUB_SERVER_NAME=cloudping-hub.example.com

go run ./cmd/globalping ipinfo register \
  --ipregistry-api-endpoint=http://localhost:8084/proxy/ipregistry \
  --ipregistry-apikey-env=IPREGISTRY_API_KEY \
  --ipregistry-add-bearer-header=true \
  --ip2location-api-endpoint= \
  --ipinfo-lite-api-endpoint= \
  --maxmind-city-mmdb=GeoLite2-City.mmdb \
  --maxmind-asn-mmdb=GeoLite2-ASN.mmdb \
  --quic-server-address="127.0.0.1:18449" \
  --server-name="${HUB_SERVER_NAME}" \
  --peer-ca="test/certs/ca.pem" \
  --provider-name=auto
