# CI spec for fake-filesystem-for-agents

Behavioral supplement to the shared digitalygo CI specification. It is pseudocode, not workflow YAML.

Precedence: nonwaivable shared invariants, then entries in this file, then shared defaults. A missing section means shared defaults.

## Scope and non-goals

```text
repository: digitalygo/fake-filesystem-for-agents
repository id: 1274268511
visibility: public, verified at runtime from trusted GitHub event metadata
covers: ci, release, trigger-build, trigger-build-privileged, docker publish, docker publish privileged, weekly vulnerability monitoring, CODEOWNERS, and AGENTS baseline
does not cover: product runtime contracts, Compose definitions, or protected DRC/EXP artifacts
live evidence: this file records configured contracts, the verified cutover pilot run and issue documented under weekly vulnerability monitoring, and historical readiness facts; it does not claim any additional live workflow run, release, publication, or gate pass
```

## Bundle components and outputs

```text
release automation: repository helpers .github/scripts/release.py and release_model.py; semantic-release and .releaserc.json are retired
dependency updates: none; routine Renovate is disabled and must not be reintroduced; no Renovate configuration exists
codeowners: .github/CODEOWNERS; canonical existing ownership retained, local substrate/traces/** override retained, explicit .security/** owners added, stale .releaserc.json ownership removed
outputs:
    api: container, repository-root Dockerfile target api, image ghcr.io/digitalygo/fake-filesystem-for-agents-api
    migrate: container, repository-root Dockerfile target migrate, image ghcr.io/digitalygo/fake-filesystem-for-agents-migrate
    converter: container, repository-root Dockerfile target converter, image ghcr.io/digitalygo/fake-filesystem-for-agents-converter
native and store outputs: none
container outputs only: linux/amd64, DIGITALYGO_CONTAINER_VERSION runtime environment and OCI version label, immutable digest publication, exact-digest post-push secret scan, weekly vulnerability monitoring, complete tag set
checksum-pinned runtime provisioning: repository-local composite action .github/actions/setup-python/action.yml backed by .github/actions/setup-python/setup-python.sh for Python 3.13.12 and job-local Docker Buildx plugin provisioning from official release assets, never unverified setup actions
```

## Branches, releases, and manual trigger

```text
releasing branches: dev, alpha, beta, main
alpha is the current default branch; alpha, beta, and main are protected; dev is not protected and releases exist to test containers before promotion
release trigger: split read-only CI and privileged execution
    prerequisite: .github/workflows/ci.yml succeeds for the exact push SHA on [dev, alpha, beta, main]; no pending, failed, or pull request run authorizes publication; [skip ci] does not release
    privileged workflow: .github/workflows/release.yml on workflow_run of "ci" (completed) for branches [dev, alpha, beta, main]; serializes by branch with queue max; permissions contents: read; fixed to trusted default branch alpha (verifies github.ref == refs/heads/alpha, github.event.repository.default_branch == alpha, github.workflow_ref, and exact 40-char github.workflow_sha); verifies upstream name "ci", path .github/workflows/ci.yml, push event, conclusion success, canonical repository and repository id, allowed releasing branch, and exact 40-char upstream SHA
    trust boundary and checkouts: checks out the target branch commit as data into release-source (fetch-depth 0, persist-credentials false; no credentials, no artifacts, no cache) and separately checks out trusted workflow automation from github.workflow_sha into .trusted-automation (fetch-depth 1, persist-credentials false); verifies HEAD SHAs, non-shallow history, clean status, and reachability from alpha and the release branch; verifies the trusted repository-local Python setup action and helper before invoking them; runs python3 -I -B .trusted-automation/.github/scripts/release.py with exact source branch/SHA outputs and Python 3.13.12 runtime assertions
    stale-release head/descendant guard: release.yml emits a notice when the upstream commit differs from origin/<branch>; release.py verifies the authoritative GitHub API ref refs/heads/<branch> before planning metadata, before resuming an orphan release, before creating a tag, and again after creating a tag (before creating the GitHub release), skipping publication if the branch head moved (noting when a tag was already created before the move, without creating a GitHub release for the older commit); release.py also checks all non-draft published GitHub releases in the same channel and skips publication without creating a tag or release if the requested commit is a strict ancestor of an already-published same-channel release commit
conventional commit release types:
    feat: minor
    fix: patch
    chore, refactor, build: patch
    feat or fix with ! or a BREAKING CHANGE footer: major
    ci, docs, test, style, perf: never trigger a release, even with a breaking marker
skip markers:
    [skip ci] in the head commit blocks the release job and excludes that commit from release planning
    [skip release] is read from the commit message source only, case-insensitive; it prevents that commit from triggering a release on its own, while the commit remains in the release range and notes when another eligible commit triggers a release
version calculation: highest bump across unreleased commits, including conventionally named merges; a higher bump starts a new prerelease core; stable promotion from alpha uses the highest bump since the last stable release; tag-only orphans reserve their version but are not published baselines
release tags: v-prefixed; stable releases use vX.Y.Z; dev, alpha, and beta releases use vX.Y.Z-channel.N
version collisions: advance to the next channel-aware version instead of failing, bounded by the helper collision limit
channel mapping: stable to main, alpha to alpha, beta to beta, dev to dev
token: existing organization RELEASE_TOKEN secret is required in privileged release and trigger-build jobs only; missing RELEASE_TOKEN fails and never falls back to GITHUB_TOKEN; never exposed to request workflows, pull_request, or test jobs
manual trigger: split read-only request and privileged execution
    request workflow: .github/workflows/trigger-build.yml on repository_dispatch (type content-update) and workflow_dispatch; permissions contents: read only; no secrets, no checkout, no write scope, no artifacts, no cache; validates the trigger event and confirms workflow_dispatch targets a releasing branch ref (dev, alpha, beta, main)
    privileged workflow: .github/workflows/trigger-build-privileged.yml on workflow_run of "Trigger new release and build" (completed) for branches [dev, alpha, beta, main]; permissions contents: read; fixed to trusted default branch alpha (verifies github.ref == refs/heads/alpha, github.event.repository.default_branch == alpha, github.workflow_ref, and exact 40-char github.workflow_sha); verifies upstream name "Trigger new release and build", conclusion success, canonical repository and repository id, allowed releasing branch, expected upstream workflow path, and exact 40-char upstream SHA
    target binding: workflow_dispatch targets the exact upstream branch and upstream SHA; repository_dispatch requires upstream branch alpha and targets main; separate requests bind the triggering run ID to commit identity and retry non-fast-forward pushes, while replay of an already applied request does not create another commit
    trust boundary and checkouts: checks out the target branch as data into target-source (fetch-depth 0, persist-credentials false; no credentials, no artifacts, no cache) and separately checks out trusted workflow automation from github.workflow_sha into .trusted-automation (fetch-depth 1, persist-credentials false); verifies HEAD SHAs, non-shallow history, clean status, and reachability from alpha and the target branch; verifies the trusted repository-local Python setup action and helper before invoking them; runs python3 -I -B .trusted-automation/.github/scripts/trigger_build.py to push one empty commit with message "chore: trigger release and build pipeline" and performs no build or validation itself
historical authorization: docs/readiness-release.md records the semantic-release-era commit and push authorization as historical; that historical authorization is not current approval for release publication
```

## CI workflow and runners

```text
workflow ci: .github/workflows/ci.yml
    required check name: ci, single job ci
    triggers: push and pull_request for branches [dev, alpha, beta, main]
    permissions: contents: read only; no workflow secrets, no registry login, no push, no write scope
    runner: ubuntu-24.04, compatible GitHub-hosted Linux X64, non-root
    runner preflight before checkout and runtime bootstrap:
        verify canonical repository and repository id, public visibility, push or pull_request event, github-hosted family, Linux X64, non-root user, trusted TLS roots, and required host tools
        verify docker CLI, docker compose plugin, and Docker daemon availability before any bootstrap
        fail closed with an actionable error naming the unsatisfied requirement
    checkout: actions/checkout pinned to immutable v7.0.1 SHA 3d3c42e5aac5ba805825da76410c181273ba90b1, exact github.sha, fetch-depth 1, persist-credentials false
    Python: repository-local composite action .github/actions/setup-python (action.yml backed by setup-python.sh) invoked from the trusted checkout, with python-version 3.13.12, architecture x64, check-latest false, update-environment true, and job-scoped AGENT_TOOLSDIRECTORY under runner.temp; the helper requires non-root Linux X64, verifies the approved Ubuntu 24.04 or 22.04 platform, downloads the official actions/python-versions release 3.13.12-21673645133 asset python-3.13.12-linux-24.04-x64.tar.gz SHA-256 2e5c026d1235d7d2358d58416097d2bb65d15685168f5ae0efeb11ddd110f2bf (Ubuntu 22.04 asset python-3.13.12-linux-22.04-x64.tar.gz SHA-256 fcc79ddac5c4c980a388abb14db644fa8325f570720e80e63620fbb4f5f6b307), verifies the SHA-256 before extracting or activating anything, extracts only the verified relocatable runtime into job-scoped AGENT_TOOLSDIRECTORY, validates the exact 3.13.12 runtime and TLS roots before activation, and exports python-path plus job-local PATH/LD_LIBRARY_PATH without root, host mutation, or the runner-reserved RUNNER_TOOL_CACHE; native host prerequisites are explicitly guarded by job preflight and helper checks, and no tool or dependency cache exists outside the isolated job runtime
    exact runtime assertion: isolated python3 -I -B checks sys.version_info[:3] == (3, 13, 12) and trusted TLS roots, and verifies the setup action python-path and resolved interpreter path stay under a separate EXPECTED_PYTHON_ROOT before any gate
    gates:
        make lint
        compile every .github/scripts/*.py and .github/scripts/tests/*.py with py_compile into job scratch via PYTHONPYCACHEPREFIX under runner.temp and fail if repository bytecode appears
        full Python gate suite: python3 -m unittest discover -s .github/scripts/tests -v
        docker compose config and docker compose --profile app config
        make test, the authoritative real integration and merged repository-wide Go coverage gate at or above 90.0%
        build all three production Dockerfile targets api, migrate, and converter with test SemVer 1.2.3-alpha.1+build.42 and commit revision; inspect actual local IMAGE config to assert the runtime DIGITALYGO_CONTAINER_VERSION entry, OCI version label, and OCI revision label; no registry push, login, or secret is used
    artifact contract: upload-artifact pinned to immutable v7.0.1 SHA 043fb46d1a93c77aae656e7c1c64a875d1fc6a0a, name coverage, path coverage/, if-no-files-found error, uploaded on success() || failure()
```

## Docker multi-image publication

```text
publish trigger: split read-only request and privileged execution
    request workflow: .github/workflows/docker-publish.yml (name "Docker publish") on release (published) and workflow_dispatch with required string tag input; run-name encodes canonical coordinates (release <tag> <sha> for release events, workflow_dispatch <tag> for manual dispatch); permissions contents: read only; single request job on ubuntu-latest (5-minute timeout) that records the request only; no secrets, no checkout, no write scope, no artifacts, no cache
    privileged workflow: .github/workflows/docker-publish-privileged.yml (name "Docker publish privileged") on workflow_run of "Docker publish" (completed); top-level permissions contents: read (validate adds actions: read; build-scan and promote add packages: write; dispatch and notify keep contents: read); concurrency docker-publish-<workflow_run.id> (cancel-in-progress false) and promote concurrency docker-publish-promote-<repository> (queue max, cancel-in-progress false)
    trust boundary and upstream validation: every job (validate, build-scan, promote, dispatch, notify) is fixed to trusted default branch alpha (verifies canonical repository and repository id, public visibility, default_branch == alpha, refs/heads/alpha, event_name == workflow_run, workflow name "Docker publish privileged", workflow_ref .github/workflows/docker-publish-privileged.yml@refs/heads/alpha, exact 40-char github.workflow_sha, github-hosted Linux X64 non-root runner, and trusted TLS roots); validate verifies upstream workflow id 337255950, name "Docker publish", conclusion success, canonical upstream repository and id, allowed event (release or workflow_dispatch), bounded display_title (<= 255 chars matching canonical event/tag and optional SHA), exact 40-char upstream head SHA, expected tag/branch and .github/workflows/docker-publish.yml path, then fetches the upstream run via GitHub API and validates it with docker-publish.py verify-request-run (docker_publish_request.py)
outputs: api, migrate, and converter must form one complete set; failure or absence of any output fails publication
build and scan order:
    check out trusted workflow automation from github.workflow_sha into .trusted-automation (fetch-depth 1, persist-credentials false) separately from the release-source checkout at the exact release tag or commit and verify the trusted repository-local Python setup action and helper before invoking them
    validate release tag, channel, branch, release metadata, exact release commit binding, tag reachability, and all three required Dockerfile targets
    release commit binding (including manual workflow_dispatch): GitHub release target_commitish must be an exact lowercase 40-character commit SHA matching the peeled release tag commit, or for branch-only target_commitish on reviewed legacy releases the peeled release tag commit must match the exact legacy SHA in LEGACY_RELEASE_COMMITS (.github/scripts/docker_publish_version.py); unreviewed branch-only targets and SHA mismatches fail closed
    build each component for linux/amd64 and push by digest only to its GHCR image; no tag is attached at this stage; no across-run build cache
    Docker Buildx v0.39.1 is provisioned from the official docker/buildx release asset buildx-v0.39.1.linux-amd64 with SHA-256 903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4 into a job-local DOCKER_CONFIG Docker CLI plugin under runner.temp, with the checksum verified before installation or execution and DOCKER_CONFIG established before GHCR login so login credentials are preserved; the build-scan preflight explicitly guards Docker CLI/daemon and host tools, a docker-container builder is then created directly with the identical pinned BuildKit v0.35.2 image digest sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c, and the builder actually used is checked before build; no unverified setup action bootstraps the plugin
    build-scan and promotion provision crane v0.22.1 in job scratch, verify the upstream archive SHA-256 0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0, and assert the selected path and version before registry operations
    verify the pushed digest and actual remote image config runtime DIGITALYGO_CONTAINER_VERSION plus OCI labels against the release version and commit
    scan the exact remote digest, never a local rebuild or tag, for secrets in image layers and config in every mode only; no vulnerability scanner flag, severity gate, triage step, or release disposition step applies in docker publish after cutover; Trivy v0.69.3 Linux amd64 archive SHA-256 from the official release asset: 1816b632dfe529869c740c0913e36bd1629cb7688bd5634f4a858c1d57c88b75
    on scan failure explain the sanitized cause directly in the visible job output and stop before any tag is created or moved
    promote all three tags only after all scans pass, using the complete evidence set for api, migrate, and converter
version contract:
    DIGITALYGO_CONTAINER_VERSION is normalized SemVer: strip one optional leading v, preserve prerelease and build metadata, expose it in runtime Env of every shipped image and in OCI labels
    Docker tag mapping replaces '+' with '_' in version tags; runtime Env keeps '+'; metadata-free immutable pins use '-<12-char-sha>', and build-metadata pins use '__<12-char-sha>' so they cannot collide with any version tag; existing metadata-free pins are not changed
    immutable digest references are ghcr.io/digitalygo/fake-filesystem-for-agents-<component>@sha256:<digest>
tags:
    stable release: mapped X.Y.Z version tag, immutable pin as defined above, and rolling X.Y, X, and latest tags evaluated independently within the matching minor version, major version, and all stable releases, respectively
    alpha, beta, dev prerelease: mapped X.Y.Z-channel.N version tag, immutable pin as defined above, and when alias eligible the channel alias only; prereleases never receive numeric floating aliases
    alias eligibility: only the newest published release in each alias scope may move that alias; ordering uses SemVer precedence, with build-metadata ties ordered by UTC published_at timestamp and then numeric GitHub release id; a stale release does not move the corresponding alias
    incomplete digest, evidence, platform, component, or tag set fails closed
    no raw vulnerability or secret report is uploaded; evidence and status artifacts are separate from scanner scratch
notification: optional KChat webhook message starts with exact success or failure emoji and reports repository, release tag, commit, and outcome; missing KCHAT_WEBHOOK_URL skips without failing
swarm dispatch: optional after tags are created and scans passed; sends event_type renovate-run to digitalygo/swarm with source repository, release tag, commit, run id, and all three image references; missing token or failed capability probe skips; failure after tags fails the dispatch job
deployment event distinction: the existing renovate-run name is the optional Swarm deployment hook only; it does not enable routine Renovate dependency updates, which remain disabled and must not be reintroduced
```

## Weekly vulnerability monitoring

```text
stage: post-cutover; migrated to weekly vulnerability monitoring after the verified manual default-branch alpha pilot run
cutover evidence:
    pilot run: https://github.com/digitalygo/fake-filesystem-for-agents/actions/runs/51747644433
    source SHA: 009093c50eacc7de98841693d93681b9284a0351 on branch alpha
    pilot result: no operational failures across all 6 pinned subjects; the findings-only issue https://github.com/digitalygo/fake-filesystem-for-agents/issues/11 records exact branch alpha and scanned commit 009093c50eacc7de98841693d93681b9284a0351
    pilot subjects:
        ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:3162dab9986e7a05fde6330878b791f2edf84f089cdbc70a59930643e4cca838
        ghcr.io/digitalygo/fake-filesystem-for-agents-migrate@sha256:9aedd9af9a004b3764cd54708e2262533e7b4bdc8f69e102226390a63e116bf6
        ghcr.io/digitalygo/fake-filesystem-for-agents-converter@sha256:7cb079768059c34e866da000c895ccc0fcb67d80d1794433c2a7db20da588d8b
        ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:c11141ec21a9013b88bd416f417585686674be88665fb9686ffd475ea405eb89
        ghcr.io/digitalygo/fake-filesystem-for-agents-migrate@sha256:995b12d0e4b0a78f603959655d84b347d970a2be72f381663ed10d5a69ec747b
        ghcr.io/digitalygo/fake-filesystem-for-agents-converter@sha256:8c5945570fa11df13c91eeb84684f04e30c243d6e711991191c39d9069217d7e
    release and deploy integration: unchanged; no ad-hoc release or deploy integration change is part of this cutover
    recorded risk exceptions: none
workflow: .github/workflows/weekly-vulnerability-monitoring.yml
actual files:
    .github/workflows/weekly-vulnerability-monitoring.yml
    .github/scripts/weekly_vulnerability.py
    .github/scripts/weekly_scan.py
    .github/scripts/weekly_coverage.py
    .github/scripts/weekly_inventory.py
    .github/scripts/weekly_common.py
    .github/scripts/evaluate_trivy.py
    .github/scripts/weekly_tools.sh
    .github/scripts/weekly_report.py
    .security/weekly-inventory.json
    .security/vulnerabilities.json
    .github/scripts/tests/test_weekly_*.py
    .github/actions/setup-python/action.yml
    .github/actions/setup-python/setup-python.sh
triggers and trust:
    schedule cron '37 6 * * 2' and workflow_dispatch only; no push, pull_request, pull_request_target, workflow_call, or workflow_dispatch inputs
    trusted branch refs/heads/alpha and trusted default branch alpha, canonical repository and repository id, public visibility, compatible GitHub-hosted Linux X64 runner, non-root user
    read-only scanner job with contents: read and packages: read; no secrets; no tagging, publishing, deploying, or exception approval
jobs:
    scan: job-scoped scratch under runner.temp, checksum-pinned crane v0.22.1 and Trivy v0.77.0 provisioned by weekly_tools.sh, current database, unfiltered vulnerability JSON across severities including findings without fixes, inventory and coverage validation, evaluation against .security/vulnerabilities.json
    deadline: the 35-minute budget starts at the hosted runner guard and reserves 10 minutes of the 45-minute scan job for summary and handoff; report completed findings and operationally mark unfinished subjects when the budget expires
    report: separate trusted job needing scan, runner ubuntu-24.04, permissions actions: read, contents: read, issues: write; never scans, installs scanners, or checks out untrusted code; publishes or updates one English issue per scanned branch using sanitized summary transport
coverage: inventory default_branch alpha, platform linux/amd64, all three components api, migrate, converter
    active alpha channel current source: id alpha-current, alpha alias tag, version tag 1.1.0-alpha.6, and immutable 1.1.0-alpha.6-b46c1c6fc7df from v1.1.0-alpha.6, source commit b46c1c6fc7dfb667a7ba3d55938384a871c7ce62, legacy_missing_container_version true, digest-pinned to expected_digests:
        api: sha256:3162dab9986e7a05fde6330878b791f2edf84f089cdbc70a59930643e4cca838
        migrate: sha256:9aedd9af9a004b3764cd54708e2262533e7b4bdc8f69e102226390a63e116bf6
        converter: sha256:7cb079768059c34e866da000c895ccc0fcb67d80d1794433c2a7db20da588d8b
    active alpha documented rollback source: id alpha-rollback-v1.1.0-alpha.3, version tag 1.1.0-alpha.3, and immutable 1.1.0-alpha.3-688a99b722fe from v1.1.0-alpha.3, source commit 688a99b722fe8825968fc0472293b602dc8a3f6f, no alias on rollback, legacy_missing_container_version true, digest-pinned to expected_digests:
        api: sha256:c11141ec21a9013b88bd416f417585686674be88665fb9686ffd475ea405eb89
        migrate: sha256:995b12d0e4b0a78f603959655d84b347d970a2be72f381663ed10d5a69ec747b
        converter: sha256:8c5945570fa11df13c91eeb84684f04e30c243d6e711991191c39d9069217d7e
    v1.1.0-alpha.7 has a published GitHub release but no promoted GHCR image and is outside the shipped inventory
    dev, beta, and main channels are conditional and inactive only while no published release has image tags; check exact registry version and immutable pin tags on every channel, even when the rolling alias is absent or unchanged; an untracked or partial tag set is an operational failure and does not erase confirmed findings
    alpha v1.1.0-alpha.2 and v1.1.0-alpha.4 are explicitly retired, not current or supported rollback versions; the inventory matches each retirement on its exact release revision
    channel rollover: .security/weekly-inventory.json must be manually updated when a channel rolls over so expected digests and sources remain accurate; nonexistent or changed coverage fails closed
    scan every supported released source and platform; unresolved, changed, or unsupported coverage is an operational failure, not a clean result
reports and issues:
    no raw vulnerability or secret report is uploaded, retained, or committed; scanner scratch and reports stay in job-scoped runner.temp paths discarded on ephemeral teardown
    actionable HIGH/CRITICAL findings open or update the issue and leave the scan successful; operational failures fail the run; low and medium findings do not raise an issue on severity alone
    issue update records the affected branch, scanned commit, and whether vulnerabilities were found, the scan could not complete, or both; repeated alerts refresh the open issue; a clean scan leaves an open issue for manual closure
    valid suppressing entries in .security/vulnerabilities.json are exact-scope, reviewed through a PR, and expire; an agent cannot approve its own exception; not_affected, mitigated, and risk_accepted remain distinct
cutover condition: satisfied by the recorded manual default-branch alpha pilot run and findings-only issue above; the legacy Docker publish fixable HIGH/CRITICAL vulnerability gate was removed in the same change with no recorded risk exceptions, no ad-hoc release or deploy integration change, and with existing exact-digest secret scanning, immutable promotion, Swarm dispatch, KChat notification, and other CI gates unchanged
```

## Release, publish, signing, and secrets

```text
publish paths: GitHub release from release.py after successful push CI via release.yml, and GHCR digest plus tags from docker-publish-privileged.yml (requested by docker-publish.yml)
signing: none configured
secrets by name:
    RELEASE_TOKEN: existing organization secret used in privileged release (release.yml) and trigger-build (trigger-build-privileged.yml) jobs only; never exposed to request workflows, pull_request, or test jobs; no GITHUB_TOKEN fallback
    GITHUB_TOKEN: built-in scoped token only where required; actions: read in docker-publish-privileged validate and weekly reporter; packages: write only in docker-publish-privileged build-scan and promote; issues: write only in weekly reporter; never exposed to request workflows or untrusted fork code
    KCHAT_WEBHOOK_URL: optional docker-publish-privileged notify job only
    SWARM_REPOSITORY_DISPATCH_TOKEN: optional docker-publish-privileged dispatch job only
CI trust boundary: no secrets, no github.token expression, no registry authentication, and no push path in ci.yml; public fork and pull request jobs run on GitHub-hosted runners under normal fork restrictions
pull request and fork jobs never receive release, signing, store, or publish credentials
```

## Runner exceptions

```text
exceptions: none
public repository jobs use compatible GitHub-hosted runners only and never target, route to, or fall back to a persistent self-hosted pool
runner placement: ci, release, trigger-build-privileged, docker-publish-privileged, and weekly monitoring use ubuntu-24.04 with runtime guards and platform-verified assets; request-only trigger-build and docker-publish use ubuntu-latest
```

## Baseline and ownership

```text
AGENTS.md: canonical agents quality baseline merged with the repository-specific ~500 line readability preference; readability is not a hard cap and never reduces test depth or coverage
CODEOWNERS: canonical ownership preserved, substrate/traces/** local override preserved, .security/** explicitly owned by @lucanori @lorenzocamporesi, stale .releaserc.json ownership removed
retired configuration: semantic-release and Renovate configuration are absent; do not reintroduce routine Renovate
```
