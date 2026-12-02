#!/usr/bin/env bash
# End-to-end test of the chart on a kind cluster (design milestone M1, spikes M0):
#   - installs the chart (kro subchart, RGD, buildkitd, admission policies),
#   - waits for kro to accept the ComposeApp RGD,
#   - deploys examples/composeapp-prebuilt.yaml and checks what the pods see,
#   - checks the admission policies and a rootless build in buildkitd.
#
# The build controller isn't released yet, so it's disabled and the script
# creates the buildkitd TLS Secret the controller would normally manage.
#
# Usage: hack/e2e.sh            # uses (or creates) kind cluster $CLUSTER
#        KEEP=1 hack/e2e.sh     # don't delete a cluster this script created
set -euo pipefail

CLUSTER=${CLUSTER:-kube-compose-e2e}
NS=kube-compose-system
APP_NS=team-a
GATEWAY_API_VERSION=${GATEWAY_API_VERSION:-v1.4.0}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
CHART=$ROOT/charts/kube-compose
WORK=$(mktemp -d)
created=

log() { printf '\n=== %s\n' "$*"; }
fail() { printf '\nFAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
  rm -rf "$WORK"
  if [[ -n $created && -z ${KEEP:-} ]]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

dump() {
  echo "--- diagnostics"
  kubectl get rgd -o wide || true
  kubectl -n "$APP_NS" get composeapp -o yaml | grep -A30 '^  status:' || true
  kubectl get pods -A | grep -v kube-system || true
  kubectl -n "$NS" logs deploy/kc-kro --tail=40 || true
}
trap 'dump' ERR

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  log "Creating kind cluster $CLUSTER"
  kind create cluster --name "$CLUSTER" --wait 120s
  created=1
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

log "Installing Gateway API $GATEWAY_API_VERSION CRDs"
kubectl apply --server-side -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GATEWAY_API_VERSION/standard-install.yaml" >/dev/null

log "Installing the chart"
helm dependency build "$CHART" >/dev/null
helm upgrade --install kc "$CHART" -n "$NS" --create-namespace \
  --set controller.enabled=false \
  --set buildkit.persistence.enabled=false \
  --wait=hookOnly >/dev/null
kubectl label namespace "$NS" --overwrite \
  pod-security.kubernetes.io/enforce=baseline \
  pod-security.kubernetes.io/warn=restricted \
  pod-security.kubernetes.io/audit=restricted >/dev/null

log "Waiting for kro to accept the ComposeApp RGD"
kubectl -n "$NS" rollout status deploy/kc-kro --timeout=180s
kubectl wait rgd/composeapp --for=condition=Ready --timeout=180s
kubectl wait crd/composeapps.compose.kube-compose.dev --for=condition=Established --timeout=60s

log "Deploying examples/composeapp-prebuilt.yaml"
kubectl create namespace "$APP_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$APP_NS" create secret generic shop --from-literal=db_password=s3cret \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$APP_NS" apply -f "$ROOT/examples/composeapp-prebuilt.yaml"
kubectl -n "$APP_NS" wait composeapp/shop --for=condition=Ready --timeout=180s
for d in shop-web shop-db; do
  kubectl -n "$APP_NS" wait "deploy/$d" --for=create --timeout=60s
  kubectl -n "$APP_NS" rollout status "deploy/$d" --timeout=180s
done

log "Checking what the containers see"
[[ $(kubectl -n "$APP_NS" exec deploy/shop-web -- cat /run/secrets/db_password) == s3cret ]] \
  || fail "web: /run/secrets/db_password"
[[ $(kubectl -n "$APP_NS" exec deploy/shop-db -- cat /run/secrets/redis.pass) == s3cret ]] \
  || fail "db: /run/secrets/redis.pass (long-form target)"
kubectl -n "$APP_NS" exec deploy/shop-web -- test -f /run/secrets/kubernetes.io/serviceaccount/token \
  || fail "web: ServiceAccount token missing from the projected /run/secrets"
kubectl -n "$APP_NS" exec deploy/shop-web -- grep -q 'server_tokens off' /etc/nginx/conf.d/extra.conf \
  || fail "web: config not mounted at its target"
[[ $(kubectl -n "$APP_NS" get svc web -o jsonpath='{.spec.ports[0].port}:{.spec.ports[0].targetPort}') == 80:8080 ]] \
  || fail "web: Service port 80 -> 8080"
[[ $(kubectl -n "$APP_NS" get deploy shop-db -o jsonpath='{.spec.strategy.type}') == Recreate ]] \
  || fail "db: RWO volume should use the Recreate strategy"
[[ $(kubectl -n "$APP_NS" get deploy shop-web -o jsonpath='{.spec.template.spec.containers[0].resources.limits.memory}') == 134217728 ]] \
  || fail "web: Compose memory 128M should be 128 MiB"
kubectl -n "$APP_NS" get httproute shop-web-0 >/dev/null || fail "web: HTTPRoute missing"

log "Checking the rendered Deployments are stable (no render churn)"
g1=$(kubectl -n "$APP_NS" get deploy shop-web -o jsonpath='{.metadata.generation}')
sleep 20
g2=$(kubectl -n "$APP_NS" get deploy shop-web -o jsonpath='{.metadata.generation}')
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

log "Building with rootless buildkitd under Pod Security baseline"
# Stand-in for the certificates the build controller will manage.
(
  cd "$WORK"
  openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.crt -days 1 -subj /CN=e2e-ca 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -keyout tls.key -out tls.csr -subj /CN=buildkitd 2>/dev/null
  printf 'subjectAltName=DNS:kc-kube-compose-buildkitd\n' >ext.cnf
  openssl x509 -req -in tls.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out tls.crt -days 1 -extfile ext.cnf 2>/dev/null
)
kubectl -n "$NS" create secret generic kc-kube-compose-buildkitd-tls \
  --from-file="$WORK/ca.crt" --from-file="$WORK/tls.crt" --from-file="$WORK/tls.key" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$NS" wait pod/kc-kube-compose-buildkitd-0 --for=condition=Ready --timeout=240s
kubectl -n "$NS" exec kc-kube-compose-buildkitd-0 -- sh -ec '
  mkdir -p /tmp/ctx && cd /tmp/ctx
  printf "FROM alpine:3.22\nRUN --mount=type=secret,id=tok test \"\$(cat /run/secrets/tok)\" = t0ken && apk add --no-cache curl >/dev/null\n" >Dockerfile
  echo t0ken >/tmp/tok
  buildctl build --frontend dockerfile.v0 --local context=. --local dockerfile=. \
    --secret id=tok,src=/tmp/tok --output type=oci,dest=/tmp/out.tar --progress plain >/tmp/build.log 2>&1 \
    || { tail -20 /tmp/build.log; exit 1; }
  test -s /tmp/out.tar'
echo "rootless build with a RUN step and a build secret succeeded"

trap - ERR
log "PASS"
