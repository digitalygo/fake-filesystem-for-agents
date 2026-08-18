# CI templates and docker publish

## Objective

Apply the digitalygo CI templates to this repository, make the Docker build publish a usable `api` image (an image that, paired with Postgres, an agent can use to write, modify, and search files), then create `main`, release `v1.0.0`, and continue on `alpha`.

## Findings

- Repo: private, default branch `alpha`, single branch, no tags, no releases, no branch protection.
- Existing `.github/workflows/ci.yml` triggers only on `main` (which does not exist), so CI never ran.
- `Dockerfile` has stages `builder`, `api`, `migrate`, `converter`; the default (last) target is `converter`, not `api`.
- Stale base-image digests: `alpine:3.22` and `postgres:18.4-alpine`. Old digests still pull but are outdated.
- `docker-publish.yml` baseline fails intentionally at `docker_manifest` (race-safe manifest guard not implemented).
- Release templates assume `main` stable plus `alpha`/`beta`/`dev` prerelease; this repo has only `alpha`.

## Plan

1. Fix Dockerfile (make `api` the default target, update stale alpine digest) and update stale postgres digest in compose.
2. Apply workflow templates: release, trigger-build, docker-publish (target api, remove manifest guard), ci triggers, releaserc, renovate (Go), CODEOWNERS, AGENTS baseline.
3. Test the Docker build locally in WSL: `docker build`, `docker compose config`, `docker compose up` full stack, `readyz`.
4. Create `main` from `alpha`, enable branch protection on `main`, release `v1.0.0`.
5. Verify workflows via `gh`.

## Decisions

- Publishable image is `api`.
- Single-arch (amd64) publication; the `docker_manifest` race-safe guard is replaced with simple digest-to-tag creation because this repo is single-arch. Full race-safe channel promotion from `references/release-publish-integrity.md` is not implemented.
- Default branch left as `alpha`; `main` is the stable release branch.

## Local verification

- `docker build` (default target): PASS, produces 10.4 MB `api` image (`USER 65534`), all three targets compile.
- `docker compose config` and `--profile app config`: PASS.
- `docker compose up --build -d`: PASS, postgres/blob-storage/converter/api healthy, migrate completed.
- `readyz`: `{"status":"ready"}`; smoke `mkdir`/`write_file`/`read_file`/`ls`/`grep`: PASS.
- YAML workflows + JSON parse: PASS. `git diff --check`: PASS.
- Unit test `TestCheckOutputSize_StatError` fails only when run as root (WSL local artifact); passes as uid 1000, matching CI runner.

## Review verdicts

- Quality gate (direct): PASS. Delta is configuration/Dockerfile only; no runtime code or tests changed; native validation via `docker build`, `docker compose config`, and YAML/JSON parse.
- Security gate (direct): PASS. No secrets committed; workflows use `github.token` for GHCR and `RELEASE_TOKEN`/webhook tokens only from secrets; Docker image runs as non-root (`USER 65534`). Known limitation: single-arch manifest promotion is not the full race-safe channel-promotion scheme from `references/release-publish-integrity.md`.
