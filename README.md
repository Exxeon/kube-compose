# kube-compose

Docker Compose for Kubernetes. A `ComposeApp` custom resource takes a Compose
file's services, volumes, configs and secrets, and runs them on Kubernetes:

- [kro](https://kro.run) turns each `ComposeApp` into Deployments, Services,
  PVCs, ConfigMaps and HTTPRoutes.
- A build controller builds images from git with a shared BuildKit daemon and
  pushes them to your registry.
- It ships as one Helm chart, and the kro ResourceGraphDefinition behind
  `ComposeApp` is configurable in the chart's values.

**Status:** early development. The Helm chart (kro, the `ComposeApp` RGD,
buildkitd and its admission policies) works for services with prebuilt images.
The build controller isn't written yet.

## Try it on kind

```shell
kind create cluster
kubectl apply --server-side -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.4.0/standard-install.yaml

helm dependency build charts/kube-compose
helm install kc charts/kube-compose -n kube-compose-system --create-namespace \
  --set controller.enabled=false --set buildkit.persistence.enabled=false
kubectl label namespace kube-compose-system --overwrite \
  pod-security.kubernetes.io/enforce=baseline \
  pod-security.kubernetes.io/warn=restricted pod-security.kubernetes.io/audit=restricted
kubectl wait rgd/composeapp --for=condition=Ready --timeout=3m

kubectl create namespace team-a
kubectl -n team-a create secret generic shop --from-literal=db_password=s3cret
kubectl -n team-a apply -f examples/composeapp-prebuilt.yaml
kubectl -n team-a get composeapp,deploy,svc
```

`hack/e2e.sh` runs the same steps on a fresh kind cluster and checks the result.

## Development

| Task | Command |
|---|---|
| Unit tests | `helm unittest charts/kube-compose` ([helm-unittest](https://github.com/helm-unittest/helm-unittest)) |
| Regenerate `values.schema.json` after changing values or the kro version | `hack/gen-values-schema.py` |
| End-to-end test on kind | `hack/e2e.sh` (`KEEP=1` keeps the cluster) |

## License

[Apache-2.0](LICENSE)
