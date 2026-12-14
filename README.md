# AgentRally Operator

English | [简体中文](README.zh-CN.md)

**AgentRally deploys and manages containerized AI agents on Kubernetes.**

Run your agent images through `kubectl` or GitOps.
Applications own their model calls, tools, conversation state and APIs.

- Reuse configuration across multiple AgentInstances.
- Suspend, resume, restart and upgrade agents; prewarm spare capacity.
- Mount private or existing PVCs for workspace storage.
- Apply namespace policies and quotas, and select Kata Containers or gVisor through RuntimeClass.

## Resources

```mermaid
flowchart LR
    G["AgentGroup<br/>Namespace + policies"] --> D["AgentDefinition<br/>Image + configuration"]
    D --> I["AgentInstance<br/>One agent's lifecycle"]
    I --> P["Agent Pod<br/>Optional workspace PVC"]
```

AgentGroup creates the namespace for its AgentDefinitions and AgentInstances.
One AgentDefinition can serve multiple independent AgentInstances.

## Quick start

For published releases, use the README from the matching Git tag.
The current source uses a newer dependency; see [compatibility](docs/installation.md#compatibility).

### Dependency: agent-sandbox

Install [agent-sandbox](docs/installation.md#install-upstream-agent-sandbox) if it is not already present.

```sh
kubectl apply --server-side -f https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.11/sandbox-with-extensions.yaml && kubectl -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=180s
```

### 1. Install the Operator

Replace `<version>` with the [latest release](https://github.com/chizhang21/agentrally-operator/releases/latest) version, without the leading `v`.

```sh
helm install agentrally-operator oci://ghcr.io/chizhang21/helm/agentrally-operator \
  --version '<version>' \
  -n agentrally-system --create-namespace --wait --timeout 5m
```

The chart in this checkout needs no PVC. Connector and metrics are off by default.
Add either feature later using the [optional Helm settings](docs/installation.md#optional-features).

### 2. Start an Agent

Choose an application from [agentrally-examples](https://github.com/chizhang21/agentrally-examples/tree/main/operator):

| Example | Use it to |
| --- | --- |
| [HTTP API Agent](https://github.com/chizhang21/agentrally-examples/tree/main/operator/http-api-agent) | Verify deployment, HTTP calls and suspend/resume with a minimal Agent that requires no model credentials. |
| [OpenClaw](https://github.com/chizhang21/agentrally-examples/tree/main/operator/openclaw) | Run a resident assistant with a persistent workspace. |

Start with HTTP API Agent to verify your installation.
Follow the selected guide for deployment order, configuration, verification and cleanup.

### 3. Uninstall the Operator

After cleaning up the application resources:

```sh
helm uninstall agentrally-operator -n agentrally-system
```

Helm retains the CRDs.

## Run your own agent

Adapt the [AgentGroup](examples/02-group.yaml), [AgentDefinition](examples/03-definition.yaml)
and [AgentInstance](examples/04-instance-basic.yaml) examples:

1. Create or reuse a ready AgentGroup.
   Use its namespace for application resources.
2. Set the AgentDefinition's image, command, environment, resources, ports and probes.
   The Restricted examples require an image that supports non-root execution.
3. Create and reference any Secrets, ConfigMaps and image pull credentials.
4. Apply the AgentDefinition, then create an AgentInstance with a new name
   and `spec.definitionRef.name` pointing to it.

For existing AgentInstances, follow the [upgrade steps](docs/usage.md#lifecycle).

| Need | Configure |
| --- | --- |
| Workspace storage | `AgentInstance.spec.workspace`: `volumeClaimTemplate` or `existingClaimRef`. |
| HTTP access | `AgentInstance.spec.interaction` with a Gateway. Authentication belongs to the agent or ingress. |
| Prewarming | AgentDefinition and AgentGroup [pool settings](docs/usage.md#pool-allocation). |
| Custom Pod layout | Optional `SandboxTemplate`: [sandbox-template.yaml](examples/sandbox-template.yaml). |

Adapt storage and Gateway settings in the [full AgentInstance example](examples/04-instance-full.yaml).
Complete applications:
[agentrally-examples/operator](https://github.com/chizhang21/agentrally-examples/tree/main/operator).

## Runtime isolation

Kata Containers provides a guest-kernel VM per Pod sandbox.
Its VM or microVM configuration depends on the installed VMM.
gVisor provides a userspace application kernel.

Select an installed RuntimeClass in AgentDefinition:

```yaml
spec:
  container:
    runtimeClassName: kata # Replace with your cluster's actual RuntimeClass name.
```

Omitting the field uses the node's default runtime.
List classes with `kubectl get runtimeclasses`.
See [runtime configuration](docs/agent-templates.md#container-runtime) for template and update details.

## Lifecycle behavior

| Operation | Execution | Workspace data |
| --- | --- | --- |
| Suspend and resume | Recreate the Pod within the same Sandbox. | Private and existing PVCs remain. Memory and ephemeral files are lost. |
| Restart or upgrade | Recreate the Pod within the same Sandbox. | Private and existing PVCs remain. Memory and ephemeral files are lost. |
| Delete an AgentInstance | Remove its execution resources. | Private PVCs are removed. An existing PVC remains. |

Use `workspace.existingClaimRef` when data must survive AgentInstance deletion.

AgentGroup deletion reports `GroupInUse` until its AgentDefinitions, AgentInstances,
execution resources and PVCs are removed.

AgentDefinition edits leave existing AgentInstances on their accepted revision.
Restarts keep that revision; select a new `spec.revision` to upgrade an instance.
See [Lifecycle](docs/usage.md#lifecycle) for suspend, resume and deletion commands.

See [measured start, suspend and resume times](docs/usage.md#observed-timings).

## If an AgentInstance does not become ready

```sh
kubectl -n agentrally-http-api-agent describe agentinstance http-api-agent
```

Check Conditions and Events against the [diagnostics guide](docs/usage.md#readiness-reasons).

## Documentation

| Topic | Guide |
| --- | --- |
| Installation and Helm values | [Installation](docs/installation.md) · [Values examples](examples/values) |
| Agent configuration and operations | [Usage](docs/usage.md) |
| Resource examples | [Examples](examples) |
| Agent templates | [Agent templates](docs/agent-templates.md) |
| Optional kubecan discovery and runtime/storage checks | [Cluster capabilities](docs/cluster-capabilities.md) |
| Architecture | [Architecture](docs/architecture.md) |
| Development | [Development](docs/development.md) |
| Orchestrator integration | [Enrollment](examples/values/connector.yaml) · [Existing credentials](examples/values/orchestrator.yaml) · [Connector protocol](docs/outbound-connector.md) |

## Project status

The API is **alpha**.

Network isolation requires a configured NetworkPolicy and an enforcing CNI.

## License

Licensed under [Apache-2.0](LICENSE).
Third-party attribution is in [NOTICE](NOTICE).
