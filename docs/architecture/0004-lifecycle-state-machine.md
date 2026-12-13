# 0004 — 生命周期与状态机

## 1. 集群级状态机

`PPUClusterPolicy.status.phase` 只有四个值，由组件状态聚合而来：

```
            ┌──────────┐  所有 enabled 组件 Ready
   (创建)──►│ Pending  │──────────────────────► Ready
            └────┬─────┘                          │
                 │ 任一组件 NotReady              │ 任一组件 NotReady
                 ▼                                ▼
            ┌──────────┐                     ┌──────────┐
            │ NotReady │◄────────────────────┤ NotReady │
            └────┬─────┘                     └──────────┘
                 │ 组件返回不可恢复错误（镜像不存在、RBAC 缺失）
                 ▼
            ┌──────────┐
            │  Error   │
            └──────────┘
```

聚合规则（严格优先级，从上到下）：

1. 任一组件 `Error` → `phase=Error`；
2. 任一 enabled 组件 `NotReady` 或 `Blocked` → `phase=NotReady`；
3. 全部 enabled 组件 `Ready`（`Disabled`/`Ignored` 不计）→ `phase=Ready`；
4. 尚未产生任何 status → `Pending`。

`Ready` 之外的三种状态都必须带 `conditions[type=Ready].reason`，取值来自固定枚举（不是自由文本），便于告警规则匹配：`ComponentError`、`ComponentNotReady`、`ComponentBlocked`、`DuplicateResourceOwner`、`DriverVersionTooOld`。

## 2. 组件级状态

| state | 含义 | 何时进入 |
|---|---|---|
| `Ready` | 期望对象已存在且就绪副本数达标 | DaemonSet: `desired == ready`；Job: `Complete` |
| `NotReady` | 对象存在但未达标 | 副本不足、镜像拉取失败、Job 失败 |
| `Blocked` | 前置组件未 Ready，本组件未 Apply | 依赖链上游 NotReady |
| `Disabled` | 策略显式关闭，对象已清理 | `spec.*.state=disabled` |
| `Ignored` | 策略声明不管理，对象可能由他人创建 | `spec.*.state=ignored` |
| `Error` | 渲染或 apply 失败 | 模板错误、API 拒绝、RBAC 不足 |

**`Disabled` 与 `Ignored` 的区别很重要**：`Disabled` 会删对象（Operator 是所有者），`Ignored` 什么都不做（Operator 承认自己不是所有者）。前者用于「我不想要这个功能」，后者用于「这个功能别人在管」。混用会导致误删他人的 DaemonSet。

## 3. 组件就绪判定（不是「Pod Running」）

DaemonSet 的 `Ready` 判定用的是 `status.numberReady == status.desiredNumberScheduled` **并且** `observedGeneration >= generation`。只判断前者会在滚动更新期间误报 Ready（旧副本还 Ready，新副本还没起来）。

Job（validator）的 `Ready` 判定：`status.succeeded >= 1`；`status.failed >= spec.backoffLimit` → `Error`。

节点面还有一个额外的**语义就绪**判定，写在节点 Condition 上：

```
type: PPUReady
status: True   → 节点上 device plugin 已注册、allocatable 中的卡数 == gpu.count
status: False  → reason ∈ {DriverMissing, DriverVersionMismatch, DeviceCountMismatch,
                           PluginNotRegistered, SharedControlNodeMissing, DuplicateResourceOwner}
```

这个 Condition 由 device plugin 侧在每次 `ListAndWatch` 周期内上报（通过 patch 自己的 Node 对象），而不是由 Manager 计算——因为只有节点面知道 kubelet 实际接受了多少设备。Manager 汇总 Condition 用于 `status.readyNodes` 计数。

## 4. 收敛时序：正常路径

```
t0  kubectl apply ppuclusterpolicy
t0  controller: phase=Pending, 所有组件 NotReady
t0+1s  nodeFeature.Render → apply NFD DS + NodeFeatureRule
t0+30s NFD ready → 节点获得 pci-1ded.present
t0+30s driver.Render → apply driver-check DS（nodeSelector=pci-1ded.present）
t0+35s driver ready → 节点获得 gpu.ready=true + 驱动版本标签
t0+35s devicePlugin.Render → apply plugin DS（nodeSelector=gpu.ready=true）
t0+38s plugin 注册 → allocatable 出现 alibabacloud.com/ppu
t0+38s labeler.Render → apply labeler DS（PPU 节点）
t0+40s labeler 写 gpu.installed/gpu.count
t0+40s topology/metrics/exporter 并行 apply
t0+45s validator Job → Complete
t0+45s phase=Ready
```

关键点：**`nodeSelector` 用标签链而不是固定节点名**。每一环的 selector 依赖上一环产出的标签，这就是组件顺序的物理体现。如果某环没产出标签，下游 DS 会 `desiredNumberScheduled=0`，此时判定为 `Blocked` 而不是 `Ready`（0/0 不算就绪）——这是最容易写错的地方，见 `component.go` 的 `isDaemonSetReady`。

## 5. 故障路径：三个典型场景

### 5.1 KMD 未加载

```
driver.Status → NotReady{reason: DriverMissing, message: "/sys/module/alixpu not found on 2/2 nodes"}
devicePlugin → Blocked{reason: DependencyNotReady}
labeler → 仍运行（PPU 节点），写 installed=false, count=0
phase=NotReady, condition Ready=False reason=ComponentNotReady
```

此时业务 Pod `Pending`，但 `kubectl describe node` 能看到 `PPUReady=False` 与具体 reason。比「静默 Pending」好。

### 5.2 资源所有权冲突（ACK 插件同跑）

```
devicePlugin.Apply 前探测：allocatable 中已有 alibabacloud.com/ppu 且非本 DS 上报
→ 不 Apply，status=Error{reason: DuplicateResourceOwner}
→ 发 Warning Event，phase=Error
```

这是**拒绝启动**而不是「覆盖」。两个上报者会让 kubelet 认为有 16 张卡，调度超额分配，最终 Pod 运行时报错——比直接失败更难排查。

### 5.3 kubelet 重启

```
插件进程存活，socket 被 kubelet 重建
→ watchKubelet 检测 inode/mtime 变化（3s 内）
→ 重新 Register，allocatable 恢复
→ 期间 Node Condition PPUReady=False{reason: PluginNotRegistered}
→ 恢复后 True
```

Operator 不介入此路径（它做不了什么），但 Condition 的变化让这件事**可观测**。这是 Operator 相对裸插件的少数真实增益之一。

## 6. 升级与回滚

组件版本由 `spec.*.version`（镜像 tag）表达。变更时：

1. `Render` 产生新 DaemonSet spec；
2. server-side apply 触发滚动更新（默认 `maxUnavailable=1`）；
3. `Ready` 判定包含 `observedGeneration`，滚动期间 phase 保持 `NotReady` 直到全部新副本就绪；
4. 回滚 = 把 `version` 改回旧值并 apply。无 Helm release 历史，回滚靠 Git 里的策略 YAML（这也是一种选择：GitOps 友好）。

`validator` 在每次 devicePlugin 版本变更后自动重跑（因为 Job 名带版本 hash，`spec.validator.jobSuffix` 由 controller 计算）。这样升级失败会被 validator 捕获，而不是等业务方报障。
