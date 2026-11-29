# Upgrading

## The one thing that is not automatic: the CRD

`helm upgrade` does **not** update a chart's `crds/`. Helm installs those files
once and never touches them again. Nothing warns you, and the upgrade succeeds.

What happens next is the problem. The apiserver validates against the schema it is
serving — the old one — and **silently drops** every field that schema does not
know. Not rejects: drops. You apply a pool spec, the apiserver stores a version of
it with your new fields removed, and reports success.

So after every `helm upgrade`, apply the CRD:

```bash
kubectl apply -f https://raw.githubusercontent.com/kubeswift-io/gpucellpool/vX.Y.Z/config/crd/bases/cells.kubeswift.io_gpucellpools.yaml
```

Order does not matter much — before or after the upgrade is fine — but it must
happen. `helm upgrade --install` does not do it, `--force` does not do it, and
reinstalling the release does not do it either (the CRD already exists).

### You do not have to remember

The manager compares the schema the cluster is serving with the one it was built
against, at startup, and names the exact fields being dropped:

```
ERROR  the cluster is serving an OLDER CRD than this operator was built against;
       the apiserver will SILENTLY DROP the fields below, so features that depend
       on them will appear to be accepted and then do nothing. helm upgrade does
       not update CRDs — apply it yourself
       {"crd": "gpucellpools.cells.kubeswift.io",
        "missingFields": ["v1alpha1.spec.updatePolicy"],
        "fix": "kubectl apply -f https://.../cells.kubeswift.io_gpucellpools.yaml"}
```

Check it after any upgrade:

```bash
kubectl -n gpucellpool-system logs deploy/gpucellpool | grep -i 'CRD schema'
```

`CRD schema matches this build` means there is nothing to do. If the operator's
credential cannot read CRDs the line says `CRD schema not compared` — the check is
read-only and optional (`apiextensions.k8s.io/customresourcedefinitions: get`), and
its absence degrades the check rather than the operator.

### What v0.1.3 → next drops if you skip it

**No CRD change.** But there is **one new RBAC rule** — `nodes: get` in the
infrastructure cluster — and it is the first upgrade where the chart's
`ClusterRole` matters: `helm upgrade` applies it for you, while a deployment
that pins its own hand-written role does not. Without the rule the pool reports
`CellDrainRequested=False/HostDrainUnknown` and names the missing grant, rather
than claiming nothing is draining.

What you lose by skipping it: the pool stays silent when an infrastructure node
under a cell is drained — and that drain cannot complete on its own, so the
silence is the expensive part. See `docs/limitations.md`.

### What v0.1.2 → v0.1.3 drops if you skip it

Nothing in the schema: **v0.1.3 changes no CRD.** `helm upgrade` is the whole
upgrade, and the CRD step above is a no-op for this one. What you do get is the
free-GPU pre-flight counting only devices your pool's `SwiftGPUProfile` can use
(#52) — on a single-model cluster that is no change at all.

### What v0.1.1 → v0.1.2 drops if you skip it

One field, and skipping it costs you the diagnosis exactly when you need it:

| Field | Consequence of the old schema |
|---|---|
| `status.cells[].reason` | the machine-readable cause behind a cell's phase is discarded on write. A failed cell reports `phase: Failed` with prose and nothing to match on, and the guard that names an expired join credential (`BootstrapCredentialSuspect`) has nothing to count |

v0.1.2 also makes the operator read one **new API group**, read-only:
`gpu.kubeswift.io/swiftgpunodes`. It is what counts free GPUs for pools on
`cell.gpu.backend: Native`. `helm upgrade` updates the ClusterRole for you; a
hand-maintained RBAC needs the rule, or the read fails and free capacity falls
back to UNKNOWN (which does not stall the pool, but does stop it pre-flighting
"no free GPU").

### What v0.1.0 → v0.1.1 drops if you skip it

Both fields `updatePolicy` added:

| Field | Consequence of the old schema |
|---|---|
| `spec.updatePolicy` | `type: RollingUpdate` is accepted and discarded. The pool reports `Manual` and never replaces a stale cell — the feature looks enabled and does nothing |
| `status.cells[].templateHash` | the operator's writes vanish, so `Updated` compares against an empty hash. An empty hash counts as current by design, so **drift reports as up-to-date forever** |

## The rest of an upgrade

```bash
helm upgrade gpucellpool oci://ghcr.io/kubeswift-io/charts/gpucellpool \
  --version X.Y.Z -n gpucellpool-system \
  -f <(helm get values gpucellpool -n gpucellpool-system -o yaml)
```

Two notes on that command:

- Pass the old values through a file rather than using `--reuse-values`, which
  skips defaulting for value blocks a new chart version added and can leave nil
  where the templates expect a map.
- `helm get values -o yaml` output is the values document itself, with no header
  line to strip.

Running pools are not disturbed by an operator upgrade: cells are separate objects
in the infrastructure cluster, and the manager rebuilds its view from their live
state on the first reconcile. There is no state in the manager to migrate.

The webhook's self-signed certificate survives upgrades — the chart reuses the
existing Secret rather than minting a new one, so the `caBundle` and the serving
cert cannot drift apart.

## Downgrading

Downgrade the release, and leave the CRD alone. A newer CRD serving an older
operator is safe: the extra fields are simply unused. Removing fields from a CRD
that stored objects still carry is not.
