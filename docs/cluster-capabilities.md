# Cluster capabilities

AgentRally embeds [kubecan preflight](https://github.com/chizhang21/kubecan/tree/v0.0.1-rc.2/pkg/preflight) for live checks of a proposed PodSpec.
It reads the selected RuntimeClass and directly referenced PVCs by name.
A confirmed conflict can block allocation or an update.
An inconclusive read is not a confirmed conflict.
A clean result does not guarantee scheduling, sandbox startup or storage access.
Neither kubecan CRDs nor a running kubecan controller are required for AgentRally to operate.

AgentRally still enforces Group execution policy and pins workspace PVC identity.

## NetworkPolicy evidence

For Groups using network policy, AgentRally publishes `NetworkPolicySupported` and `status.networkPolicyObservedAt` on the Group.
The [provider catalog](../internal/capabilities/catalog/network.yaml) identifies expected components.
Recognition checks effective configuration and current-generation DaemonSet readiness.
An unrecognized provider remains `Unknown`.
Negative evidence about one provider does not rule out another policy engine.

Recognition trusts `kube-system`, `calico-system` and `kube-flannel`.
An administrator can label a custom installation namespace `arally.io/network-discovery=trusted`.
Protect that label and provider configuration from tenant modification.

Group readiness describes namespace and policy preparation.
Provider configuration does not verify packet filtering; see [native outbound policy](usage.md#restrict-outbound-traffic).

## Optional inventory and probes

Install the [kubecan release](https://github.com/chizhang21/kubecan/releases/tag/v0.0.1-rc.2) separately when inventory or execution evidence is needed:

```sh
helm upgrade --install kubecan oci://ghcr.io/chizhang21/charts/kubecan \
  --version 0.0.1-rc.2 -n kubecan-system --create-namespace
kubectl get capabilitydiscoveries.kubecan.io cluster -o yaml
```

`CapabilityDiscovery/cluster` is a summary.
Read its referenced pages for full inventory; see [kubecan's discovery reader](https://github.com/chizhang21/kubecan/blob/v0.0.1-rc.2/README.md#reading-a-discovery-result).

Edit [the example checks](../examples/01-cluster-check.yaml) to select installed classes before submitting them:

```sh
kubectl apply -f examples/01-cluster-check.yaml
kubectl -n kubecan-system get capabilitychecks.kubecan.io -o yaml
```

A storage check creates a disposable PVC.
Grant submission rights only to trusted users in a namespace intended for probes.
AgentRally never uses historical probe results as workload admission decisions.

## Migrating from the AgentRally discovery API

Finish any active `ClusterCheck` objects and export any results or custom mappings you need before upgrading the Operator.
The new Operator does not reconcile `arally.io` ClusterChecks or ClusterCapabilities, including objects retained by Helm.
Do not expect their history or classification overrides to migrate automatically.
Delete retired CRDs only after verifying no clients need them; deleting a CRD deletes its stored objects.

Update Connector consumers to request `capabilitydiscoveries` instead of `clustercapabilities` and parse the native `kubecan.io/v1alpha1` response.
There is no synthetic legacy report.
Without kubecan the discovery read is unavailable.
Group management remains independent.
