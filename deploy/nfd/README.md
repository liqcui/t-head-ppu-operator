# NFD prerequisites for PPU detection

The operator manages **NFD configuration only** (the `NodeFeatureRule`). It
does not install NFD: a second NFD alongside an existing one is how node
labels end up flapping between two masters.

## Reference cluster shape

The CubeStack reference cluster runs NFD Operator:

```text
namespace: nfd-operator
DaemonSet: node-feature-discovery-worker
ConfigMap: node-feature-discovery-worker-conf   (nfd-worker.conf: "null")
Rules:     thead-ppu-presence -> thead.com/ppu.present=true
Labels:    feature.node.kubernetes.io/pci-0302_1ded.present=true
           thead.com/ppu.present=true
```

The stock NFD worker already reports the PCI class/vendor label for the PPU
(class `0302`, vendor `1ded`), so no worker ConfigMap is required. The
operator creates a `ppu-detection` `NodeFeatureRule` that produces
`ppu.alibabacloud.com/device=true`; the component's node affinity ORs the three
known labels, so it also works on clusters that only have the CubeStack rule.

If the `thead-ppu-presence` rule is already installed and you do not want a
second rule, set:

```yaml
spec:
  nodeFeature:
    state: enabled
    reuseExisting: true
```

## Install NFD (if absent)

```bash
# Online build machine; mirror the images for the offline cluster.
helm repo add nfd https://kubernetes-sigs.github.io/node-feature-discovery/charts
helm install nfd nfd/node-feature-discovery \
  --namespace nfd-operator --create-namespace
```

Then apply the policy. The operator writes the `ppu-detection` rule into the
cluster (NodeFeatureRule is cluster-scoped).

## Manual fallback (no NFD at all)

Acceptable for a handful of nodes; not for a fleet, because nothing removes
the label when a card dies.

```bash
kubectl label node <worker-node> ppu.alibabacloud.com/device=true --overwrite
```

With that label in place the `driver` component schedules, publishes
`ppu.alibabacloud.com/gpu.ready=true`, and the device plugin follows. The labeler
and the topology reporter do not depend on NFD at all.

## Why there is no worker ConfigMap

A ConfigMap is namespaced. The NFD worker in `nfd-operator` cannot mount a
ConfigMap from `thead-operator`, so writing `ppu-nfd-worker-conf` into the
operator namespace would be inert and misleading. The default NFD config
already reports the PPU PCI label; if a cluster needs a custom whitelist,
edit `node-feature-discovery-worker-conf` in the NFD namespace directly.
