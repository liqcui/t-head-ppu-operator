# 部署与迁移指南

本文按「离线集群 + Harbor」编写。Harbor 使用正式域名
`harbor.isuanova.com/t-head/ppu`；其他 registry 用 `IMAGE_REGISTRY` 覆盖。
仓库不包含真实 IP、主机名或凭据。

## 1. 前置条件

- Kubernetes v1.29+（参考集群为 v1.35）。
- 节点已由装机镜像提供 KMD/SDK：
  - `/sys/module/alipci`、`/sys/module/alixpu`、`/sys/module/alixpu_peermem`
  - `/dev/alixpu`、`/dev/alixpu_ctl`、`/dev/alixpu_ppu*`
  - 可选：`/opt/PPU_SDK/bin/ppu-smi`（SMI 指标增强）
- 集群已有 NFD（推荐 NFD Operator，worker 名
  `node-feature-discovery-worker`）。没有 NFD 时 `nodeFeature` 组件会报
  `NFDNotInstalled`，可先设为 `ignored`。
- Harbor 项目（例如 `t-head/ppu`）已创建，构建机已 `docker login`。

## 2. 构建与推送镜像

```bash
# 国内网络；离线构建机可换成内部 goproxy
export GOPROXY=https://goproxy.cn,direct

# 运行时镜像（推荐；不从 Docker Hub 拉 golang builder）
export IMAGE_REGISTRY=harbor.isuanova.com/t-head/ppu
export RUNTIME_BASE_IMAGE=docker.m.daocloud.io/library/ubuntu:24.04
make image-runtime
make push
```

也可以使用多阶段构建（需要能访问 `golang:1.24` 与 `distroless` 镜像）：

```bash
make image
make push
```

镜像清单：

| 用途 | 镜像 |
|---|---|
| 控制面 | `harbor.isuanova.com/t-head/ppu/t-head-gpu-operator:v0.1.9` |
| 节点面 | `harbor.isuanova.com/t-head/ppu/t-head-gpu-agent:v0.1.9` |
| 校验 Job | `harbor.isuanova.com/t-head/ppu/busybox:1.36` |

`busybox` 需要单独 mirror：

```bash
docker pull docker.m.daocloud.io/library/busybox:1.36
docker tag docker.m.daocloud.io/library/busybox:1.36 harbor.isuanova.com/t-head/ppu/busybox:1.36
docker push harbor.isuanova.com/t-head/ppu/busybox:1.36
```

## 3. 迁移：先停掉既有设备插件

参考集群里可能已经有 `thead-ppu/ppu-device-plugin`（或 ACK 的
`ack-ppu-device-plugin`）。两个插件同时上报 `alibabacloud.com/ppu` 会让
kubelet 认为卡数翻倍，调度器超额分配。

```bash
# 1) 先停掉旧插件（不要直接删，保留回滚）。某些集群不暴露 DaemonSet
#    scale 子资源，用 patch nodeSelector 更可靠。
kubectl -n thead-ppu patch ds/ppu-device-plugin --type=merge \
  -p '{"spec":{"template":{"spec":{"nodeSelector":{"ppu-operator-disabled":"true"}}}}}'
kubectl -n thead-ppu patch ds/ppu-exporter --type=merge \
  -p '{"spec":{"template":{"spec":{"nodeSelector":{"ppu-operator-disabled":"true"}}}}}'

# 2) 确认 allocatable 归零（等待 kubelet 重新上报）
kubectl get node <worker-node> -o jsonpath='{.status.allocatable}'
```

Operator 的 `DuplicateResourceOwner` 检测会匹配 DaemonSet 名、镜像名和
`--resource-name` 参数；检测到竞争所有者时置 `phase=Error`，不会自动删除
别人的工作负载。回切时删除该 nodeSelector 的步骤见 §9.2。

## 4. 安装

### 4.1 Kustomize

```bash
# 默认镜像已在 harbor.isuanova.com/t-head/ppu，直接 apply
kubectl apply -k deploy/
kubectl -n thead-operator rollout status deploy/t-head-gpu-operator
kubectl apply -f deploy/samples/ppuclusterpolicy_default.yaml
```

如果使用其他 Harbor，用渲染脚本替换 registry，不改仓库文件：

```bash
export IMAGE_REGISTRY=<registry>/t-head/ppu
hack/render-harbor.sh | kubectl apply -f -
hack/render-policy.sh | kubectl apply -f -
```

如果 Harbor 需要拉取凭据：

```bash
kubectl -n thead-operator create secret docker-registry harbor-pull-secret \
  --docker-server=harbor.isuanova.com \
  --docker-username=<user> \
  --docker-password=<password>
# 然后在 policy 的 spec.common.imagePullSecrets 中引用
```

### 4.2 Helm

```bash
helm install t-head-gpu-operator deploy/helm/t-head-gpu-operator \
  --namespace thead-operator --create-namespace \
  --set image.repository=harbor.isuanova.com/t-head/ppu/t-head-gpu-operator \
  --set agent.repository=harbor.isuanova.com/t-head/ppu/t-head-gpu-agent \
  --set policy.validator.testImage=harbor.isuanova.com/t-head/ppu/busybox:1.36
```

## 5. 验证

```bash
# 组件状态
kubectl get ppucp cluster -o yaml
kubectl get ppucp cluster -o jsonpath='{range .status.components[*]}{.name}{"\t"}{.state}{"\t"}{.reason}{"\n"}{end}'

# 节点标签与资源
kubectl get nodes -l ppu.alibabacloud.com/gpu.installed=true
kubectl get node <worker-node> -o jsonpath='{.status.allocatable}' | jq

# 节点条件
kubectl get node <worker-node> -o jsonpath='{range .status.conditions[?(@.type=="PPUReady")]}{.status}{" "}{.reason}{"\n"}{end}'

# 实时已分配/剩余（labeler 按 Pod limits 统计；allocatable 本身是总量）
kubectl get node <worker-node> -o jsonpath='{.metadata.labels.ppu\.alibabacloud\.com/gpu\.allocated}{" / "}{.metadata.labels.ppu\.alibabacloud\.com/gpu\.free}{"\n"}'

# 业务 smoke
kubectl apply -f deploy/samples/smoke-test.yaml
kubectl logs ppu-smoke-test
```

期望：`phase=Ready`，`alibabacloud.com/ppu: 8`，`PPUReady=True`。

完整的节点标签、注解、condition、Pod 内环境变量和指标标签契约见
[`docs/reference/node-contract.md`](reference/node-contract.md)。

## 6. 驱动安装模式

`spec.driver.mode` 支持三种取值：

| mode | 行为 | 适用 |
|---|---|---|
| `host` | 只校验 `/sys/module/alixpu/version`、三模块、`/dev/alixpu{,_ctl}`；不加载/卸载任何模块 | 装机镜像统一管理驱动 |
| `auto`（推荐） | 额外渲染特权 `ppu-driver-installer` DaemonSet；installer 先检查 `/sys/module/alixpu/version`，已存在则直接复用（pre-install 路径），不存在才安装 | 混合集群：部分节点已有驱动 |
| `managed` | 始终渲染 installer；installer 仍会在驱动已加载时跳过 | 需要 Operator 统一管理驱动 |

installer 的安装顺序：

1. 如果 `/opt/ppu-driver/install.sh` 存在且可执行，先执行 vendor installer；
2. 否则按 `alipci` → `alixpu` → `alixpu_peermem` 顺序 `modprobe`，没有 `modprobe` 时回退到
   `insmod /lib/modules/$(uname -r)/updates/<m>.ko`；
3. 最后校验 `/sys/module/alixpu/version`；失败则 CrashLoop，`reason=DriverInstallerNotReady`。

自定义 vendor 镜像：

```yaml
spec:
  driver:
    mode: auto
    managedImage: <registry>/<vendor-driver-installer>:<tag>
    installCommand: ["/bin/sh", "-c"]
    installArgs: ["/opt/vendor/install.sh"]
```

installer 挂载 `/lib/modules`、`/lib/firmware`、`/usr/src`、`/var/lib/dkms`、`/etc`、
`/dev`、`/sys`、`/proc`、`/opt/ppu-driver`，并以 privileged 运行；请确保镜像与宿主机
kernel headers 匹配。参考集群已安装驱动，installer 日志为
`PPU driver already loaded: ...`，走 pre-install 路径。

## 7. PPU metrics exporter

Operator 提供两套 exporter，可同时存在：

| 组件 | 端口 | 说明 |
|---|---|---|
| `spec.metrics` | 9402 | Agent 内置轻量 exporter（`ppu-metrics` Service），无额外镜像 |
| `spec.exporter` | 9400 | 复用官方 `gpu-prometheus-exporter-ppu`（DCGM exporter）镜像，指标更丰富 |

默认样例同时启用两者。只保留一套时，把另一个 `state` 设为 `disabled` 即可。

官方 exporter 配置：

```yaml
spec:
  exporter:
    state: enabled
    image: "harbor.isuanova.com/t-head/acs/gpu-prometheus-exporter-ppu:ppu-v4.5.3-1.12.16-4.8.2.1-2-0a7d2d1c-aliyun"
    port: 9400
    # 可选：挂载 /var/lib/kubelet/pod-resources，用于 pod/namespace 标签
    podResources: false
    # podResources=true 时同时挂载运行时 socket
    runtimeSocket: /run/containerd/containerd.sock
    # 可选：覆盖镜像内 metrics CSV 路径
    # metricsConfig: /etc/dcgm-exporter/ack-used-dcp-metrics.csv
```

Service：

```text
ppu-exporter.thead-operator:9400   # 官方 exporter
ppu-metrics.thead-operator:9402    # 内置 agent exporter
```

可选的 Prometheus ServiceMonitor 见 `deploy/monitoring/servicemonitor.yaml`。
官方 exporter 的指标名/标签与 ACK/DCGM 面板一致，适合直接复用现成仪表盘。

## 8. 升级与回滚

```bash
# 改 image tag（Kustomize）
kubectl -n thead-operator set image deploy/t-head-gpu-operator \
  manager=<registry>/t-head/ppu/t-head-gpu-operator:v0.2.0
# 改 policy 里的 agent version
kubectl patch ppucp cluster --type=merge \
  -p '{"spec":{"devicePlugin":{"version":"v0.2.0"}}}'
```

- 回滚 = 把 image/version 改回旧值。
- `status.observedGeneration` 与 DaemonSet `observedGeneration` 保证滚动期间
  不会误报 Ready。
- validator Job 名包含 image/version/args hash，升级后自动重跑；Job 有
  `ttlSecondsAfterFinished: 3600`，不会永久堆积。

## 9. 卸载与切回官方 thead-ppu

### 9.1 卸载 Operator

```bash
# 先删 policy，让 finalizer 清理 Operator 拥有的 DaemonSet/Job/Service/NodeFeatureRule
kubectl delete ppucp cluster

# Kustomize 安装
kubectl delete -k deploy/
# 或 Helm 安装（Helm 默认不删 CRD，需要时再手工删）
helm uninstall t-head-gpu-operator -n thead-operator
kubectl delete crd ppuclusterpolicies.ppu.alibabacloud.com
```

finalizer 不会删除 `thead-ppu` 里的旧插件；旧插件在迁移时是被
`ppu-operator-disabled=true` nodeSelector 停掉的，不是 scale 到 0。

### 9.2 恢复旧插件

```bash
for ds in ppu-device-plugin ppu-exporter; do
  kubectl -n thead-ppu patch ds "$ds" --type=json \
    -p='[{"op":"remove","path":"/spec/template/spec/nodeSelector/ppu-operator-disabled"}]'
done
kubectl -n thead-ppu get ds,pods -o wide
```

如果 patch 报 `missing path`，说明该 DS 没有这个 key（例如已经手工清理过），
直接看下一步即可。某些集群不暴露 DaemonSet 的 `scale` 子资源，
不要用 `kubectl scale ds` 恢复。

### 9.3 清理 Operator 写在节点上的元数据

旧插件不维护这些键；留着会让 `kubectl get nodes` 和监控误以为 Operator
仍在运行。

```bash
NODE=<worker-node>

# 删除所有 ppu.alibabacloud.com/* 节点标签
for k in $(kubectl get node "$NODE" -o json \
  | jq -r '.metadata.labels | keys[] | select(startswith("ppu.alibabacloud.com/"))'); do
  kubectl label node "$NODE" "$k-"
done

# 删除拓扑注解
kubectl annotate node "$NODE" ppu.alibabacloud.com/topology-

# 删除 PPUReady condition（先找到数组下标）
IDX=$(kubectl get node "$NODE" -o json \
  | jq -r '.status.conditions | to_entries[] | select(.value.type=="PPUReady") | .key')
[ -n "$IDX" ] && kubectl patch node "$NODE" --subresource=status --type=json \
  -p="[{\"op\":\"remove\",\"path\":\"/status/conditions/$IDX\"}]"
```

不要删除 `thead.com/ppu.present`、`feature.node.kubernetes.io/*`：它们由
CubeStack 的 NFD 规则维护，旧插件也依赖它们调度。

### 9.4 验证

```bash
kubectl -n thead-ppu get ds,pods -o wide
kubectl get node "$NODE" -o jsonpath='{.status.capacity.alibabacloud\.com/ppu}{" / "}{.status.allocatable.alibabacloud\.com/ppu}{"\n"}'
# 期望 8 / 8，旧 device-plugin 和 exporter 均 1/1
```

再用一个 1 卡 Pod 验证旧插件真的能分配：

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: ppu-official-smoke
spec:
  restartPolicy: Never
  containers:
    - name: test
      image: harbor.isuanova.com/t-head/ppu/busybox:1.36
      command: ["/bin/sh", "-c", "ls -l /dev/alixpu*; sleep 300"]
      resources:
        limits:
          alibabacloud.com/ppu: 1
```

旧插件只挂载 `/dev/alixpu_ppu<N>`，**不注入** `PPU_VISIBLE_DEVICES` /
`PPU_DEVICE_UUIDS`；这与新 Operator 的行为不同，回切前要确认业务不依赖
这两个变量。分配期间 `kubectl describe node "$NODE"` 的
`Allocated resources` 应显示 `alibabacloud.com/ppu 1 1`。

## 10. 排查

| 现象 | 原因 | 处理 |
|---|---|---|
| manager CrashLoop，日志 `leases` forbidden | RBAC 缺 `coordination.k8s.io/leases` | 应用最新 `deploy/rbac/rbac.yaml` |
| agent Pod `hostPath type check failed: /etc/ppu` | `/etc/ppu` 不存在 | 已改为 `DirectoryOrCreate`；确认镜像版本 |
| `phase=Error`，`DuplicateResourceOwner` | 旧插件仍在运行 | 用 nodeSelector `ppu-operator-disabled=true` 停掉旧 DS，见 §3 |
| `NFDNotInstalled` | NFD worker 不在已知命名空间 | 安装 NFD，或 `nodeFeature.state=ignored` |
| `gpu.ready=false`，`DriverMissing` | KMD 未加载/版本低于 `minVersion` | 检查 `/sys/module/alixpu`、`ppu-smi -L` |
| `ppu_smi_available 0` | SDK 路径未挂载或镜像非 glibc | 设置 `spec.devicePlugin.sdkPath=/opt/PPU_SDK`，使用 `distroless/cc` 或 runtime 镜像 |
| 节点有 8 张卡但上报 12 | 同厂商 NVMe 被当成 PPU | 已按 class `03`/device `6005` 过滤；确认镜像版本 |
| exporter 指标为空 | SMI 查询字段不匹配 | 使用 v1.31 字段；老 SDK 会走 base 降级 |
| validator Job 一直 Pending | `gpu.ready` 未写入 | 看 driver 组件状态与节点条件 |

## 11. 离线打包

```bash
make offline-bundle
# 生成 dist/t-head-gpu-operator_v0.1.9.tar + .sha256
# 集群侧：
ctr -n k8s.io images import dist/t-head-gpu-operator_v0.1.9.tar
```
