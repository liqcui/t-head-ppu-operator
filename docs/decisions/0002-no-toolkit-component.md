# ADR-0002 — 不提供 toolkit 组件

- 状态：Accepted（2026-12）

## 背景

NVIDIA/ROCm GPU Operator 都有容器运行时注入组件（`nvidia-container-toolkit`、`rocm-container-toolkit`），负责改写 OCI spec、注入驱动库、设置环境变量。照着对标物做，似乎也应该有一个。

## 决策

`PPUClusterPolicy` **不包含** toolkit 字段，也不实现任何 runtime hook。

## 理由

平头哥的设备可用性只依赖两件事：

1. `Allocate` 返回的 `DeviceSpec` 让 kubelet 把 `/dev/alixpu_ppu<N>` 挂进容器；
2. 业务镜像自带 SAIL SDK（`/usr/local/PPU_SDK`）。

没有 runtime hook，因此：

- 不改 `containerd` 配置，不重启 containerd；
- 不需要 `RuntimeClass`；
- 不引入 `libnvidia-container` 之类需要版本配对的组件。

提供一个空实现的 toolkit 组件，会让人误以为「漏配了就会失败」，并在排障时浪费时间。

## 兼容性

若未来平头哥引入容器运行时 hook（例如为了软切分注入配额变量），应新增组件 `runtimeHook` 而不是复用 `toolkit` 这个名字——名字要反映机制，不反映对标物。

## 相关

- [0002-principles.md §3](../architecture/0002-principles.md)
- [ADR-0004 单一资源所有者](0004-single-resource-owner.md)
