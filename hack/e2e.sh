#!/usr/bin/env bash
# End-to-end test on a kind cluster:
#   - a local registry next to the cluster (kind-registry:5000),
#   - the build controller image built from this checkout and loaded into kind,
#   - the chart (kro, the ComposeApp RGD, buildkitd, the controller, policies),
#   - a ComposeApp with prebuilt images: what the containers see,
#   - the admission policies,
#   - a ComposeApp built from this repository at a pushed commit: git context,
#     build argument, build secret, push, deploy by digest.
#
# Usage:
#   hack/e2e.sh                       # creates kind cluster $CLUSTER if needed
#   KEEP=1 hack/e2e.sh                # don't delete a cluster this script created
#   E2E_GIT_COMMIT=<sha> hack/e2e.sh  # commit of github.com/Exxeon/kube-compose to
#                                     # build examples/hello from (default: HEAD,
#                                     # which must be pushed)
set -euo pipefail

CLUSTER=${CLUSTER:-kube-compose-e2e}
NS=kube-compose-system
GATEWAY_API_VERSION=${GATEWAY_API_VERSION:-v1.4.0}
REGISTRY=kind-registry
REGISTRY_HOST=$REGISTRY:5000
IMAGE=ghcr.io/exxeon/kube-compose-build-controller:e2e
ROOT=$(cd "$(dirname "$0")/.." && pwd)
CHART=$ROOT/charts/kube-compose
COMMIT=${E2E_GIT_COMMIT:-$(git -C "$ROOT" rev-parse HEAD)}
WORK=$(mktemp -d)
created=

log() { printf '\n=== %s\n' "$*"; }
fail() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
  rm -rf "$WORK"
  if [[ -n $created && -z ${KEEP:-} ]]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
    docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

dump() {
  echo "--- diagnostics"
  kubectl get rgd -o wide || true
  kubectl get composeapp,build -A -o wide || true
  kubectl get build -A -o yaml | grep -A40 '^  status:' || true
  kubectl get pods -A | grep -v kube-system || true
  kubectl -n "$NS" logs deploy/kc-kube-compose-controller --tail=80 || true
  kubectl -n "$NS" logs statefulset/kc-kube-compose-buildkitd --tail=40 || true
  kubectl -n "$NS" logs deploy/kc-kro --tail=40 || true
}
trap 'dump' ERR

log "Checking commit $COMMIT is on GitHub"
auth=()
if [[ -n "${GITHUB_TOKEN:-}" ]]; then auth=(-H "Authorization: Bearer $GITHUB_TOKEN"); fi
status=$(curl -sS -o /dev/null -w '%{http_code}' ${auth[@]+"${auth[@]}"} \
  "https://api.github.com/repos/Exxeon/kube-compose/commits/$COMMIT") || status=000
case "$status" in
  200) ;;
  404 | 422) fail "commit $COMMIT isn't pushed to github.com/Exxeon/kube-compose (set E2E_GIT_COMMIT)" ;;
  # Rate limits and network errors don't prove the commit is missing; the build
  # step fails later with a clear error if it is.
  *) log "WARNING: couldn't check the commit on GitHub (HTTP $status), continuing" ;;
esac

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  log "Creating kind cluster $CLUSTER"
  cat >"$WORK/kind.yaml" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
containerdConfigPatches:
  - |-
    [plugins."io.containerd.cri.v1.images".registry]
      config_path = "/etc/containerd/certs.d"
EOF
  kind create cluster --name "$CLUSTER" --config "$WORK/kind.yaml" --wait 120s
  created=1
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

log "Starting registry $REGISTRY_HOST"
if [[ $(docker inspect -f '{{.State.Running}}' "$REGISTRY" 2>/dev/null) != true ]]; then
  docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  docker run -d --restart=always --name "$REGISTRY" --network kind registry:3 >/dev/null
fi
# Nodes pull from the registry over plain HTTP.
for node in $(kind get nodes --name "$CLUSTER"); do
  docker exec "$node" mkdir -p "/etc/containerd/certs.d/$REGISTRY_HOST"
  printf '[host."http://%s"]\n' "$REGISTRY_HOST" | docker exec -i "$node" tee "/etc/containerd/certs.d/$REGISTRY_HOST/hosts.toml" >/dev/null
done

log "Building and loading the controller image"
docker build -q -t "$IMAGE" "$ROOT" >/dev/null
kind load docker-image "$IMAGE" --name "$CLUSTER" >/dev/null

log "Installing Gateway API $GATEWAY_API_VERSION CRDs"
kubectl apply --server-side -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GATEWAY_API_VERSION/standard-install.yaml" >/dev/null

log "Installing the chart"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl label namespace "$NS" --overwrite \
  pod-security.kubernetes.io/enforce=baseline \
  pod-security.kubernetes.io/warn=restricted \
  pod-security.kubernetes.io/audit=restricted >/dev/null
# The registry has no authentication; the controller still requires a push Secret.
printf '{"auths":{"%s":{"auth":"%s"}}}' "$REGISTRY_HOST" "$(printf e2e:e2e | base64)" >"$WORK/config.json"
kubectl -n "$NS" create secret generic registry-push --type=kubernetes.io/dockerconfigjson \
  --from-file=.dockerconfigjson="$WORK/config.json" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
helm dependency build "$CHART" >/dev/null
helm upgrade --install kc "$CHART" -n "$NS" \
  --set controller.image.tag=e2e \
  --set controller.image.pullPolicy=Never \
  --set controller.replicas=1 \
  --set controller.logLevel=debug \
  --set registry.host="$REGISTRY_HOST" \
  --set registry.insecure=true \
  --set registry.push.secretName=registry-push \
  --set buildkit.persistence.enabled=false \
  --wait=hookOnly >/dev/null

log "Waiting for kro, the controller and buildkitd"
kubectl -n "$NS" rollout status deploy/kc-kro --timeout=180s
kubectl -n "$NS" rollout status deploy/kc-kube-compose-controller --timeout=180s
kubectl wait rgd/composeapp --for=condition=Ready --timeout=180s
kubectl wait crd/composeapps.compose.kube-compose.dev --for=condition=Established --timeout=60s
# buildkitd starts once the controller has written its TLS Secret.
kubectl -n "$NS" wait pod/kc-kube-compose-buildkitd-0 --for=condition=Ready --timeout=300s

log "Deploying examples/composeapp-prebuilt.yaml"
kubectl create namespace team-a --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n team-a create secret generic shop --from-literal=db_password=s3cret \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n team-a apply -f "$ROOT/examples/composeapp-prebuilt.yaml"
kubectl -n team-a wait composeapp/shop --for=condition=Ready --timeout=240s

log "Checking what the containers see"
[[ $(kubectl -n team-a exec deploy/shop-web -- cat /run/secrets/db_password) == s3cret ]] \
  || fail "web: /run/secrets/db_password"
[[ $(kubectl -n team-a exec deploy/shop-db -- cat /run/secrets/redis.pass) == s3cret ]] \
  || fail "db: /run/secrets/redis.pass (long-form target)"
kubectl -n team-a exec deploy/shop-web -- test -f /run/secrets/kubernetes.io/serviceaccount/token \
  || fail "web: ServiceAccount token missing from the projected /run/secrets"
kubectl -n team-a exec deploy/shop-web -- grep -q 'server_tokens off' /etc/nginx/conf.d/extra.conf \
  || fail "web: config not mounted at its target"
[[ $(kubectl -n team-a get svc web -o jsonpath='{.spec.ports[0].port}:{.spec.ports[0].targetPort}') == 80:8080 ]] \
  || fail "web: Service port 80 -> 8080"
[[ $(kubectl -n team-a get deploy shop-db -o jsonpath='{.spec.strategy.type}') == Recreate ]] \
  || fail "db: RWO volume should use the Recreate strategy"
[[ $(kubectl -n team-a get deploy shop-web -o jsonpath='{.spec.template.spec.containers[0].resources.limits.memory}') == 134217728 ]] \
  || fail "web: Compose memory 128M should be 128 MiB"
kubectl -n team-a get httproute shop-web-0 >/dev/null || fail "web: HTTPRoute missing"

log "Checking the rendered Deployments are stable (no render churn)"
g1=$(kubectl -n team-a get deploy shop-web -o jsonpath='{.metadata.generation}')
sleep 20
g2=$(kubectl -n team-a get deploy shop-web -o jsonpath='{.metadata.generation}')
[[ $g1 == "$g2" ]] || fail "shop-web generation changed $g1 -> $g2 without input changes"

log "Checking the admission policies"
deny() {
  local name=$1
  if kubectl -n "$NS" apply --dry-run=server -f - >"$WORK/out" 2>&1; then
    cat "$WORK/out"; fail "$name: expected the request to be denied"
  fi
  echo "denied as expected: $name"
}
deny "pod that is baseline but not restricted" <<'EOF'
apiVersion: v1
kind: Pod
metadata: { name: e2e-baseline }
spec:
  containers: [{ name: c, image: busybox }]
EOF
deny "pod borrowing the buildkitd service account" <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: e2e-borrow
  ownerReferences: [{ apiVersion: apps/v1, kind: StatefulSet, name: kc-kube-compose-buildkitd, uid: 00000000-0000-0000-0000-000000000000 }]
spec:
  serviceAccountName: kc-kube-compose-buildkitd
  containers: [{ name: c, image: "moby/buildkit:v0.35.1-rootless", securityContext: { runAsUser: 1000 } }]
EOF
deny "other StatefulSet using the buildkitd service account" <<'EOF'
apiVersion: apps/v1
kind: StatefulSet
metadata: { name: e2e-sneaky }
spec:
  serviceName: e2e-sneaky
  selector: { matchLabels: { a: b } }
  template:
    metadata: { labels: { a: b } }
    spec:
      serviceAccountName: kc-kube-compose-buildkitd
      containers: [{ name: c, image: "moby/buildkit:v0.35.1-rootless" }]
EOF
kubectl -n "$NS" apply --dry-run=server -f - >/dev/null <<'EOF' || fail "restricted-compliant pod was denied"
apiVersion: v1
kind: Pod
metadata: { name: e2e-good }
spec:
  securityContext: { runAsNonRoot: true, runAsUser: 1000, seccompProfile: { type: RuntimeDefault } }
  containers: [{ name: c, image: busybox, securityContext: { allowPrivilegeEscalation: false, capabilities: { drop: [ALL] } } }]
EOF
echo "allowed as expected: restricted-compliant pod"

log "Building examples/hello from github.com/Exxeon/kube-compose@$COMMIT"
kubectl create namespace team-b --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n team-b create secret generic hello --from-literal=greeting_suffix=from-kube-compose \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed "s/COMMIT/$COMMIT/" "$ROOT/examples/composeapp-build.yaml" | kubectl -n team-b apply -f -
kubectl -n team-b wait build/hello-web --for=create --timeout=120s
kubectl -n team-b wait build/hello-web --for=condition=Ready --timeout=600s
image=$(kubectl -n team-b get build hello-web -o jsonpath='{.status.imageRef}')
echo "built $image"
[[ $image == "$REGISTRY_HOST/kube-compose/team-b/hello-web@sha256:"* ]] || fail "unexpected imageRef $image"
kubectl -n team-b wait composeapp/hello --for=condition=Ready --timeout=300s
[[ $(kubectl -n team-b get deploy hello-web -o jsonpath='{.spec.template.spec.containers[0].image}') == "$image" ]] \
  || fail "hello-web doesn't run the built image by digest"
page=$(kubectl -n team-b exec deploy/hello-web -- wget -qO- http://127.0.0.1:8080/)
[[ $page == *"hi from-kube-compose"* ]] || fail "built page doesn't contain the build arg and build secret: $page"
echo "hello-web serves: $(echo "$page" | grep -o '<p>.*</p>')"

trap - ERR
log "PASS"
