# kube-compose

Docker Compose for Kubernetes. A `ComposeApp` custom resource takes a Compose
file's services, volumes, configs and secrets, and runs them on Kubernetes:

- [kro](https://kro.run) turns each `ComposeApp` into Deployments, Services,
  PVCs, ConfigMaps and HTTPRoutes.
- A build controller builds images from git with a shared BuildKit daemon and
  pushes them to your registry.
- It ships as one Helm chart, and the kro ResourceGraphDefinition behind
  `ComposeApp` is configurable in the chart's values.

**Status:** design phase. Nothing is implemented yet.

## License

[Apache-2.0](LICENSE)
