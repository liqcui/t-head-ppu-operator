# T-Head PPU GPU Operator

平头哥真武（Zhenwu）PPU 的 Kubernetes GPU Operator。把「一个 device plugin」升级成「一个有状态机、可声明式治理、能自愈的控制面」——组件顺序、依赖校验、按节点画像打标、指标暴露、拓扑发现，全部由一个 CRD 描述并收敛。

**对标物**：[NVIDIA/gpu-operator](https://github.com/NVIDIA/gpu-operator) 的 `ClusterPolicy` 组件状态机，[rocm/gpu-operator](https://github.com/rocm/gpu-operator) 的 `DeviceConfig` + 轻量单二进制风格。差异见 [docs/architecture/0005-comparison.md](docs/architecture/0005-comparison.md)。

**底座**：[liqcui/t-head-ppu-device-plugin](https://github.com/liqcui/t-head-ppu-device-plugin)。本工程不是它的替代，而是它的编排层——设备发现、`/dev` 注入、`ppu-smi` 解析、DCGM 兼容指标这些硬逻辑沿用该仓库已验证的实现；本工程补齐控制面、状态机、节点画像与生命周期。

---

## 1. 它解决什么问题

单跑一个 DaemonSet 的 device plugin，在离线集群里会遇到四类「静默失败」，都不是插件本身能解决的：

| 故障 | 单 DaemonSet 的表现 | Operator 的处置 |
|---|---|---|
| KMD 未加载 / 版本与 SDK 不匹配 | 插件报「0 张卡」，Pod 一直 Pending，无告警 | `Driver` 组件先做前置校验，不通过则把节点标 `ppu.example.com/gpu.ready=false` 并给出 Reason，且**不注册**设备插件 |
| 节点没有 PPU，但业务用 `nodeSelector` 选中了它 | 调度成功、运行时报无设备 | `Labeler` 在全节点写 `gpu.installed=false`，选择器天然精确 |
| kubelet 重启后资源静默归零 | `allocatable` 里没有资源，无事件 | 设备插件内置 socket 监视并重注册；Operator 的 `DevicePlugin` 组件再兜一层（检测 `allocatable` 与实际卡数偏差） |
| 一个组件挂了没人知道 | 无状态可查 | `PPUClusterPolicy.status` 逐组件回报 `state/reason/message` + 节点级 Condition |

核心判断：**device plugin 是数据面，Operator 是控制面。** 把前置校验、顺序依赖、状态收敛放进插件，会让插件从 400 行涨到 4000 行且无法复用；放进 Operator，插件可以继续做一个「只认 `/dev` 的哑设备」——这也正是 NVIDIA 把 GFD、driver、validator、MIG manager 拆成独立组件的原因。

---

## 2. 组件与顺序

`PPUClusterPolicy` 的每个字段对应一个组件，按下列顺序收敛（前一组件不 Ready，后一组件不启动）。这个顺序不是随意排的，见 [docs/architecture/0004-lifecycle-state-machine.md](docs/architecture/0004-lifecycle-state-machine.md) 的依赖图。

| # | 组件 | 跑在哪 | 做什么 | 默认 |
|---|---|---|---|---|
| 1 | `nodeFeature` | ConfigMap + NodeFeatureRule（NFD 本体复用集群已有安装） | 识别 PCI `1ded`、放宽 `deviceClassWhitelist`、产出 `ppu.example.com/device=true`。NFD 缺失时置 `NFDNotInstalled` 并指向 `deploy/nfd/` | enabled |
| 2 | `driver` | DaemonSet（PPU 节点） | **校验**宿主机 KMD（不安装）：`/sys/module/alixpu/version`、`alipci/alixpu/alixpu_peermem` 三模块、`/dev/alixpu{,_ctl}`。`mode: managed` 时才走容器化安装（离线场景默认关闭） | enabled |
| 3 | `devicePlugin` | DaemonSet（PPU 节点） | 上报 `alibabacloud.com/ppu`，`Allocate` 注入 `/dev` 节点，监视 kubelet socket | enabled |
| 4 | `labeler` | DaemonSet（所有节点） | 写 `ppu.example.com/gpu.*` 一族标签，无卡节点也写 `installed=false` | enabled |
| 5 | `topology` | 与 labeler 同进程（PPU 节点） | 读 sysfs PCIe/NUMA，写 `ppu.example.com/topology` 注解；为调度器/拓扑感知提供数据 | enabled |
| 6 | `metrics` | DaemonSet（PPU 节点） | DCGM 兼容指标（`DCGM_FI_DEV_*`），`/metrics` 文本暴露，无需 Prometheus 客户端库 | enabled |
| 7 | `validator` | Job（每个 PPU 节点一次） | 部署后验收：能起 Pod、能看到分配的卡、`ppu-smi -L` 数量正确 | enabled |

**为什么没有 `toolkit` 组件。** 平头哥没有 container-runtime hook，设备隔离靠 `Allocate` 返回的 `DeviceSpec` 完成。NVIDIA 必须有 `nvidia-container-toolkit` 改写 OCI spec，ROCm 同理；平头哥这条链路直接短一截。硬塞一个空实现的 `toolkit` 只会误导后来者，所以本 CRD 里没有这个字段，并在 [ADR-0002](docs/decisions/0002-no-toolkit-component.md) 里写明理由。

**为什么 `labeler` 跑在所有节点。** 只有跑全节点才能写 `installed=false`。这是「用 `installed=true` 精确选中」的前提，也是对齐沐曦 `metax-gpu-label` 语义的关键（见原插件 README §9）。labeler 与 device plugin 同一个二进制、同一个镜像，用 `--mode` 切换。

---

## 3. 资源与标签契约

这一节是**对外 SLA**，业务方和调度器只依赖这里。

### 资源

```
alibabacloud.com/ppu: <整数>        # 整卡数，唯一扩展资源
```

沿用 ACK 插件与官方 `t-head/ppu-scheduler-action` 的资源名，存量清单零改动。不引入 `ppu.example.com/*` 作为资源名——两套资源名必然导致重复上报与分配冲突（原插件 README 已警告过 ACK 与本插件不能同跑）。

### 标签（`ppu.example.com/` 前缀，可配）

| 键 | 取值 | 写入者 | 语义 |
|---|---|---|---|
| `gpu.installed` | `true`/`false` | labeler | 节点是否有可用 PPU（**全节点都写**） |
| `gpu.count` | `0`..`N` | labeler | 可信卡数（通过 Rdev 校验的） |
| `gpu.ready` | `true`/`false` | driver 组件 | KMD + 设备节点 + SDK 前置校验通过 |
| `gpu.product` | `M890P`/`810E`/… | labeler | 由 `board-type` 或 PCI device id 映射 |
| `gpu.family` | `gpgpu2`/`ppu001` | labeler | 产品族 |
| `gpu.memory` | `64GB`/`96GB` | labeler | 单卡显存（facts 文件优先） |
| `gpu.driver.major/minor/patch` | 整数 | driver 组件 | `/sys/module/alixpu/version` 拆分 |
| `gpu.mode` | `passthrough`/`vfio`/`unbound` | labeler | PCI 绑定到哪个驱动 |
| `vendor` | `t-head` | nodeFeature | 异构集群里按厂商分流 |

### 注解

| 键 | 内容 |
|---|---|
| `ppu.example.com/topology` | JSON：`{"numaGroups":[{"numa":0,"devices":["ppu-0",...]}],"pcieRoots":{...}}` |
| `ppu.example.com/last-validation` | validator 结果摘要（时间、通过项、失败项） |

三个标签命名空间刻意分工，**不许交叉写**：`feature.node.kubernetes.io/*` 归 NFD，`board-type` 归装机/官方 scheduler，`ppu.example.com/gpu.*` 归本 Operator。两个控制器写同一个键 = 标签抖动。

---

## 4. 快速开始

```bash
# 0) 前置：节点已有 KMD，ppu-smi -L 可执行（离线装机镜像负责，Operator 不装驱动）
# 1) 安装 CRD + 控制面
kubectl apply -k deploy/
kubectl -n ppu-system rollout status deploy/t-head-gpu-operator

# 2) 下发策略（默认值即可，这里显式写出来便于审阅）
kubectl apply -f deploy/samples/ppuclusterpolicy_default.yaml

# 3) 看收敛状态
kubectl get ppuclusterpolicy cluster -o yaml
kubectl get ppuclusterpolicy cluster -o jsonpath='{range .status.components[*]}{.name}{"\t"}{.state}{"\t"}{.reason}{"\n"}{end}'

# 4) 业务侧验证
kubectl get nodes -l ppu.example.com/gpu.installed=true
kubectl apply -f deploy/samples/smoke-test.yaml
```

期望：`status.phase=Ready`；7 个组件均为 `Ready` 或被显式 `disabled`；PPU 节点 `allocatable` 里有 `alibabacloud.com/ppu: 8`。

---

## 5. 与「只跑 device plugin」的边界

明确不做的，以及为什么：

| 不做 | 理由 | 需要时怎么办 |
|---|---|---|
| 安装 KMD（默认） | 离线集群的驱动由装机镜像统一管理，容器化安装要匹配 kernel headers，风险远大于收益；`mode: managed` 保留但默认关闭 | 打开 `spec.driver.mode=managed`，镜像需含 `--dkms` 流程 |
| 软切分（`hggc_quota.so` 配额） | 依赖容器内卡序号位置型寻址（`HGGC_DEVICE_MEMORY_LIMIT_<i>`），注入顺序错就静默错位 | 用 GPUStack，不自研 |
| MIG（M890/M890P/M530） | 硬件不支持 | 换 810E 机型，`spec.mig` 预留字段 |
| gang 调度 | 不是 device plugin / operator 的职责 | 官方 `ppu-scheduler` 或 Volcano，Operator 只提供拓扑数据 |
| Web UI / 多租户 | 本工程是单集群运维面 | 见 `universal-gpu-operator`，那才是异构治理面 |

---

## 6. 仓库结构

```
api/v1alpha1/          CRD 类型（PPUClusterPolicy）
cmd/manager/           控制面入口（controller-runtime）
cmd/agent/             节点面入口（一个二进制，--mode 切换五个子系统）
internal/controller/   收敛循环：组件编排、状态聚合、节点统计
internal/component/    七个组件，各自独占自己的 manifest 模板
internal/ppu/          设备发现层：sysfs / procfs / ppu-smi / Rdev 校验
internal/deviceplugin/ gRPC 服务 + kubelet 注册与重注册
internal/labeler/      节点画像
internal/exporter/     DCGM 兼容指标
internal/validator/    七组前置/后置检查
internal/topology/     NUMA / PCIe 拓扑
deploy/                CRD、RBAC、控制面、样例
docs/                  architecture/ 与 decisions/
```

模块边界与依赖方向见 [docs/architecture/0003-module-division.md](docs/architecture/0003-module-division.md)。

---

## 7. 构建与验证

```bash
make verify     # go vet + go build ./... + go test ./...
make manifests  # 由 api/ 生成 deploy/crd（controller-gen）
make image      # 多阶段构建，产物 scratch
make push
```

**当前状态（必须如实告知）**：代码在无 Go 工具链、无外网的环境下编写，**未编译、未跑测试**。`make verify` 是你在有工具链环境里的第一件事；`internal/ppu` 的解析逻辑与 `internal/deviceplugin` 的注册逻辑最可能先报错。这不是「应该能跑」，是「需要先验证」。

---

## 8. 许可证

Apache-2.0。
