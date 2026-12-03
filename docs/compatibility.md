# Compose compatibility matrix

How each [Compose Specification](https://github.com/compose-spec/compose-spec/blob/main/spec.md)
field behaves in a kube-compose `ComposeApp`. The schema rules behind it are
in [design.md section 4](design.md#4-composeapp-api).

This describes the **default RGD shipped in the Helm chart**. Platform teams can
change the RGD in `values.yaml` (design.md section 11). If they do, their
installation's behaviour may differ from this page.

## Status key

| Status | Meaning |
|---|---|
| **Supported** | Same name, same meaning, same shape as Compose |
| **Restricted** | Same name and meaning, but only one of Compose's shapes or a subset of its values is accepted |
| **Changed** | Accepted, but behaves differently on Kubernetes (the column explains how) |
| **Ignored** | Declared in the schema so valid Compose passes validation, but it has no effect |

Two rules apply everywhere:

- **Unsupported fields are ignored. Unsupported values in supported fields are
  rejected.** A `depends_on:` block is accepted and does nothing. A bind mount
  in `volumes:` fails validation, because silently losing data paths is worse
  than an error.
- **Fields Compose doesn't have are rejected.** Typos such as `enviroment:`
  still fail, because only real Compose fields are declared as ignored.

## Top level

| Field | Status | Shape / mapping |
|---|---|---|
| `name` | Changed | Taken from `metadata.name`. Not allowed in `spec` |
| `version` | Ignored | Obsolete in Compose too |
| `services` | Supported | Map keyed by service name |
| `volumes` | Restricted | See [Volumes](#top-level-volumes) |
| `configs` | Restricted | See [Configs](#top-level-configs) |
| `secrets` | Restricted | See [Secrets](#top-level-secrets) |
| `networks` | Ignored | All services share the namespace's network |
| `include` | Ignored | No filesystem to include from |
| `models` | Ignored | |
| `x-kube-compose` | Kubernetes-only | `gateway.parent_ref`, `storage_class` (default) |
| other `x-*` | Ignored | Allowed so YAML anchors keep working |

## Service names

Service keys must be valid Kubernetes names: `^[a-z]([-a-z0-9]*[a-z0-9])?$`,
at most 63 characters. Compose also allows upper case, `_` and `.`; those are
rejected.

Each service with ports gets a Kubernetes Service named **exactly** the service
key, so `db:5432` resolves as it does in Compose. Two `ComposeApp`s in one
namespace must not share service names.

## Services

| Field | Status | Shape / mapping |
|---|---|---|
| `image` | Supported | Container `image`. Ignored when `build` is set (the registry decides the name) |
| `build` | Restricted | Long form only, git contexts only. See [Build](#build) |
| `command` | Restricted | List only (exec form) → container `args` |
| `entrypoint` | Restricted | List only (exec form) → container `command` |
| `environment` | Restricted | Map only (`KEY: value`). Values are required; Compose's "inherit from shell" (`KEY:` with no value) is rejected |
| `ports` | Restricted | Short syntax strings only: `"[HOST:]CONTAINER[/tcp\|udp]"`. `HOST` becomes the Service port, `CONTAINER` the target port. With no `HOST`, the Service port equals the container port. IPs and ranges are rejected |
| `expose` | Supported | `"PORT[/proto]"` strings → Service port. Kubernetes has no separate "internal only" ports, so `expose` and `ports` behave the same |
| `healthcheck` | Changed | See [Healthcheck](#healthcheck) |
| `deploy` | Restricted | See [Deploy](#deploy) |
| `cpus`, `mem_limit`, `mem_reservation` | Supported | Legacy forms of `deploy.resources`. `deploy` wins when both are set |
| `scale` | Supported | Legacy form of `deploy.replicas` |
| `volumes` | Restricted | Short syntax strings only. `"named:/path[:ro]"` → PVC mount. `"/path"` (anonymous) → `emptyDir`. Bind mounts (`./x:/y`, `/host:/y`) are **rejected** |
| `tmpfs` | Supported | List of paths → `emptyDir` with `medium: Memory` |
| `shm_size` | Supported | `emptyDir` (`medium: Memory`, `sizeLimit`) at `/dev/shm` |
| `configs` | Supported | Short (`- web_config`) and long (`{source, target, mode}`) form. Key of ConfigMap `<app>`, `subPath`-mounted at `/<source>` or `target`. `uid` / `gid` ignored. See [Configs](#top-level-configs) |
| `secrets` | Supported | Short and long form. Key of Secret `<app>`. Mounted under `/run/secrets` (`<source>`, or `target` if relative); an absolute `target` gets its own mount. `mode` supported (default `0444`), `uid` / `gid` ignored. See [Secrets](#top-level-secrets) |
| `labels` | Restricted | Map only → pod labels |
| `annotations` | Restricted | Map only → pod annotations |
| `user` | Restricted | Numeric `"uid[:gid]"` only → `runAsUser` / `runAsGroup`. User names are rejected |
| `group_add` | Restricted | Numeric GIDs only → `supplementalGroups` |
| `working_dir` | Supported | `workingDir` |
| `read_only` | Supported | `readOnlyRootFilesystem` |
| `tty`, `stdin_open` | Supported | `tty`, `stdin` |
| `stop_grace_period` | Supported | `terminationGracePeriodSeconds`. Accepts a duration string or integer seconds |
| `post_start`, `pre_stop` | Restricted | `[{command: [...]}]` → `lifecycle.postStart` / `preStop` exec. `user`, `privileged` and `environment` on hooks are ignored |
| `pull_policy` | Supported | `always` → `Always`, `never` → `Never`, `missing` / `if_not_present` → `IfNotPresent`. `build` → ignored |
| `platform` | Supported | `nodeSelector` on `kubernetes.io/os` and `kubernetes.io/arch`. Also the build platform when `build` has no `platforms` |
| `restart` | Ignored | Deployments always restart containers |
| `depends_on` | Ignored | No startup ordering. Apps must retry |
| `links`, `external_links` | Ignored | Use service names as DNS |
| `networks`, `network_mode`, `mac_address`, `dns`, `dns_opt`, `dns_search`, `domainname`, `hostname`, `extra_hosts` | Ignored | |
| `container_name` | Ignored | Pod names are generated |
| `env_file`, `label_file` | Ignored | No filesystem. Use `environment` |
| `extends` | Ignored | |
| `profiles` | Ignored | Every service is deployed |
| `privileged`, `cap_add`, `cap_drop`, `security_opt`, `devices`, `device_cgroup_rules`, `userns_mode`, `ipc`, `pid`, `uts`, `cgroup`, `cgroup_parent`, `isolation`, `runtime`, `use_api_socket` | Ignored | Unsafe or meaningless on a shared cluster |
| `sysctls`, `ulimits`, `oom_kill_disable`, `oom_score_adj`, `pids_limit`, `storage_opt`, `mem_swappiness`, `memswap_limit`, `blkio_config` | Ignored | |
| `cpu_count`, `cpu_percent`, `cpu_shares`, `cpu_period`, `cpu_quota`, `cpu_rt_runtime`, `cpu_rt_period`, `cpuset` | Ignored | Use `cpus` / `deploy.resources` |
| `gpus` | Ignored | Candidate for a later release (`nvidia.com/gpu`) |
| `init`, `stop_signal`, `attach`, `logging`, `credential_spec`, `develop`, `provider`, `models`, `volumes_from` | Ignored | |
| `x-kube-compose` | Kubernetes-only | See [Service extensions](#service-extensions) |

## Build

| Field | Status | Shape / mapping |
|---|---|---|
| short form `build: ./dir` | Rejected | Long form only |
| `context` | Restricted | Git URL in Compose's own syntax, pinned to a full commit: `https://host/repo.git#<40-char-sha>[:subdir]`. Local paths, branches and tags are rejected |
| `dockerfile` | Supported | Relative to the context |
| `target` | Supported | |
| `args` | Restricted | Map only |
| `labels` | Restricted | Map only → image labels |
| `secrets` | Supported | Short and long form (long-form `target` = the id the Dockerfile uses). Values from Secret `<app>`, falling back to the platform build Secret. Usable with `RUN --mount=type=secret,id=<id>` |
| `platforms` | Supported | |
| `no_cache`, `pull` | Supported | |
| `dockerfile_inline`, `additional_contexts`, `ssh`, `cache_from`, `cache_to`, `tags`, `network`, `extra_hosts`, `shm_size`, `ulimits`, `isolation`, `privileged`, `entitlements`, `provenance`, `sbom` | Ignored | The controller manages caching and tags. `provenance` / `sbom` are an open question |

Git credentials for private repositories use BuildKit's convention: a key
`GIT_AUTH_TOKEN` (or `GIT_AUTH_TOKEN.<host>`) in Secret `<app>`, falling back to
the platform build Secret. It doesn't need to be listed in `build.secrets`.

## Healthcheck

| Field | Status | Mapping |
|---|---|---|
| `test` | Restricted | List only. `["CMD", args...]` → exec probe. `["CMD-SHELL", "cmd"]` → `["/bin/sh", "-c", "cmd"]`. `["NONE"]` → no probe. The bare-string form is rejected |
| `interval` | Supported | `periodSeconds` |
| `timeout` | Supported | `timeoutSeconds` |
| `retries` | Supported | `failureThreshold` |
| `start_period` | Changed | A `startupProbe` running the same command, with `failureThreshold = ceil(start_period / start_interval)` |
| `start_interval` | Supported | The startup probe's `periodSeconds` (default 5s, as in Compose) |
| `disable` | Supported | No probes |

**Changed meaning:** the healthcheck becomes a **readiness** probe only. An
unhealthy container is taken out of Service traffic, not restarted. That's
closest to Compose, where Docker doesn't restart unhealthy containers either.

## Deploy

| Field | Status | Mapping |
|---|---|---|
| `replicas` | Supported | `replicas` |
| `resources.limits.cpus` | Restricted | **Must be a quoted string** (`cpus: "0.5"`). Kubernetes schemas can't accept "a number or a string". Accepts Compose (`"0.5"`) and Kubernetes (`"500m"`) forms |
| `resources.limits.memory` | Changed | See [Units](#units) |
| `resources.limits.pids` | Ignored | |
| `resources.reservations.cpus` / `.memory` | Supported | → `requests` |
| `resources.reservations.devices` | Ignored | |
| `labels` | Restricted | Map only → Deployment labels |
| `mode`, `endpoint_mode`, `placement`, `restart_policy`, `update_config`, `rollback_config` | Ignored | Use `x-kube-compose` for node placement |

## Units

Both Compose and Kubernetes forms are accepted. **Where they clash, Compose wins.**

| Kind | Compose form | Kubernetes form | Rule |
|---|---|---|---|
| Memory | `b`, `k`/`kb`, `m`/`mb`, `g`/`gb`, any case, powers of 1024 | `Ki`, `Mi`, `Gi`, `Ti`, `Pi`, `Ei`; decimal `T`, `P`, `E`; plain bytes | A Compose suffix is always read the Compose way: `512m` and `512M` both mean 512 MiB (in Kubernetes `512m` would be 0.512 bytes and `512M` 512 MB). Use `Mi` / `Gi` to write Kubernetes quantities |
| CPU | `"0.5"` | `"500m"` | Both are valid Kubernetes quantities; passed through as-is |
| Durations | `"1m30s"`, `"10s"`, `"500ms"` | integer seconds | A string is parsed as a Compose duration and rounded **up** to whole seconds (minimum 1). An integer is seconds |

## Top-level volumes

| Field | Status | Mapping |
|---|---|---|
| (empty definition, `volumes: {data: {}}`) | Supported | New PVC `<app>-<name>` with the default size and storage class |
| `external: true` + `name` | Supported | Uses the existing PVC `name` |
| `name` (without `external`) | Supported | PVC name override |
| `labels` | Restricted | Map only → PVC labels |
| `driver`, `driver_opts` | Ignored | Use `x-kube-compose.storage_class` |
| `x-kube-compose` | Kubernetes-only | `size` (default `1Gi`), `storage_class`, `access_modes` (default `[ReadWriteOnce]`) |

A Deployment that mounts a `ReadWriteOnce` volume uses the `Recreate` strategy.

## Top-level configs

All configs of an app are keys of **one ConfigMap named `<app>`** (the
`ComposeApp` name).

| Field | Status | Mapping |
|---|---|---|
| `content` | Supported | kube-compose writes key `<name>` into ConfigMap `<app>` |
| `file`, `environment`, `external`, `name` | Ignored | Key `<name>` is expected in ConfigMap `<app>`, written by another tool (kube-compose keeps keys others add) |
| `template_driver` | Ignored | |

## Top-level secrets

All secrets of an app are keys of **one Secret named `<app>`**, supplied by the
platform or team (External Secrets, Sealed Secrets, SOPS, …). kube-compose never
writes it, never reads it in the RGD and doesn't check it exists.

| Field | Status | Mapping |
|---|---|---|
| (the entry itself) | Supported | Declares key `<name>` in Secret `<app>` |
| `file`, `environment`, `external`, `name` | Ignored | Values never belong in git; they always come from Secret `<app>` |

Secrets are files only, as in Compose. There is no way to expose a secret as an
environment variable; use the image's `*_FILE` variables, e.g.
`POSTGRES_PASSWORD_FILE: /run/secrets/db_password`, or read the file in the
entrypoint. Rotated values reach `/run/secrets` within about a minute; restarting
pods on change is left to the platform (e.g. Stakater Reloader).

## Service extensions

`x-kube-compose` on a service:

| Field | Type | Effect |
|---|---|---|
| `routes` | list of `{port, hostnames, path}` | One HTTPRoute per entry. `port` refers to a Service port from `ports` / `expose` |
| `node_selector` | map | Pod `nodeSelector`, merged with what `platform` sets |
| `tolerations` | list | Pod `tolerations` |
| `service_account` | string | Pod `serviceAccountName` |

There is deliberately no escape hatch for raw Kubernetes fields. New needs are
added here as named fields.
