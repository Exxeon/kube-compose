# M0 findings from the chart skeleton

What running the chart on kind showed about the assumptions in
[design.md](design.md). Tested with kro 0.10.0, Kubernetes 1.35 (kind v0.31,
Docker Desktop, kernel 6.10) and BuildKit v0.35.1. `hack/e2e.sh` repeats these
checks in CI.

## Confirmed

| Assumption | Result |
|---|---|
| kro accepts the map-keyed RGD with two Deployment collections (M0 a) | Yes. The RGD is `Active`, the `ComposeApp` CRD is created, and an instance with two prebuilt services renders every resource |
| Rendered resources are stable | Yes, once map keys are sorted (finding 6). The Deployment generation doesn't change between reconciles |
| `transformMap` (cel-go two-variable comprehensions) is available | Yes. It builds ConfigMap `<app>` from inline `content` |
| Compose conversions in CEL (M0 f) | Ports (`"80:8080"` → Service 80 → container 8080), memory (`128M` → 128 MiB), healthchecks (`CMD-SHELL` → `/bin/sh -c`), durations and the `Recreate` strategy for RWO volumes all render correctly |
| Rootless BuildKit under Pod Security `baseline` (M0 b) | Yes. Admitted, and a build with a `RUN` step, network access and a build secret succeeds |
| Admission policies (design 8.2) | They deny a baseline-but-not-restricted pod, a pod borrowing the buildkitd ServiceAccount, and another StatefulSet using that ServiceAccount. They allow a restricted pod and kro itself |
| Secrets as files under `/run/secrets` (design 4.6) | Yes, including long-form `target` and `mode` |

## Findings that change the design

1. **SimpleSchema has no "string or object" type (M0 d).** Service `secrets`,
   service `configs` and `build.secrets` fall back to the **long form only**
   (`{source, target, mode}`), as section 4.5 planned. Ignored fields whose
   Compose shape varies are declared in one shape (`depends_on: []string`).
   `object` exists for unstructured maps, which covers `restart_policy`-style
   fields but not "list or map".
2. **Hyphenated keys (M0 e):** CEL reads `x-kube-compose` as
   `x__dash__kube__dash__compose` (Kubernetes' escaping). `obj['x-kube-compose']`
   doesn't type-check. Users still write `x-kube-compose`; only the RGD's
   expressions use the escaped name.
3. **`omit()` needs kro's `CELOmitFunction` feature gate.** The chart enables it
   on the kro subchart. Platforms bringing their own kro must enable it too.
4. **Per-item validation rules exceed the API server's CEL cost budget.** Regex
   checks on each `ports` / `expose` / `volumes` item, inside an unbounded
   `services` map, are rejected when kro creates the CRD. They're removed. A bad
   port string or a bind mount now fails when kro renders the resources, visible
   in the `ComposeApp` status, instead of at admission. The map-key check on
   service names still fits the budget and stays.
5. **kro defaults a struct when any of its fields has a default.** A service
   without a `healthcheck` gets `healthcheck: {interval: 30s, …}` with no
   `test`, so expressions must check a required child (`has(…healthcheck.test)`)
   rather than the parent. This also contradicts design section 11.2: schema
   defaults *do* apply under absent parents, so some platform defaults could move
   back from CEL `orValue(...)` into the schema. Follow-up.
6. **Map iteration order isn't stable.** Building `env` from the `environment`
   map produced a different order on each reconcile, so every reconcile rolled
   the Deployment. Any list built from a map must sort the keys first
   (`.map(k, k).sort()`).
7. **Compose's `/run/secrets` collides with the ServiceAccount token mount** at
   `/run/secrets/kubernetes.io/serviceaccount`, and pods fail to start. With
   secrets, the RGD now turns off the token automount and adds the token, CA and
   namespace files to the projected `/run/secrets` volume at the same paths.
   Apps see both.
8. **Docker-link environment variables.** Kubernetes injects `DB_PORT=tcp://…`
   style variables for every Service; Compose doesn't. The RGD sets
   `enableServiceLinks: false`.
9. **kro counts a Deployment ready as soon as it exists.** The Deployment
   collections now have `readyWhen` on `observedGeneration` and
   `availableReplicas`, so a `ComposeApp` is Ready only when its services are.

## Not settled yet

- **`userns` mode** fails on kind under Docker Desktop (`mounting sysfs: operation
  not permitted`), because the node is itself a container. It needs a test on
  real nodes (EKS AL2023 / Bottlerocket with Linux ≥ 6.3).
- **Builds end to end**: `Build` resources, image wiring into `builtDeployments`
  and registry push wait for the build controller.
- **Gateway attachment**: HTTPRoutes render with the right parent and backend,
  but no Gateway was running.
- **`startupProbe` for `start_period`**, Compose `labels` on pods, `shm_size`,
  `platform`: still not in the RGD.
