#!/usr/bin/env bash
# Run only against fresh local services. Do not mount any host data.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

containers=()
cleanup() {
  if (( ${#containers[@]} )); then
    docker rm -fv "${containers[@]}" >/dev/null
  fi
}
trap cleanup EXIT

start() {
  id=$(docker run -d --rm "$@")
  containers+=("$id")
}
wait_for() {
  local deadline=$((SECONDS + 90))
  while (( SECONDS < deadline )); do
    if timeout 10 "$@" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  echo "Timed out waiting for $1" >&2
  exit 1
}

export APPKIT_STORAGE_INTEGRATION=1
export POSTGRES_PASSWORD APPKIT_TEST_REDIS_PASSWORD S3_ACCESS_KEY_ID S3_SECRET_ACCESS_KEY
POSTGRES_PASSWORD=$(openssl rand -hex 16)
start -p 127.0.0.1::5432 -e POSTGRES_PASSWORD postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325
pg=$id
export APPKIT_TEST_DSN="postgres://postgres:$POSTGRES_PASSWORD@$(docker port "$pg" 5432/tcp)/postgres?sslmode=disable"

APPKIT_TEST_REDIS_PASSWORD=$(openssl rand -hex 16)
start -p 127.0.0.1::6379 redis:7-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe redis-server --requirepass "$APPKIT_TEST_REDIS_PASSWORD"
redis=$id
export APPKIT_TEST_REDIS_ADDR="$(docker port "$redis" 6379/tcp)"

# The external port has to be known before Kafka advertises it to clients.
port=${APPKIT_KAFKA_PORT:-19092}
export APPKIT_TEST_KAFKA_ADDR="127.0.0.1:$port"
start -p "127.0.0.1:$port:9092" \
  -e KAFKA_NODE_ID=1 -e KAFKA_PROCESS_ROLES=broker,controller \
  -e KAFKA_LISTENERS=INTERNAL://:29092,CONTROLLER://:9093,EXTERNAL://:9092 \
  -e "KAFKA_ADVERTISED_LISTENERS=INTERNAL://localhost:29092,EXTERNAL://$APPKIT_TEST_KAFKA_ADDR" \
  -e KAFKA_LISTENER_SECURITY_PROTOCOL_MAP=INTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT,EXTERNAL:PLAINTEXT \
  -e KAFKA_INTER_BROKER_LISTENER_NAME=INTERNAL -e KAFKA_CONTROLLER_LISTENER_NAMES=CONTROLLER \
  -e KAFKA_CONTROLLER_QUORUM_VOTERS=1@localhost:9093 -e KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR=1 \
  -e KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS=0 -e KAFKA_AUTO_CREATE_TOPICS_ENABLE=false apache/kafka:3.9.1@sha256:4ceccc577f03f51f6af8dbfda55194d0d892f4fa7913ffbded567ce3895622ed
kafka=$id

export APPKIT_S3_INTEGRATION=1 S3_BUCKET=appkit-test S3_USE_PATH_STYLE=true S3_REGION=us-east-1
S3_ACCESS_KEY_ID=$(openssl rand -hex 8)
S3_SECRET_ACCESS_KEY=$(openssl rand -hex 16)
unset S3_ACCESS_KEY_ID_FILE S3_SECRET_ACCESS_KEY_FILE
start -p 127.0.0.1::8333 -e S3_ACCESS_KEY_ID -e S3_SECRET_ACCESS_KEY \
  --entrypoint sh chrislusf/seaweedfs:4.12@sha256:d7f3fdf6fb9c9375551e95bc985abae74a157789d868341e9e84a999ed8ea21c -ec '
    printf "{\"identities\":[{\"name\":\"test\",\"credentials\":[{\"accessKey\":\"%s\",\"secretKey\":\"%s\"}],\"actions\":[\"Admin\",\"Read\",\"Write\",\"List\"]}]}" "$S3_ACCESS_KEY_ID" "$S3_SECRET_ACCESS_KEY" >/tmp/s3.json
    exec weed server -dir=/data -ip=127.0.0.1 -ip.bind=0.0.0.0 -s3 -s3.config=/tmp/s3.json'
export S3_ENDPOINT="http://$(docker port "$id" 8333/tcp)"
export S3_PUBLIC_ENDPOINT="$S3_ENDPOINT"

wait_for docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres
wait_for docker exec "$redis" redis-cli ping
wait_for curl --max-time 2 -sS "$S3_ENDPOINT"
wait_for docker exec "$kafka" /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 \
  --create --if-not-exists --topic events --partitions 1 --replication-factor 1
bash hack/test.sh integration
