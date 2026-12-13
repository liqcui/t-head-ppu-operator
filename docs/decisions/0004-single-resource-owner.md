# ADR-0004 — 单一资源所有者：冲突时拒绝启动

- 状态：Accepted（2026-12）

## 背景

`alibabacloud.com/ppu` 同时是 ACK `ack-ppu-device-plugin`、官方 `t-head/ppu-scheduler-action` 生态、以及本工程的上报资源名。原插件 README 已明确警告：两者同跑会产生重复/冲突分配。

## 决策

设备插件组件在 Apply 之前执行**所有权探测**：

```
读 node.status.allocatable["alibabacloud.com/ppu"]
若存在且 > 0：
   查询该节点上所有以该资源为 limits 的 Pod 所属 DaemonSet
   若找到一个非本 Operator 管理的 DS（缺少 label app.kubernetes.io/managed-by=t-head-gpu-operator）
   → 不 Apply，status=Error{reason: DuplicateResourceOwner}
   → 发 Warning Event，phase=Error，需人工处置
```

探测只在**首次 Apply** 与**策略变更**时执行；稳态下不重复探测（避免与自身冲突）。

## 理由

两个上报者 → kubelet 的 `allocatable` 变成两者之和 → 调度器按虚高数量分配 → 部分 Pod 拿到不存在的卡 → 运行时报错。这类故障发生在业务侧，排查成本极高。

「拒绝启动 + 明确 reason」把问题前移到部署时刻，且不破坏已有组件（我们不删别人的 DS）。

## 代价

- 迁移时必须人工先 `kubectl delete ds ack-ppu-device-plugin`，Operator 不会自动接管。这是有意的：自动删除第三方工作负载风险更高。
- 检测逻辑依赖 Pod 反查，在无 Pod 使用该资源时可能漏判。此时退化为「按 DS 名匹配」的启发式（`ack-ppu-device-plugin`、`ppu-device-plugin`）。

## 相关

- 原插件 README「CubeStack integration priority」章节
- [0004-lifecycle-state-machine.md §5.2](../architecture/0004-lifecycle-state-machine.md)
