# 0005 — 与 NVIDIA / ROCm GPU Operator 的对比

> 对比目的不是「谁更好」，而是**哪些设计可以借、哪些必须不同**。三家的前提条件不同，照抄会出事。

## 1. 组件对比

| 能力 | NVIDIA GPU Operator | ROCm GPU Operator | 本工程 | 说明 |
|---|---|---|---|---|
| 声明式入口 | `ClusterPolicy`（集群级单例） | `DeviceConfig`（集群级单例） | `PPUClusterPolicy` | 借 NVIDIA 的组件枚举 + 无障碍默认值 |
| 驱动安装 | ✅ 容器化驱动 DS，DKMS | ✅ driver-installer DS | ⚠️ 仅校验（`mode: managed` 可选） | 前提不同：平头哥驱动由装机镜像管 |
| 容器运行时注入 | ✅ nvidia-container-toolkit 改 OCI | ✅ 同 | ❌ 不需要 | 平头哥无 runtime hook，靠 DeviceSpec |
| 设备插件 | ✅ | ✅ | ✅ | 资源名沿用官方 `alibabacloud.com/ppu` |
| 节点打标 | GFD（独立 DS） | node-labeller | labeler（同二进制多模式） | 借鉴 GFD 的「全节点写，含 false」 |
| 指标 | DCGM Exporter | device-metrics-exporter | 自研 exporter，DCGM 兼容命名 | 目标是复用现成面板 |
| 特征发现 | NFD + NodeFeatureRule | NFD | NFD + NodeFeatureRule | 一致 |
| 分区 | MIG Manager | 无 | 未实现（M890 无硬件 MIG） | 预留字段 |
| 验证 | operator-validator + cuda-validator | test-runner | validator Job | 借鉴「部署后真起 Pod 验证」 |
| 状态机粒度 | `state: ready/notReady` + `conditions` | `status.phase` + 组件状态 | 四态（含 `Blocked`/`Error`） | 多一层用于区分「谁先坏」 |
| 配置载体 | Helm values | Helm values | 内嵌模板 + SSA | 不引入 Helm 依赖 |

## 2. 三个关键差异的原理

### 2.1 为什么不需要 toolkit

NVIDIA 的设备隔离链路有四段：

```
kubelet → device plugin 返回 DeviceSpec
       → CRI 传给 containerd
       → nvidia-container-runtime 读 DeviceSpec + 环境变量
       → 调 libnvidia-container 注入驱动库 + 设备节点 + capabilities
```

平头哥只有前两段，设备节点注入后容器就能用（SDK 在业务镜像里）。少了 runtime hook，意味着：

- 不需要改 `/etc/containerd/config.toml`，不需要重启 containerd（离线集群里这是最危险的操作之一）；
- 不需要 `RuntimeClass`；
- 不会出现「`nvidia-container-cli` 版本与驱动不匹配导致容器起不来」这类故障。

所以本工程**没有** toolkit 组件。保留一个空组件只会让人怀疑「是不是漏配了」。

### 2.2 为什么 driver 是校验器

NVIDIA 的驱动安装组件之所以成立，是因为它控制驱动来源与版本矩阵（driver 版本 ↔ CUDA 版本 ↔ GPU 型号，官方有兼容表）。平头哥的驱动来源是装机镜像，版本与内核强绑定，Operator 无法也不应该介入。

强行做「容器化装 KMD」的代价：
- 需要每台机器上有匹配的 `linux-headers`（离线场景要额外分发）；
- `alipci`/`alixpu`/`alixpu_peermem` 三模块必须同版本加载，失败中断会留下半加载状态；
- 与装机镜像形成双所有者。

收益（自愈驱动）在离线场景几乎用不到——驱动不会「自己坏」，坏了通常要重启。

### 2.3 为什么多一个 `Blocked`

NVIDIA 的 ClusterPolicy 顶层只有 `ready/notReady`。真实故障里，`notReady` 可能意味着：

- driver 没装好 → 后面全废；
- device plugin 镜像拉不下来 → driver 是好的；
- MIG manager 配置错误 → 卡能分配但分区不对。

三者处置完全不同，但顶层状态相同，排障必须逐个 `kubectl get ds -n gpu-operator`。加一个 `Blocked`（依赖未满足，未 Apply）+ 固定 `reason` 枚举，能把「第一个坏的组件」直接读出来。成本是一个字符串字段，收益是排障时间。

## 3. 从 ROCm 借的两点

1. **组件清单极简**：ROCm operator 只有 7 个组件，没有 NVIDIA 的 15 个。本工程保持 7 个，避免「组件爆炸」。
2. **单二进制思路**：ROCm 的 `device-plugin`、`node-labeller`、`metrics-exporter` 共享一套设备发现代码（`internal/device`）。本工程采用同样结构（`internal/ppu` 是唯一事实源），但更进一步合并成一个进程。

## 4. 明确不借的

| 做法 | 为什么不要 |
|---|---|
| Operator 内置 Helm 渲染三方 chart | 离线环境无 chart 仓库；且 NFD 清单可内嵌 |
| `ClusterPolicy` 用 `state: ignored` 表达「不管理」但仍在 status 里报 notReady | 会让 `phase` 永远不 Ready。本工程 `Ignored` 不计入聚合 |
| 用 Pod 就绪数判断组件就绪 | 滚动更新期间误报。本工程加 `observedGeneration` |
| 把 validator 做成常驻 DS | 浪费资源且会周期性起测试 Pod。改为版本变更时触发的 Job |
