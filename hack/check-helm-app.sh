#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
image="image.repository=ghcr.io/karma-git/example,image.tag=v1.0.0"

helm lint charts/app --set "$image"
python3 -B -m unittest discover -s tests/charts -p 'test_app.py' -v
helm package charts/app --destination "$tmp"

# Validate the actual archive. Only the two optional CRDs below lack built-in schemas.
validate() {
  local release=$1
  shift
  helm template "$release" "$tmp"/app-*.tgz --set "$image" "$@" |
    kubeconform -strict -summary -skip IngressRoute,ServiceMonitor
}

validate default-app
validate full-app \
  --set migration.enabled=true,pdb.enabled=true,hpa.enabled=true,metrics.enabled=true \
  --set 'routes.public.enabled=true,routes.public.hostnames[0]=api.example.com' \
  --set 'routes.ingress.enabled=true,routes.ingress.hosts[0].host=web.example.com,routes.ingress.hosts[0].paths[0].path=/' \
  --set networkPolicy.ingressController.namespace=ingress-nginx
validate batch-job --set workload.kind=CronJob
validate non-go --set appkitDefaults=false
validate smoke -f tests/charts/testdata/appkit/web.yaml
