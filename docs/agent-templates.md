# Agent environments and templates

Select `AgentDefinition.spec.template` and fill `spec.container` for a built-in
environment.
The Operator embeds three Pod blueprints, then creates a complete SandboxTemplate
revision during publication.
Instances select a revision, then create a resolved snapshot and pool during allocation.
See [revision selection and lifecycle](usage.md#lifecycle).
Built-in environments do not require a source template.

For other Pod settings, create a SandboxTemplate and use `spec.templateRef`.
`template` and `templateRef` are mutually exclusive.

| Setting | [generic](../internal/templates/generic.yaml) | [assistant](../internal/templates/assistant.yaml) | [coding](../internal/templates/coding.yaml) |
| --- | --- | --- | --- |
| `spec.template` | generic | assistant | coding |
| Agent purpose | Simple custom HTTP Agent | Resident personal assistant, e.g. Hermes/OpenClaw | Repository/terminal Agent, e.g. Pi/Codex |
| CPU request / limit | 250m / 1 | 500m / 2 | 500m / 2 |
| Memory request / limit | 512Mi / 1Gi | 1Gi / 2Gi | 1Gi / 4Gi |
| Environment | LOG_LEVEL=info | HOME=/workspace, TMPDIR=/tmp, LOG_LEVEL=info | HOME=/workspace, TMPDIR=/tmp, LOG_LEVEL=info |
| Working directory | Image default | /workspace | /workspace |
| Workspace | None by default; optional private PVC | Ephemeral /workspace, or private PVC via AgentInstance.spec.workspace | Ephemeral /workspace, or private PVC via AgentInstance.spec.workspace |
| Temporary storage | emptyDir /tmp | emptyDir /tmp | emptyDir /tmp |
| Browser preparation | None | 512Mi memory-backed /dev/shm | 512Mi memory-backed /dev/shm |
| Container runtime | Node default; optional native runtimeClassName | Node default; optional native runtimeClassName | Node default; optional native runtimeClassName |
| Initial spare replicas | 0; prewarming is opt-in | 0; prewarming is opt-in | 0; prewarming is opt-in |

`container.resources` replaces the whole requests/limits block.

All built-ins use Linux nodes, restart Always, a 30-second termination grace period, no
API token automount, no privilege escalation and RuntimeDefault seccomp.
Process identity and capabilities are resolved from `AgentDefinition.spec.security`.
The default Restricted profile requires non-root execution and drops all Linux capabilities.
AnyUID uses the image or explicit UID and the container runtime's default capabilities.
See [process identity](usage.md#agent-process-identity) for its namespace and ServiceAccount requirements.

The image entrypoint starts the application; `container.command` and `container.args`
can override it.
Set ports and probes for your image.
The [Definition example](../examples/03-definition.yaml) uses 8080 and `/healthz`.
Built-in environments leave ports and probes to the application.
A messaging-only agent can omit interaction and probes.

Include agent applications, browsers and adapters in the image.

## Definition container settings

`container.image` is required.
`imagePullPolicy`, `command`, `args`, `env`, `envFrom`, `resources`, `runtimeClassName`,
`imagePullSecrets`, `ports` and probe fields use native Kubernetes types.

`env` overrides built-in variables by name; `envFrom` uses Kubernetes precedence.
Model/workspace fields apply afterwards and override their reserved variables.
See [03-definition.yaml](../examples/03-definition.yaml).

Secrets and registry credentials must be in the agent namespace.

## Persistent state and credentials

Set `workspace.volumeClaimTemplate` to a native PVC spec; on the instance or as a
definition default; see the [workspace example](usage.md#model-and-workspace).
Choose capacity, access modes and optionally a StorageClass.

With a volume claim template, Core creates a private PVC for each Sandbox.
The PVC belongs to that Sandbox.

Suspend/resume, restart and revision upgrades retain the Sandbox and its private PVCs.
Instance deletion removes the Sandbox and its private PVCs.
Definition storage defaults only apply when provisioning new instances.

For files that must survive Instance deletion, use
`AgentInstance.spec.workspace.existingClaimRef` to mount a namespace-local, externally
managed PVC.
Its UID stays bound across restart.

Existing-PVC allocations enforce zero spares; see
[workspace lifetime](usage.md#lifecycle).

`workspace` replaces assistant/coding's ephemeral `/workspace` with the PVC mount.
A different mountPath also changes the built-in working directory and HOME, unless
`container.env` overrides HOME.
The application must respect HOME or configure its state paths itself.

Without a PVC, workspace data is lost on Pod replacement.
The mount and PVC template are resolved before allocation; source templates remain
unchanged.

For built-in environments with a writable workspace PVC and an explicit
`security.runAsUser`, the Operator uses that UID as `fsGroup` with
`fsGroupChangePolicy: OnRootMismatch`.
Kubernetes or the CSI driver grants that group access to the volume.

When the UID is omitted, admission and storage configuration determine permissions.
The storage driver must support `fsGroup` volume permissions.

Read-only workspaces and custom SandboxTemplate security settings are unchanged.
Use a custom template to set a separate volume group.

`modelProvider` supplies `OPENAI_BASE_URL`, `AGENTRALLY_MODEL_NAME` and Secret-backed
`OPENAI_API_KEY`; the image must consume or map them.
See the [complete definition](../examples/03-definition.yaml).

Other credentials use `container.env[].valueFrom.secretKeyRef` or `container.envFrom`,
or native container fields in a custom template.

## Container runtime

Set `spec.container.runtimeClassName` to an existing RuntimeClass name.
AgentRally passes it through; it does not map Kata/gVisor aliases.
Omit it for the node default.

An administrator installs the runtime and RuntimeClass.
In a custom template, use `spec.podTemplate.spec.runtimeClassName`.
See
[Kubernetes RuntimeClass](https://kubernetes.io/docs/concepts/containers/runtime-class/).

```yaml
spec:
  agentGroupRef:
    name: demo
  template: coding
  container:
    image: registry.example.com/my-coding-agent:v1
    runtimeClassName: your-runtime-class
```

Before allocation, AgentRally checks the RuntimeClass reference and direct selector
conflicts.
Kubernetes evaluates nodes, affinity, tolerations and capacity.
The setting flows into the snapshot, pool and Pod.

For a runtime change published by the Definition, select the new `spec.revision`
on the instance.
An ordinary restart preserves its accepted Definition revision.

## Browser environment

[assistant](../internal/templates/assistant.yaml) and
[coding](../internal/templates/coding.yaml) mount 512Mi of memory-backed `/dev/shm`.
Include the browser and its libraries in the image and configure the agent's browser
tools.
The mount does not install or expose a browser.
Its memory usage counts toward container memory.

Use a custom template for a different volume layout.
Built-ins cover resident agents.

## Custom SandboxTemplate

Use [sandbox-template.yaml](../examples/sandbox-template.yaml) for native Pod settings.
Set `spec.networkPolicyManagement: Unmanaged` so the Group owns network policy.

Native `volumeClaimTemplates` provision private storage for each Sandbox.
Leave `spec.volumeName` unset so Kubernetes can bind distinct volumes.
A direct PVC reference shares that volume across matching Pods, subject to its access modes.

See [pool allocation](usage.md#pool-allocation) for prewarming and external pools.
