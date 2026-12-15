# 0001 — 系统总览

> 状态：已实现（代码见 `internal/controller`、`internal/component`、`internal/agent`）

## 1. 一句话

一个 Kubernetes Operator，把平头哥 PPU 的八个节点侧组件（NFD/Driver/DevicePlugin/Labeler/Topology/Metrics/Exporter/Validator）收敛成由单个 `PPUClusterPolicy` CRD 描述的声明式状态机。

## 2. 两层三面

```
┌───────────────────────────── 控制面（Deployment, 2 副本 + leader election） ─────────────┐
│  PPUClusterPolicy Controller                                                          │
│    ├─ 组件状态机：按序 Apply/Cleanup，逐组件回报状态                                     │
│    ├─ 节点聚合器：统计 installed/ready 节点、总卡数、驱动版本分布                         │
│    └─ 事件与 Condition：把"为什么没 Ready"写成可读的 reason                            │
└────────────────────────────────────┬─────────────────────────────────────────────────┘
                                     │ 创建/更新 DaemonSet、Job（server-side apply）
┌────────────────────────────────────▼─────────────────────────────────────────────────┐
│ 节点面（DaemonSet, 每个节点 1 Pod；一个二进制，多子系统）                                 │
│                                                                                       │
│  Agent 启动流水线：                                                                    │
│   inventory(发现) → preflight(校验) → ┬─ deviceplugin(注册/分配)                       │
│                                        ├─ labeler(写标签)                              │
│                                        ├─ topology(写注解)                             │
│                                        └─ exporter(/metrics)                           │
└────────────────────────────────────┬─────────────────────────────────────────────────┘
                                     │ gRPC over unix socket
┌────────────────────────────────────▼─────────────────────────────────────────────────┐
│ 数据面：kubelet ←→ device plugin endpoint；容器内只有 /dev/alixpu*                     │
└───────────────────────────────────────────────────────────────────────────────────────┘
```

三个面：

- **控制面**只做编排，不碰设备。它没有 `privileged`，没有 hostPath，理论上可以跑在任意节点。
- **节点面**是唯一接触宿主机的部分，需要 `hostPath: /dev`、`/sys`、`/proc`、`/var/lib/kubelet/device-plugins`。
- **数据面**是 kubelet 与插件之间的 gRPC，以及最终注入容器的 `/dev` 节点。

这个切分决定了权限模型：控制面只有一个 ClusterRole 能操作 DaemonSet/Job/Node；节点面只有节点级 hostPath 访问，集群权限仅 `nodes patch`（labeler 用）。

## 3. 组件依赖图（决定收敛顺序）

```
nodeFeature ──► driver ──► devicePlugin ──┬──► topology
                                          ├──► metrics
                                          ├──► exporter
                                          └──► validator ◄── labeler
```

箭头方向是「左边 Ready 了右边才 Apply」，与各组件 `DependsOn()` 的返回值一致。

读法：

- `nodeFeature` 是唯一不需要前置的组件——它负责让后面所有组件能被调度到正确的节点上（NFD 打出 `pci-0302_1ded.present` / `thead.com/ppu.present`）。
- `driver` 是**闸门**：校验不过时，`devicePlugin` 不启动，节点被标 `gpu.ready=false`。宁可不上报，也不上报一张用不了的卡（沿用原插件的判断）。
- `labeler` 只跑在 PPU 节点（nodeAffinity 选择 nodeFeature 打出的标签），**不依赖 driver**；这样 KMD 坏掉时它仍能写 `installed=false`。它是 `validator` 的第二个前置。
- `topology`/`metrics`/`exporter` 依赖 `devicePlugin`，但彼此独立，可以并行。
- `exporter` 复用官方 AI Stack/DCGM exporter 镜像；`metrics` 是内置轻量 exporter，两者可同时存在。
- `validator` 最后跑：它验的是「整条链路」，不是单组件，所以同时依赖 `devicePlugin`（要有卡可分配）和 `labeler`（要有标签）。

Pod 级的对应关系、每个 Pod 的调度闸门与读写介质，见
[`docs/reference/pod-map.md`](../reference/pod-map.md)。

## 4. 一次 Reconcile 做了什么

```
1. Get PPUClusterPolicy "cluster"
2. spec.components 归一化（空 = 默认 enabled；ignored = 完全不管，连清理都不做）
3. for each 组件，按序：
     a. 若 state=disabled → Cleanup()（删除该组件拥有的所有对象）→ 记 status=Disabled
     b. 若 state=ignored → 跳过（不 apply 不 cleanup）→ 记 status=Ignored
     c. 若 state=enabled → Apply() → 探测实际状态 → 记 status=Ready/NotReady(reason)
     d. 若前一组件 NotReady 且当前组件声明了 dependsOn → 记 status=Blocked 并跳过 Apply
4. 聚合 status.components、status.phase、conditions
5. 更新 status（冲突则 requeue）
6. 固定 requeue 30s（用于漂移检测：有人手工删了 DaemonSet 也能自愈）
```

`Blocked` 是刻意引入的第四种状态。NVIDIA 的 ClusterPolicy 只有 `ready/notReady`，导致「driver 挂了」和「device plugin 挂了」在顶层不可区分，排障时必须一个个 `kubectl get ds`。多一个 `Blocked` + `reason` 字段，能直接回答「谁是第一个坏的」。

## 5. 与集群里既有组件的关系

| 既有组件 | 冲突风险 | 处置 |
|---|---|---|
| ACK `ack-ppu-device-plugin` | **高**：同报 `alibabacloud.com/ppu` | Operator 启动时检测同名资源上报者，若存在则拒绝启用自己的 devicePlugin 并置 `reason=DuplicateResourceOwner`，见 [ADR-0004](decisions/0004-single-resource-owner.md) |
| 独立部署的 `t-head-ppu-device-plugin` | 同上 | 同上。迁移路径：先 `disabled` 旧 DS，再 apply 策略 |
| 集群级 NFD（其他 Operator 装的） | 中：NodeFeatureRule 冲突 | `nodeFeature.state=disabled`，只保留 `nfd.enabled` 的检测；或复用已有 NFD 只 apply Rule |
| NVIDIA GPU Operator | 低：资源名不同 | 可共存，但 `vendor` 标签必须只有一个写者，见 labeler 的 `--label-owner` |
| 官方 `ppu-scheduler` | 无 | 互补：本 Operator 提供 `topology` 注解，官方 scheduler 消费 |

## 6. 状态可见性：三个层次的答案

排障时人只想知道「哪一层坏了」。所以状态分三层暴露，不重复：

| 层 | 载体 | 回答的问题 |
|---|---|---|
| 集群 | `PPUClusterPolicy.status.components[*].state/reason` | 哪个组件坏了，为什么 |
| 节点 | `node.status.conditions`（`PPUReady`）+ `ppu.alibabacloud.com/gpu.*` 标签 | 这个节点能不能跑 PPU 业务 |
| 设备 | `/metrics` 的 `ppu_device_health`、插件日志 | 具体哪张卡坏了（Xid/ECC） |

刻意**不**引入 `PPUNodeStatus` CRD：节点的硬件事实用标签表达（可被 `nodeSelector` 直接消费），细节用注解，不需要一个新对象增加 API 面积。这与 NFD/GFD 的选择一致。

## 7. 非目标

- 不是调度器。不做 gang scheduling、不做拓扑打分；只提供数据。
- 不是驱动管理器（默认 `host` 只校验；`auto/managed` 才通过特权 installer 容器安装）。
- 不是多租户平台。配额、隔离、计量不在本工程范围内。
