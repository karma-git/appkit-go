# Testing Helm App

Adapted from the [Quiet Llama guide](https://github.com/karma-git/quiet-llama/blob/df3cbd4de0bdcdcc2fd64cba18193bbf93ca9236/docs/developers/helm-app.md) for the AppKit Go checks and both consumer builds.

The [app chart](../../charts/app/Chart.yaml) validates values strictly against [values.schema.json](../../charts/app/values.schema.json) (`additionalProperties: false` on fixed objects) and requires `image.repository` plus at least one of `image.tag` or `image.digest`. Shared pod and container helpers live in [templates/_pod.tpl](../../charts/app/templates/_pod.tpl) and [templates/_helpers.tpl](../../charts/app/templates/_helpers.tpl).

## Run local checks without a cluster

Run `task helm-app` with Task, pre-commit, Go 1.26+, Helm 3.18.6, Python 3.12 with PyYAML 6.0.3 and kubeconform 0.8.0. The manual hooks leave the Go-only checks unchanged. They need access to public module and Kubernetes schema downloads.

[Chart checks](../../hack/check-helm-app.sh) lint, run [all contract and negative-schema tests](../../tests/charts/test_app.py), package and validate the archive for default, full, CronJob, non-Go and fixture values. Strict Kubernetes schema checks exclude only IngressRoute and ServiceMonitor, which need separate CRDs. [Consumer checks](../../hack/check-helm-consumers.sh) build two temporary external modules with workspaces disabled. Only the checkout build uses a local replacement. The other requires the public SDK release.

To isolate a failing step, run individual tools from the repository root.

```sh
helm lint ./charts/app --set image.repository=ghcr.io/karma-git/example,image.tag=v0.0.1
python3 -B -m unittest discover -s tests/charts -p 'test_app.py' -v
helm template demo ./charts/app --set image.repository=ghcr.io/example-org/demo,image.tag=v1.0.0 \
  | kubeconform -strict -summary
helm package ./charts/app --destination ./dist
```

To inspect rendered manifests for a custom values file without `kubeconform`, run:

```sh
helm template demo ./charts/app --set image.repository=ghcr.io/example-org/demo,image.tag=v1.0.0
```

[Install the chart](../../charts/app/README.md) · [Release and workflow gates](../helm-app.md#publication-gates)

## AppKit v0.1.0 review

The baseline is [app 0.0.1](https://github.com/karma-git/quiet-llama/tree/b3fa9b925b7199426fbc7e2bbd34f831c22892f9/charts/app). The chart README and render tests cover Deployment, Argo Rollout, StatefulSet, DaemonSet, Job and CronJob, including non-Go and database variants. The [upgrade guide](../../charts/app/README.md#upgrade-from-001) covers the intentional changes.

| Priority | Baseline reproduction | Source and resolution |
| --- | --- | --- |
| High | Run the image-only template above or install a core consumer. Four ports and three admin probes appear. Startup gets connection refused on 9090. | `charts/app/templates/_helpers.tpl`, `_pod.tpl`, `service.yaml`. Infer only requested endpoints, following the [SDK quick start](https://github.com/karma-git/appkit-go/blob/v0.1.0/README.md#quick-start-minimal-core). |
| High | Set `migration.enabled=true` on first install. The pre-install Job names the regular ServiceAccount and relies on regular release policy and possibly SealedSecrets. On upgrade it matches the workload selector. | `migration-job.yaml`, `networkpolicy.yaml`. Order a dedicated policy before the isolated hook. Use existing credentials. See [RunCLI](https://github.com/karma-git/appkit-go/blob/v0.1.0/appkit/app.go). |
| High | Enable public and private Traefik routes with just hostnames. Both use websecure. Two Gateways in a shared namespace also get namespace-wide access to both ports. | `routes.yaml`, `networkpolicy.yaml`. Require private entrypoints and select Gateway pods per route. See the [exposure matrix](https://github.com/karma-git/appkit-go/blob/v0.1.0/docs/architecture.md#exposure-matrix). |
| Medium | Set `ports.admin.enabled=false`, change only `env.HTTP_PORT`, disable a routed Service or set `lifecycle.shutdownDelay=25s`. Probes, targets or drain budgets can disagree with the binary. | `validate.yaml`, `values.schema.json`, `_helpers.tpl`. Check [typed settings](https://github.com/karma-git/appkit-go/blob/v0.1.0/appkit/config/config.go) and [shutdown budgets](https://github.com/karma-git/appkit-go/blob/v0.1.0/docs/runtime.md#shutdown-budgets) before rollout. |

## Disposable smoke test

Run the blocks in one dedicated Bash shell from the repository root with Go 1.26+, Helm 3.18.6, kubectl, local Docker and k3d. Repeat with `profile=checkout` in a fresh cluster. The [fixture](../../tests/charts/testdata/appkit/main.go) runs portless unless `WEB=true` and registers a PostgreSQL migrator only for the migration command. The [web overlay](../../tests/charts/testdata/appkit/web.yaml) uses synthetic data and k3s's bundled Traefik.

```bash
set -euo pipefail
tmp=$(mktemp -d)
profile=released
name="appkit-$(date +%s)-$$"
export KUBECONFIG="$tmp/config" GOWORK=off
export DOCKER_HOST=unix:///var/run/docker.sock
ctx=k3d-$name
k() { kubectl --context "$ctx" "$@"; }
h() { helm "$@" --kube-context "$ctx"; }
bash hack/check-helm-consumers.sh "$tmp/builds"
(
  cd "$tmp/builds/$profile"
  go version -m smoke
  printf 'FROM scratch\nCOPY --chmod=0555 smoke /smoke\nENTRYPOINT ["/smoke"]\n' >Dockerfile
  docker build --network=none -t "appkit-smoke:$name" .
)
k3d cluster create "$name" --image rancher/k3s:v1.35.5-k3s1 \
  --kubeconfig-update-default=false --kubeconfig-switch-context=false --no-lb \
  --api-port 127.0.0.1:16479 --k3s-arg '--disable=servicelb,metrics-server,local-storage@server:0'
umask 077
k3d kubeconfig get "$name" >"$KUBECONFIG"
test "$(kubectl config current-context)" = "$ctx"
test "$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')" = https://127.0.0.1:16479
test "$(k get nodes -o name)" = "node/$ctx-server-0"
docker save "appkit-smoke:$name" | docker exec -i "$ctx-server-0" ctr images import -
base=(--set "image.repository=appkit-smoke,image.tag=$name,image.pullPolicy=Never,replicaCount=1" --wait --timeout 2m)
h install core charts/app "${base[@]}"
k get pods,svc -l app.kubernetes.io/instance=core
h upgrade core charts/app "${base[@]}" --set lifecycle.shutdownDelay=500ms
```

Expect one Ready core pod and no Service. Provision the disposable database, wait for Traefik and exercise install and upgrade.

```bash
k run pg --image=postgres:17-alpine --env=POSTGRES_PASSWORD=synthetic-fixture --port=5432 --restart=Never
k expose pod pg --port=5432
k wait pod/pg --for=condition=Ready --timeout=2m
for attempt in {1..30}; do
  if k exec pg -- pg_isready -h 127.0.0.1 -U postgres; then break; fi
  sleep 1
done
k exec pg -- psql -U postgres -c "CREATE ROLE ddl LOGIN PASSWORD 'fixture-only';" -c "CREATE DATABASE smoke OWNER ddl;"
printf 'fixture\r\n' >"$tmp/token"
k create secret generic runtime --from-file=token="$tmp/token"
k create secret generic migrator --from-literal=dsn='postgres://ddl:fixture-only@pg:5432/smoke?sslmode=disable'
k -n kube-system wait --for=create deployment/traefik --timeout=2m
k -n kube-system rollout status deployment/traefik --timeout=2m
web=(charts/app "${base[@]}" -f tests/charts/testdata/appkit/web.yaml)
h install web "${web[@]}"
k logs job/web-migrate
k logs deploy/web
k exec pg -- psql -U postgres -d smoke -c '\dt'
k exec -n kube-system deploy/traefik -- wget -T 2 -SO- http://web.default:8180/ping
# Expect connection refusal from this peer to admin.
if k exec -n kube-system deploy/traefik -- wget -T 2 -SO- http://web.default:9190/readyz; then exit 1; fi
# Expect BackoffLimitExceeded and the same Deployment generation.
k get deploy web -o jsonpath='{.metadata.generation}'
if h upgrade web "${web[@]}" --set-string migration.env.BREAK_MIGRATION=true,env.REVISION=broken; then exit 1; fi
k get deploy web -o jsonpath='{.metadata.generation}'
h upgrade web "${web[@]}" --set-string env.REVISION=fixed
```

Verify UID 65532, mode 0440, the file winning over the fallback, a completed Job and table `fixture`. Use `k -n kube-system port-forward svc/traefik 18788:80` and send `curl -i -H 'Host: smoke.example.test' http://127.0.0.1:18788/ping`. Expect 204 and 404 for `/healthz`, `/readyz`, `/metrics`, `/debug/pprof/`, `/mcp` and `/internal`. Forward the web pod's admin port separately with `k port-forward deploy/web 19190:9190`. Follow its logs, delete that pod normally and check `/readyz` changes from 200 to 503 while `/healthz` stays 200 during drain. Look for `RunCLI exited cleanly`.

Stop the forwards and clean up the test cluster, local fixture image and temporary files even if a check fails. Use only the names created above.

```bash
k3d cluster delete "$name"
docker image rm "appkit-smoke:$name"
rm -rf -- "${tmp:?}"
```
