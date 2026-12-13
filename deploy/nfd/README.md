# NFD prerequisites for PPU detection

The operator manages **NFD configuration only** (the worker config Map and the
`NodeFeatureRule`). It does not install NFD: a second NFD alongside an existing
one is how node labels end up flapping between two masters.

Install one of these first:

```bash
# Option A — upstream chart (online build machine, images mirrored offline)
helm repo add nfd https://kubernetes-sigs.github.io/node-feature-discovery/charts
helm install nfd nfd/node-feature-discovery \
  --namespace node-feature-discovery --create-namespace \
  --set worker.config=null

# Option B — if an existing GPU Operator already ships NFD
kubectl get ds -A | grep nfd-worker
```

Then apply the policy; the operator writes `ppu-nfd-worker-conf` and the
`ppu-detection` NodeFeatureRule into `ppu-system`.

**Caveat that costs people an afternoon:** NFD only reports `pci.device`
features for classes in its whitelist. The PPU reports class `0302`, which is
outside NFD's default list. Our ConfigMap widens it to `03`, but the stock
`nfd-worker` Deployment/DaemonSet must actually consume that ConfigMap. If NFD
was installed by another operator with its own config path, either:

- point `spec.nodeFeature.state: ignored` and merge the `pci.deviceClassWhitelist`
  into the existing NFD config yourself, or
- keep the component enabled and also pass the ConfigMap to that NFD (mount
  `ppu-nfd-worker-conf` at `/etc/kubernetes/node-feature-discovery/`).

## Manual fallback (no NFD at all)

Acceptable for a handful of nodes; not for a fleet, because nothing removes the
label when a card dies.

```bash
kubectl label node <node> ppu.example.com/device=true --overwrite
```

With that label in place the `driver` component schedules, publishes
`ppu.example.com/gpu.ready=true`, and the device plugin follows. The labeler and
the topology reporter do not depend on NFD at all.
