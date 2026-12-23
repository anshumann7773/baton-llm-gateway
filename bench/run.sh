#!/bin/sh
# Compares Baton with LiteLLM and Bifrost, all in front of the same fake
# provider. Each gateway has processors 0 and 1 to itself. Everything else, that
# is the provider, the clients and Redis, shares 2 and 3.
#
# Needs Linux with 4 processors, Docker, a Redis on localhost, and LiteLLM:
#   pip install 'litellm[proxy]'
#
#   make build && bench/run.sh > results/bench.jsonl
set -e
cd "$(dirname "$0")/.."

others="taskset -c 2,3"
gateway="taskset -c 0,1"

measure() { # name, address, key, model
  # A load that all of them can carry: 20 requests per second.
  $others bin/fakellm -first-word 150ms -per-token 5ms -length 40 2>/dev/null & provider=$!
  sleep 1
  $others bin/bench -name "$1, 20 per second" -url "$2" -key "$3" -model "$4" -rate 20 -for 40s
  kill $provider
  # The limit: a provider that answers at once, and 100 clients without a break.
  $others bin/fakellm -first-word 0 -per-token 0 -length 40 2>/dev/null & provider=$!
  sleep 1
  $others bin/bench -name "$1, at the limit" -url "$2" -key "$3" -model "$4" -clients 100
  kill $provider
}

wait_for() { curl -s -o /dev/null --retry 200 --retry-delay 1 --retry-all-errors "$1"; }

measure "no gateway" http://localhost:9000/openai x fake

$gateway bin/baton -config bench/baton.yaml 2>/dev/null & running=$!
wait_for http://localhost:8080/healthz
measure baton http://localhost:8080/v1 bench bench
kill $running

# Bifrost keeps its database next to its configuration, so it gets a copy.
data=$(mktemp -d)
cp bench/bifrost/*.json "$data"
chmod -R a+rwX "$data"
docker run --rm -d --name bench-bifrost --network host --cpuset-cpus 0,1 -e APP_PORT=8081 \
  -v "$data:/app/data" maximhq/bifrost >/dev/null
wait_for http://localhost:8081/health
measure bifrost http://localhost:8081/v1 x openai/fake
docker rm -f bench-bifrost >/dev/null

$gateway litellm --config bench/litellm.yaml --port 8082 --num_workers 2 >/dev/null 2>&1 & running=$!
wait_for http://localhost:8082/health/liveliness
measure litellm http://localhost:8082/v1 sk-bench bench
kill $running
