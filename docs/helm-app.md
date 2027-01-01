# Helm app migration and releases

Use [the chart guide](../charts/app/README.md) to choose listeners and [the test guide](developers/helm-app.md) to verify a build. Helm is optional. No SDK import or dependency changes are needed.

| Chart | SDK | Status |
| --- | --- | --- |
| `app` 0.1.0 | [AppKit Go v0.1.0](https://github.com/karma-git/appkit-go/tree/cf68d346e5a4c21ea12c87966d53377fb38e85ea) | Supported pair. The fixture also builds against the checkout to detect drift. |
| `app` 0.0.1 | Existing consumer pins | Legacy upgrade source. Implicit listeners and probes are unsuitable for a portless binary. No general SDK compatibility claim. |

Chart tags are `helm-app-vX.Y.Z`. SDK tags are `vX.Y.Z`. Select them independently. A change to one does not require a matching version of the other. The OCI pull address remains `oci://ghcr.io/karma-git/charts/app`. The chart version in Git does not prove availability in GHCR.

## Upgrade and rollback

1. Keep exact OCI pins until a separately reviewed upgrade. An external service generator pins `ghcr.io/karma-git/charts`, chart `app`, version `0.0.1` for generated GitOps applications. Its examples, onboarding and architecture references need a coordinated follow-up. No caller or pin changes here. Code search cannot enumerate private deployments.
2. Save the last known-good chart and image digests, revision, complete values and database recovery plan. For Git consumers, move the source path to `karma-git/appkit-go/charts/app` at a verified revision after cutover. Leave OCI references unchanged.
3. For [0.0.1](https://github.com/karma-git/quiet-llama/tree/b3fa9b925b7199426fbc7e2bbd34f831c22892f9/charts/app), follow the [breaking defaults guide](../charts/app/README.md#upgrade-from-001). Render both versions, review listener, probe, route, Secret and policy differences and stage with explicit values and `--reset-values`. Check first-install and upgrade hooks with existing credentials. Test admin denial and readiness during drain.
4. If a migration fails, inspect the hook Job and policy before retrying. Check the running Deployment generation. For a bad rollout revert the GitOps pin and values or use `helm rollback RELEASE REVISION --wait` in the intended environment. Verify probes, routing and the previous image. Helm cannot undo database changes. Use compatible migrations or the application's tested recovery procedure. Never move a released tag.

## Source and cutover inventory

[Quiet Llama #24](https://github.com/karma-git/quiet-llama/issues/24) and [PR #25](https://github.com/karma-git/quiet-llama/pull/25) produced [the imported revision](https://github.com/karma-git/quiet-llama/tree/df3cbd4de0bdcdcc2fd64cba18193bbf93ca9236). The chart retains its [Apache 2.0 license](../charts/app/LICENSE), maintainer, name and version. Only project links and documentation changed in the chart. The SDK retains its [MIT license](../LICENSE).

- `charts/app` includes the schema, defaults, templates, shared pod and listener helpers, guide, license and packaging exclusions. [The regression suite](../tests/charts/test_app.py) includes its own Helm and YAML helpers. [The consumer](../tests/charts/testdata/appkit/main.go) and [web values](../tests/charts/testdata/appkit/web.yaml) are unchanged.
- The standalone [validation](https://github.com/karma-git/quiet-llama/blob/df3cbd4de0bdcdcc2fd64cba18193bbf93ca9236/.github/workflows/helm-app.yml) and [release](https://github.com/karma-git/quiet-llama/blob/df3cbd4de0bdcdcc2fd64cba18193bbf93ca9236/.github/workflows/helm-app-release.yml) workflows have no reusable workflow callers in that tree. Its release table says pending. No chart-tagged release or matching tag was visible in either repository on 2027-01-01. The source publisher had zero visible runs.
- The separate cleanup should point the source README, docs index, user and developer indexes, release table and guide to this destination. Update `docs/catalog.py` and the Markdown driving [Helm-App](https://github.com/karma-git/quiet-llama/wiki/Helm-App), [Develop-Helm-App](https://github.com/karma-git/quiet-llama/wiki/Develop-Helm-App) and Releases. Verify Home, Users and Developers after Wiki regeneration. Keep shared helpers, generic CI and `charts/extra`.

## Publication gates

On 2027-01-01 the anonymous GHCR pull token request returned 403. With existing credentials the registry returned `NAME_UNKNOWN` for the tag list and `MANIFEST_UNKNOWN` for 0.0.1 and 0.1.0. Package and version API lookups returned 404 and the account listing required `read:packages` (403). Package existence, visibility, linked repository, versions, immutable digests and destination write access remain unverified. A local OCI round trip only tests packaging and transport.

1. Have the package owner check the exact namespace, link, visibility, all versions, historical publisher and manifest digests in GHCR. Verify anonymous pulls of published pins and compare with known-good artifacts. Resolve any missing consumer version before cutover. Stop on denied or ambiguous reads.
2. If the package exists and access is missing, the minimal request is **Manage Actions access → karma-git/appkit-go → Write** on `charts/app` alone. Retain the old route during verification. If the owner confirms the package has never existed, separately authorize first publication, linkage and intended public pull access. No package or permission changes are part of this import.
3. Require owner approval of both workflows before adding them. Run `task helm-app` on read-only PRs and main alongside SDK checks. Only explicit chart tags on reviewed main history may publish. Verify strict numeric SemVer against [Chart.yaml](../charts/app/Chart.yaml), rerun validation, serialize publication and fail closed on any existing version or uncertain registry state. Coordinate a single active publisher with the owner before tagging. Keep Go release automation separate.
4. After independent review and merge verification, require a separately authorized release through the approved route. Record commit, workflow run, package linkage, OCI manifest digest and archive checksum. Pull anonymously into a clean directory, compare the archive, rerender and recheck existing pins. Only then retire the source chart, tests and publisher in a linked, independently reviewed cleanup. If continuity fails, keep the old distribution and stop new releases.

### Proposed workflow split

Both additions are pending approval. Pin actions by full SHA, verify tool downloads, disable checkout credential persistence and use job-local temporary directories with immediate cleanup. No artifact uploads are needed.

- `helm-app.yml` would validate pull requests and pushes to main with `contents: read`. Cover chart, test and fixture trees, both check scripts, Task and pre-commit configuration, both workflows and SDK changes. Follow the existing repository and actor restrictions on ARC, with the same pinned Go job container. Install the [chart tools](developers/helm-app.md) and run `task helm-app` without secrets, Docker or cluster access.
- `helm-app-release.yml` would run only on `push.tags: ['helm-app-v*']` in this repository. Reject noncanonical versions, tags outside main history and mismatched chart versions. Repeat the checks with read access. Restrict `packages: write` to a separate, serialized publish job on the verified SHA. Check the exact OCI target again before pushing to `oci://ghcr.io/karma-git/charts` with the job token. A missing tag alone cannot authorize a first push. Require confirmed package provenance, a complete inventory and exclusive publisher control first. Verify by digest and anonymous pull. Leave SDK workflows and release configuration unchanged.
