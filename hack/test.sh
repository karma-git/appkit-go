#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

# The release gate must never silently substitute a fake or ambient credentials.
if [[ -n ${APPKIT_TEST_KAFKA_ADDR:-} ]]; then
  : "${APPKIT_STORAGE_INTEGRATION:?Kafka replay needs PostgreSQL}"
fi
if [[ ${1:-} == integration ]]; then
  : "${APPKIT_STORAGE_INTEGRATION:?enable disposable PostgreSQL tests}"
  : "${APPKIT_TEST_DSN:?missing disposable PostgreSQL DSN}"
  : "${APPKIT_TEST_REDIS_ADDR:?missing Redis address}" "${APPKIT_TEST_REDIS_PASSWORD:?missing Redis password}"
  : "${APPKIT_TEST_KAFKA_ADDR:?missing Kafka address}"
  : "${APPKIT_S3_INTEGRATION:?enable disposable S3 tests}" "${S3_ENDPOINT:?missing S3 endpoint}"
fi

# Exclude only the explicitly unconfigured service suites. Any remaining
# skip (including the external orders module's verbose output) is a failure.
skip=()
required=()
suite() {
  local enabled=$1
  shift
  if [[ -n $enabled ]]; then
    required+=("$@")
  else
    skip+=("$@")
  fi
}
suite "${APPKIT_STORAGE_INTEGRATION:-}" TestPostgres TestPasswordRotation TestOutboxReplayToKafka \
  TestClaimContention TestCrashRecovery TestRetryOrderingAndReplay TestWriterSequence TestOutboxUpgrade
suite "${APPKIT_TEST_REDIS_ADDR:-}" TestRedisIntegration
suite "${APPKIT_S3_INTEGRATION:-}" TestSeaweedFS

args=()
if (( ${#skip[@]} )); then
  pattern=$(IFS='|'; echo "${skip[*]}")
  args+=(-skip "^($pattern)$")
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT
# Includes the external consumer builds, documentation and examples in ./hack.
go test -race -v -count=1 -timeout=5m "${args[@]}" ./... | tee "$log"
if grep -F -- '--- SKIP:' "$log" >&2; then
  echo "Unexpected test skip" >&2
  exit 1
fi
# A renamed or filtered test can otherwise make an enabled suite pass vacuously.
for name in "${required[@]}"; do
  if ! grep -Fq -- "--- PASS: $name (" "$log"; then
    echo "Missing integration result for $name" >&2
    exit 1
  fi
done
