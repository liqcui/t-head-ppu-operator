# ADR-0003 — 节点面单二进制、多子系统

- 状态：Accepted（2026-12）

## 背景

原仓库三个二进制/三种部署形态：`ppu-device-plugin`、`ppu-exporter`、`--label-only` 的 labeler。Operator 化之后，可以继续保持三个 DaemonSet（对齐 NVIDIA 的分离式组件），也可以合并。

## 决策

一个 `agent` 二进制，`--mode` 选择子系统；默认部署形态是**两张 DaemonSet**：

- `ppu-agent`（PPU 节点，`--mode=all`）：发现 + 设备插件 + 指标 + 拓扑
- `ppu-labeler`（仅 PPU 节点，`--mode=labeler`）：只打标签

## 理由

1. **同一份发现快照**。device plugin、exporter、labeler 若各自扫一遍 `/dev` 与 `/proc`，三处数字会漂移（尤其在插卡瞬间）。合并后用一次 `Discover()` 结果。
2. **强制的启动顺序**。preflight 失败 → 不注册设备插件，这在进程内是 `if` 语句；拆成三个 Pod 只能靠标签弱约束。
3. **离线分发成本**。一个镜像 = 一次传输；`distroless/cc` 基础镜像约 20MB，合并后仍然很小。
4. **为什么 labeler 还是要单独一张 DS**：它只跑在 **PPU 节点**；没有 PPU 的节点不运行 labeler，`gpu.installed=true` 选择器仍然精确。

## 代价

- 单进程内爆炸半径。缓解：每个子系统在独立 goroutine 中 `recover()`，失败只影响自己，并把错误写进 `/metrics` 的 `ppu_agent_subsystem_last_error`。
- 不能单独升级 exporter。缓解：本工程所有组件同版本发布，本来也不该单独升级。
- 镜像必须有 `ppu-smi` 才能做深度健康检查。缓解：默认不依赖，`--sdk-path` 显式给出才挂载。

## 被否决

| 方案 | 原因 |
|---|---|
| 三个独立二进制、三张 DS | 发现逻辑三份，数字漂移；离线分发三份 |
| 一个二进制 + 一张 DS 跑所有节点 | 设备插件在无卡节点注册空资源，会污染 `allocatable`，且 kubelet 会对每个节点建 socket |
