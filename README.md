# T-Head PPU GPU Operator

平头哥真武（Zhenwu）PPU 的 Kubernetes GPU Operator。把「一个 device plugin」升级成「一个有状态机、可声明式治理、能自愈的控制面」——组件顺序、依赖校验、按节点画像打标、指标暴露、拓扑发现，全部由一个 CRD 描述并收敛。

**对标物**：[NVIDIA/gpu-operator](https://github.com/NVIDIA/gpu-operator) 的 `ClusterPolicy` 组件状态机，[rocm/gpu-operator](https://github.com/rocm/gpu-operator) 的 `DeviceConfig` + 轻量单二进制风格。差异见 [docs/architecture/0005-comparison.md](docs/architecture/0005-comparison.md)。

**底座**：[liqcui/t-head-ppu-device-plugin](https://github.com/liqcui/t-head-ppu-device-plugin)。本工程不是它的替代，而是它的编排层——设备发现、`/dev` 注入、`ppu-smi` 解析、DCGM 兼容指标这些硬逻辑沿用该仓库已验证的实现；本工程补齐控制面、状态机、节点画像与生命周期。

---

## 1. 它解决什么问题

单跑一个 DaemonSet 的 device plugin，在离线集群里会遇到四类「静默失败」，都不是插件本身能解决的：

| 故障 | 单 DaemonSet 的表现 | Operator 的处置 |
|---|---|---|
| KMD 未加载 / 版本与 SDK 不匹配 | 插件报「0 张卡」，Pod 一直 Pending，无告警 | `Driver` 组件先做前置校验，不通过则把节点标 `ppu.alibabacloud.com/gpu.ready=false` 并给出 Reason，且**不注册**设备插件 |
| 节点没有 PPU，但业务用 `nodeSelector` 选中了它 | 调度成功、运行时报无设备 | `Labeler` 只在 PPU 节点写 `gpu.installed`，非 PPU 节点没有该标签；`gpu.installed=true` 选择器天然精确 |
| kubelet 重启后资源静默归零 | `allocatable` 里没有资源，无事件 | 设备插件内置 socket 监视并重注册；Operator 的 `DevicePlugin` 组件再兜一层（检测 `allocatable` 与实际卡数偏差） |
| 一个组件挂了没人知道 | 无状态可查 | `PPUClusterPolicy.status` 逐组件回报 `state/reason/message` + 节点级 Condition |

核心判断：**device plugin 是数据面，Operator 是控制面。** 把前置校验、顺序依赖、状态收敛放进插件，会让插件从 400 行涨到 4000 行且无法复用；放进 Operator，插件可以继续做一个「只认 `/dev` 的哑设备」——这也正是 NVIDIA 把 GFD、driver、validator、MIG manager 拆成独立组件的原因。

---

## 2. 组件与顺序

`PPUClusterPolicy` 的每个字段对应一个组件，按下列顺序收敛（前一组件不 Ready，后一组件不启动）。这个顺序不是随意排的，见 [docs/architecture/0004-lifecycle-state-machine.md](docs/architecture/0004-lifecycle-state-machine.md) 的依赖图。

| # | 组件 | 跑在哪 | 做什么 | 默认 |
|---|---|---|---|---|
| 1 | `nodeFeature` | NodeFeatureRule（NFD 本体复用集群已有安装） | 识别 PCI `1ded` + class `0302`、产出 `ppu.alibabacloud.com/device=true`。**不建 NFD worker 的 ConfigMap**（跨 namespace 挂不进去）；NFD 缺失时置 `NFDNotInstalled` 并指向 `deploy/nfd/` | enabled |
| 2 | `driver` | DaemonSet（PPU 节点） | **校验**宿主机 KMD：`/sys/module/alixpu/version`、`alipci/alixpu/alixpu_peermem` 三模块、`/dev/alixpu{,_ctl}`。`mode: auto/managed` 时额外渲染特权 installer，宿主机没有驱动才通过容器安装；`host` 只校验、不安装 | enabled |
| 3 | `devicePlugin` | DaemonSet（PPU 节点） | 上报 `alibabacloud.com/ppu`，`Allocate` 注入 `/dev` 节点，监视 kubelet socket | enabled |
| 4 | `labeler` | DaemonSet（PPU 节点） | 写 `ppu.alibabacloud.com/gpu.*` 一族标签；非 PPU 节点不运行 labeler | enabled |
| 5 | `topology` | 与 device plugin 同进程（`ppu-agent`，不产生独立对象） | 读 sysfs PCIe/NUMA，写 `ppu.alibabacloud.com/topology` 注解；为调度器/拓扑感知提供数据 | enabled |
| 6 | `metrics` | Service（PPU 节点） | 轻量内置 exporter：DCGM 兼容指标（`DCGM_FI_DEV_*`），`/metrics` 文本暴露，无需 Prometheus 客户端库 | enabled |
| 7 | `exporter` | DaemonSet（PPU 节点） | 复用官方 AI Stack/DCGM exporter 镜像，`:9400` 上报更丰富的指标；与内置 exporter 可同时存在，按需抓取 | enabled |
| 8 | `validator` | Job（每个 PPU 节点一次） | 部署后验收：能起 Pod、能看到分配的卡、`ppu-smi -L` 数量正确 | enabled |

**为什么没有 `toolkit` 组件。** 平头哥没有 container-runtime hook，设备隔离靠 `Allocate` 返回的 `DeviceSpec` 完成。NVIDIA 必须有 `nvidia-container-toolkit` 改写 OCI spec，ROCm 同理；平头哥这条链路直接短一截。硬塞一个空实现的 `toolkit` 只会误导后来者，所以本 CRD 里没有这个字段，并在 [ADR-0002](docs/decisions/0002-no-toolkit-component.md) 里写明理由。

**为什么 `labeler` 只跑在 PPU 节点。** 业务只需要用 `gpu.installed=true` 精确选中可用节点；没有 PPU 的节点不应该跑任何与 PPU 相关的 DaemonSet。`gpu.installed=false` 仍然会在 PPU 节点驱动异常（无 allocatable 卡）时写入，用于区分「有卡但坏了」和「没卡」。labeler 与 device plugin 同一个二进制、同一个镜像，用 `--mode` 切换。

---

## 3. 资源与标签契约

这一节是**对外 SLA**，业务方和调度器只依赖这里。

### 资源

```
alibabacloud.com/ppu: <整数>        # 整卡数，唯一扩展资源
```

沿用 ACK 插件与官方 `t-head/ppu-scheduler-action` 的资源名，存量清单零改动。不引入 `ppu.alibabacloud.com/*` 作为资源名——两套资源名必然导致重复上报与分配冲突（原插件 README 已警告过 ACK 与本插件不能同跑）。

### 标签（`ppu.alibabacloud.com/` 前缀，可配）

| 键 | 取值 | 写入者 | 语义 |
|---|---|---|---|
| `gpu.installed` | `true`/`false` | labeler | 节点是否有可用 PPU（**labeler 只在 PPU 节点运行；非 PPU 节点没有此标签**） |
| `gpu.count` | `0`..`N` | labeler | 可信卡数（通过 Rdev 校验的） |
| `gpu.allocated` | `0`..`N` | labeler | 当前已分配卡数（按本节点 Pod `limits` 统计） |
| `gpu.free` | `0`..`N` | labeler | 剩余可调度卡数 = `allocatable - allocated` |
| `gpu.ready` | `true`/`false` | driver 组件 | KMD + 设备节点 + SDK 前置校验通过 |
| `gpu.product` | `M890P`/`810E`/… | labeler | 由 `board-type` 或 `ppu-smi` 产品名映射 |
| `gpu.board` | `ZW-M890P` | labeler | 原始产品名，便于和装机/官方 scheduler 对齐 |
| `gpu.family` | `gpgpu2`/`ppu001` | labeler | 产品族 |
| `gpu.memory` | `144GiB`/`96GB` | labeler | 单卡显存（facts 文件优先，否则取 `ppu-smi memory.total`） |
| `gpu.driver.major/minor` | 整数 | driver 组件 | `/sys/module/alixpu/version` 拆分 |
| `gpu.driver.patch` | 字符串（如 `1-r684ce111119`） | driver 组件 | KMD 补丁串，不保证纯数字 |
| `gpu.mode` | `passthrough`/`vfio`/`unbound` | labeler | PCI 绑定到哪个驱动 |
| `vendor` | `t-head` | nodeFeature + labeler | 异构集群里按厂商分流；两处写同一个值 |

### 注解与条件

| 键/类型 | 内容 |
|---|---|
| `ppu.alibabacloud.com/topology`（annotation） | JSON：`{"version":1,"generatedAt":"...","numaGroups":[{"numa":0,"deviceIds":["GPU-..."],"bdfs":["0000:4d:00.0"]}],"unverified":false,"note":"..."}` |
| `PPUReady`（node condition） | `True/PPUReady` 表示 device plugin 已注册且卡数一致；`False/DriverMissing` 等表示前置检查失败 |

完整字段、写入者、Pod 内环境变量和回切清理步骤见
[`docs/reference/node-contract.md`](docs/reference/node-contract.md)。

标签命名空间刻意分工：`feature.node.kubernetes.io/*` 归 NFD，
`board-type` 归装机/官方 scheduler，`ppu.alibabacloud.com/gpu.*` 归本
Operator 的 labeler/driver；`ppu.alibabacloud.com/device` 和
`ppu.alibabacloud.com/vendor` 由 NFD 规则与 labeler 写同一个静态值。除这些
约定外不要交叉写，两个控制器写同一个键且值不一致 = 标签抖动。

> **关于 `Allocatable`**：Kubernetes 的 `status.allocatable` 是节点总容量，**不会**因为 Pod 调度而递减；调度器用已分配 `requests` 做扣减。要看实时剩余，使用本 Operator 写的 `gpu.free`（或官方 exporter 的分配指标），不要期望 `allocatable` 从 8 变成 7。

---

## 4. 快速开始

> **迁移提示**：如果集群里已经运行了 `thead-ppu/ppu-device-plugin`（CubeStack
> 参考集群的现状），先用 `ppu-operator-disabled=true` nodeSelector 停掉它。
> 两个设备插件同时上报 `alibabacloud.com/ppu` 会让 kubelet 认为卡数翻倍。Operator 检测到竞争
> 所有者时会置 `phase=Error`，不会自动删除别人的工作负载。
>
> ```bash
> kubectl -n thead-ppu patch ds/ppu-device-plugin --type=merge \
>   -p '{"spec":{"template":{"spec":{"nodeSelector":{"ppu-operator-disabled":"true"}}}}}'
> kubectl -n thead-ppu patch ds/ppu-exporter --type=merge \
>   -p '{"spec":{"template":{"spec":{"nodeSelector":{"ppu-operator-disabled":"true"}}}}}'
> ```
>
> 某些集群不暴露 DaemonSet 的 `scale` 子资源，`kubectl scale ds` 会报
> `the server could not find the requested resource`；上面的 patch 方式在
> 参考集群已验证。

```bash
# 0) 前置：节点已有 KMD，/dev/alixpu* 存在（离线装机镜像负责，Operator 不装驱动）
# 1) 安装 CRD + 控制面。默认镜像在正式 Harbor：harbor.isuanova.com/t-head/ppu
kubectl apply -k deploy/
kubectl -n thead-operator rollout status deploy/t-head-gpu-operator

# 2) 下发策略（默认值即可，这里显式写出来便于审阅）
kubectl apply -f deploy/samples/ppuclusterpolicy_default.yaml

# 3) 看收敛状态
kubectl get ppuclusterpolicy cluster -o yaml
kubectl get ppuclusterpolicy cluster -o jsonpath='{range .status.components[*]}{.name}{"\t"}{.state}{"\t"}{.reason}{"\n"}{end}'

# 4) 业务侧验证
kubectl get nodes -l ppu.alibabacloud.com/gpu.installed=true
kubectl apply -f deploy/samples/smoke-test.yaml
```

如果需要换到其他 Harbor，可用 `hack/render-harbor.sh` 在渲染时替换 registry，而不改仓库文件：

```bash
export IMAGE_REGISTRY=<registry>/t-head/ppu
hack/render-harbor.sh | kubectl apply -f -
```

期望：`status.phase=Ready`；8 个组件均为 `Ready` 或被显式 `disabled`；PPU 节点 `allocatable` 里有 `alibabacloud.com/ppu: 8`。

也可以用 Helm 安装：

```bash
helm install t-head-gpu-operator deploy/helm/t-head-gpu-operator \
  --namespace thead-operator --create-namespace \
  --set image.tag=v0.1.9 --set agent.tag=v0.1.9
```

---

## 5. 与「只跑 device plugin」的边界

明确不做的，以及为什么：

| 不做 | 理由 | 需要时怎么办 |
|---|---|---|
| 安装 KMD | 默认由装机镜像统一管理；`mode: auto/managed` 时 Operator 用特权 installer 容器安装，`auto` 在宿主机已有驱动时直接复用（pre-install 路径） | 设置 `spec.driver.mode=auto` 并提供 `managedImage`（或挂载 vendor installer 到 `/opt/ppu-driver`）；`host` 保持只校验 |
| 软切分（`hggc_quota.so` 配额） | 依赖容器内卡序号位置型寻址（`HGGC_DEVICE_MEMORY_LIMIT_<i>`），注入顺序错就静默错位 | 用 GPUStack，不自研 |
| MIG（M890/M890P/M530） | 硬件不支持 | 换 810E 机型；CRD 当前没有 `spec.mig` 字段，属于后续扩展点 |
| gang 调度 | 不是 device plugin / operator 的职责 | 官方 `ppu-scheduler` 或 Volcano，Operator 只提供拓扑数据 |
| Web UI / 多租户 | 本工程是单集群运维面 | 见 `universal-gpu-operator`，那才是异构治理面 |

---

## 6. 仓库结构

```
api/v1alpha1/          CRD 类型（PPUClusterPolicy）
cmd/manager/           控制面入口（controller-runtime）
cmd/agent/             节点面入口（一个二进制，7 个 --mode；all = device-plugin + 内置 exporter + topology 三个子系统）
internal/controller/   收敛循环：组件编排、状态聚合、节点统计
internal/component/    八个组件，各自独占自己的 manifest 模板
internal/ppu/          设备发现层：sysfs / procfs / ppu-smi / Rdev 校验
internal/deviceplugin/ gRPC 服务 + kubelet 注册与重注册
internal/labeler/      节点画像
internal/exporter/     DCGM 兼容指标
internal/validator/    七组前置/后置检查
internal/topology/     NUMA / PCIe 拓扑
deploy/                CRD、RBAC、控制面、样例
docs/                  architecture/ decisions/ reference/ guides/
```

模块边界与依赖方向见 [docs/architecture/0003-module-division.md](docs/architecture/0003-module-division.md)。

**查文档去哪：**

| 想知道 | 看 |
|---|---|
| device plugin 和 GPU Operator 到底怎么工作（图文原理） | [docs/guides/gpu-operator-and-device-plugin.html](docs/guides/gpu-operator-and-device-plugin.html) |
| 想看代码里那些 client 调用在干什么（apiserver / kubelet / list-watch 入门） | [docs/guides/kubernetes-client-tutorial.html](docs/guides/kubernetes-client-tutorial.html) |
| 想搞懂 gRPC 与 kubelet 的 device plugin 协议（怎么连、怎么被调、怎么排障） | [docs/guides/grpc-and-kubelet-device-plugin.html](docs/guides/grpc-and-kubelet-device-plugin.html) |
| 每个 Pod 干什么、为什么没被调度、Pod 之间靠什么交接 | [docs/reference/pod-map.md](docs/reference/pod-map.md) |
| CRD 某个字段什么意思、默认值是什么 | [docs/reference/crd-api.md](docs/reference/crd-api.md) |
| `status` 里一个 reason 是什么意思、该怎么处理 | [docs/reference/status-vocabulary.md](docs/reference/status-vocabulary.md) |
| 节点上会多出哪些标签/注解/条件、Pod 里有哪些变量 | [docs/reference/node-contract.md](docs/reference/node-contract.md) |
| 怎么装、怎么迁移、怎么回切官方插件 | [docs/deployment.md](docs/deployment.md) |
| 为什么这么设计（不装驱动、没有 toolkit、单二进制） | [docs/decisions/](docs/decisions/) |

---

## 7. 构建与验证

```bash
make verify       # gofmt + go vet + go test ./... -race + go build ./...
make manifests    # 由 api/ 生成 deploy/crd（controller-gen）
make image        # 多阶段构建：operator 用 distroless/static，agent 用 distroless/cc
make push         # 推送到 harbor.isuanova.com/t-head/ppu
```

**当前状态（2026-12-13）**：`make verify` 已通过；`go build ./...` 与
`go test ./... -race` 均为绿色。真实节点 `worker-node`
（8× ZW-M890P、KMD 2.3.1、`ppu-smi` v1.31）已验证
`/proc/driver/alixpu/ppus`、`/dev/alixpu_ppu0..7` 和 `--query-ppu` 字段。

镜像默认路径：

| 镜像 | 路径 |
|---|---|
| 控制面 | `harbor.isuanova.com/t-head/ppu/t-head-gpu-operator:v0.1.9` |
| 节点面 | `harbor.isuanova.com/t-head/ppu/t-head-gpu-agent:v0.1.9` |
| 校验 Job | `harbor.isuanova.com/t-head/ppu/busybox:1.36` |

离线构建/推送：

```bash
export GOPROXY=https://goproxy.cn,direct
sudo docker login harbor.isuanova.com
IMAGE_REGISTRY=harbor.isuanova.com/t-head/ppu make push
```

`agent` 镜像基于 `distroless/cc` 而不是 `scratch`：`ppu-smi` 是 glibc
动态链接程序，scratch 没有 loader，`--sdk-path` 永远不可能工作。若不需要
SDK 指标，可把 `spec.devicePlugin.sdkPath` 留空，镜像仍然很小（~20MB）。

## 8. 真实环境校准

参考集群（`cluster.conf`，2026-12）：

| 项 | 值 |
|---|---|
| 节点 | `worker-node` / `<node-ip>` / Ubuntu 24.04 / kernel 6.8.0-139 |
| K8s | v1.35.8，containerd 2.3.5 |
| PPU | 8× ZW-M890P，PCI `1ded:6005`，class `0302` |
| 共享控制节点 | `/dev/alixpu`（236:0）、`/dev/alixpu_ctl`（234:0） |
| 卡节点 | `/dev/alixpu_ppu0..7`（rdev minor 1..8；驱动 `Device Minor` 1..8，suffix = minor-1） |
| KMD | `alipci`/`alixpu` 2.3.1-r684ce111119，`alixpu_peermem` 1.1.0 |
| SDK | `/opt/PPU_SDK/bin/ppu-smi` v1.31；`/usr/local/PPU_SDK` 是空目录 |
| NFD | `nfd-operator/node-feature-discovery-worker`，标签 `feature.node.kubernetes.io/pci-0302_1ded.present=true` |
| 既有插件 | `thead-ppu/ppu-device-plugin`（迁移前用 nodeSelector 停掉） |
| 显存 | 147456 MiB = 144 GiB |
| NUMA | 卡分布在 NUMA 0/2/4/6，每节点 2 张/组 |

这些事实直接修正了几处实现假设，详见
[docs/architecture/0006-real-cluster-findings.md](docs/architecture/0006-real-cluster-findings.md)：
PCI 类过滤（同厂商 NVMe `1ded:3050` 不能算卡）、`ppu-smi` 字段名、
NFD 命名空间/标签、`/etc/ppu` 可选挂载、agent 基础镜像。

---

## 9. 许可证

Apache-2.0。
