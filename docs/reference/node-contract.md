# 节点与 Pod 契约（labels / annotations / conditions）

本文是 `t-head-gpu-operator` 对外暴露的 Kubernetes 元数据契约，供业务
调度器、监控、迁移脚本和官方 `thead-ppu` 回切流程使用。实现以
`internal/labeler`、`internal/topology`、`internal/agent`、`internal/exporter`
为准；本文与代码不一致时以代码为准并提 issue。

## 1. 资源模型

```yaml
resources:
  limits:
    alibabacloud.com/ppu: 1
```

- 资源名固定为 `alibabacloud.com/ppu`，与 ACK 官方插件和存量清单一致。
- 只支持整卡分配；一个容器请求 1 卡即独占一张卡。
- `status.capacity` 是节点硬件总卡数；`status.allocatable` 是 kubelet
  认可的可调度总卡数。**两者都不会因为某个 Pod 已调度而递减**。
- 实时剩余看 `ppu.alibabacloud.com/gpu.free` 或内置 exporter 的
  `ppu_devices_free`；不要用 `allocatable - 8` 判断。
- 卡不健康时，device plugin 会把它从 `ListAndWatch` 中移除，kubelet
  随之降低 `allocatable`；`capacity` 仍保留硬件总数。

## 2. 节点标签

前缀默认 `ppu.alibabacloud.com/`，可通过
`spec.labeler.labelPrefix` 修改。下表除“消费”外都由本 Operator 写入。

| 键 | 取值 | 写入者 | 语义 |
|---|---|---|---|
| `ppu.alibabacloud.com/device` | `true` | NFD `ppu-detection` | 节点存在 PCI class `0302`、vendor `1ded` 的 PPU |
| `ppu.alibabacloud.com/vendor` | `t-head` | NFD 规则 + labeler | 厂商分流；两处写同一个值 |
| `ppu.alibabacloud.com/gpu.installed` | `true`/`false` | labeler | 节点有可用 PPU 时为 `true`；**labeler 只在 PPU 节点运行，非 PPU 节点没有这个标签** |
| `ppu.alibabacloud.com/gpu.count` | `0`..`N` | labeler | 通过设备节点校验的可分配卡数 |
| `ppu.alibabacloud.com/gpu.allocated` | `0`..`N` | labeler | 本节点 Pod 的有效 `limits` 之和（init 容器取最大值，跳过 Succeeded/Failed） |
| `ppu.alibabacloud.com/gpu.free` | `0`..`N` | labeler | `gpu.count - gpu.allocated`，最小为 0 |
| `ppu.alibabacloud.com/gpu.ready` | `true`/`false` | driver watchdog | KMD 已加载、三个模块在位、设备节点存在、版本满足 `minVersion` |
| `ppu.alibabacloud.com/gpu.product` | `M890P`/`810E`/… | labeler | 产品名。优先 facts 文件，其次 `board-type`/`ppu-smi` |
| `ppu.alibabacloud.com/gpu.board` | `ZW-M890P` | labeler | 原始 board/model 名，便于与装机镜像对齐 |
| `ppu.alibabacloud.com/gpu.family` | `gpgpu2`/… | labeler | 产品族；facts 文件优先，其次内置映射 |
| `ppu.alibabacloud.com/gpu.memory` | `144GiB`/`96GB` | labeler | 单卡显存；facts 文件优先，否则由 `ppu-smi` 的 MiB 换算为 GiB |
| `ppu.alibabacloud.com/gpu.mode` | `passthrough`/`vfio`/`unbound` | labeler | PCI 绑定驱动：`alipci`/`alixpu` → `passthrough` |
| `ppu.alibabacloud.com/gpu.driver.major` | `2` | driver watchdog | KMD 主版本 |
| `ppu.alibabacloud.com/gpu.driver.minor` | `3` | driver watchdog | KMD 次版本 |
| `ppu.alibabacloud.com/gpu.driver.patch` | `1-r684ce111119` | driver watchdog | KMD 补丁串；是字符串，不保证纯数字 |

消费的节点标签（由 NFD 或装机镜像写入，Operator 只读）：

| 键 | 用途 |
|---|---|
| `thead.com/ppu.present` | 兼容 CubeStack 既有 NFD 规则，作为节点亲和候选 |
| `feature.node.kubernetes.io/pci-0302_1ded.present` | 精确的 PPU class/vendor 特征 |
| `feature.node.kubernetes.io/pci-1ded.present` | vendor 级特征；同厂商 NVMe 也会匹配，不能单独作为“有 PPU”的判据 |

推荐业务选择器：

```yaml
nodeSelector:
  ppu.alibabacloud.com/gpu.ready: "true"
```

或更宽松地使用 `ppu.alibabacloud.com/gpu.installed: "true"`。不要仅用
`feature.node.kubernetes.io/pci-1ded.present`，它会把只有 `1ded:3050`
NVMe 的节点也选进来。

> 兼容性说明：Operator 的节点亲和会 OR 上 `thead.com/ppu.present` 和
> `feature.node.kubernetes.io/pci-1ded.present`，用于兼容 CubeStack 既有的
> NFD 规则。因此，如果一个节点只有同厂商 NVMe，labeler 仍可能被调度上去并
> 写 `gpu.installed=false`；这只影响该边缘节点，不影响 `gpu.installed=true`
> 的业务选择器。要严格做到“labeler 只跑 PPU 节点”，可以只保留精确的
> `pci-0302_1ded.present` / `ppu.alibabacloud.com/device` 亲和。

## 3. 节点注解

### `ppu.alibabacloud.com/topology`

NUMA/PCIe 分组，JSON。写入者是 agent 的 topology 子系统；内容不变时不会
每 5 秒重写（`generatedAt` 除外）。

```json
{
  "version": 1,
  "generatedAt": "2026-12-13T00:00:00Z",
  "numaGroups": [
    {
      "numa": 0,
      "deviceIds": ["GPU-00000000-0000-0000-0000-000000000000"],
      "bdfs": ["0000:4d:00.0"]
    }
  ],
  "unverified": false,
  "note": "NUMA grouping from sysfs; ICN link quality requires ppu-smi topo and is not probed"
}
```

字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `version` | int | 目前为 `1` |
| `generatedAt` | RFC3339 | 生成时间 |
| `numaGroups[].numa` | int | NUMA node ID |
| `numaGroups[].deviceIds` | []string | 设备 UUID |
| `numaGroups[].bdfs` | []string | 8 位 domain 的 BDF，例如 `0000:4d:00.0` |
| `unverified` | bool | 至少一张卡没有 NUMA 映射时为 `true` |
| `note` | string | 已知限制；当前说明 ICN 链路质量未探测 |

这是**亲和性数据**，不是 ICN 拓扑发现；需要真实 ICN 质量时请在容器内运行
`ppu-smi topo`。

## 4. 节点条件

| 条件 | 状态 | Reason | 说明 |
|---|---|---|---|
| `PPUReady` | `True` | `PPUReady` | device plugin 已注册，且上报卡数与本地发现一致 |
| `PPUReady` | `False` | `DriverMissing` 等 | 驱动/设备节点/SDK 前置检查失败，message 给出首个失败项 |

- 由节点侧 agent 写入，默认每 30 秒最多刷新一次。
- 卸载 Operator 后条件不会再更新；回切官方插件时可以删除该条件（见 §7）。
- `gpu.ready` 标签与 `PPUReady=True` 不是同一个东西：前者是驱动 watchdog
  的标签，后者是节点 condition；通常同时为真。

## 5. Pod 内契约

device plugin 的 `Allocate` 会为每个容器返回：

| 内容 | 说明 |
|---|---|
| `/dev/alixpu` | 控制节点 |
| `/dev/alixpu_ctl` | 控制节点 |
| `/dev/alixpu_ppu<N>` | 本次分配的卡；`N` 是 `ppu-smi` 的卡索引 |
| `PPU_VISIBLE_DEVICES` | 默认样例经 `allocateEnv` 注入，逗号分隔的卡索引，例如 `4` 或 `3,4` |
| `PPU_DEVICE_UUIDS` | 默认样例经 `allocateEnv` 注入，逗号分隔的 UUID，顺序与索引一致 |

- 注入变量由 `spec.devicePlugin.allocateEnv` 控制，模板支持 `{INDICES}` 和
  `{UUIDS}`；把 `allocateEnv` 设为空可以关闭注入。
- 一个 Pod 的多个容器可以各请求 1 卡，互不重复；已验证同一 Pod 两个容器
  分别拿到不同卡。
- 官方旧插件（`thead-ppu/ppu-device-plugin:v1.4.0`）只挂载
  `/dev/alixpu_ppu<N>`，实测**不注入** `PPU_VISIBLE_DEVICES` /
  `PPU_DEVICE_UUIDS`。从官方插件迁移到本 Operator 时，依赖这些环境变量的
  业务代码会开始看到新变量；反向回切时要确认业务不依赖它们。

## 6. 指标标签

内置 exporter（`:9402`）和官方 exporter（`:9400`）都使用 ACK/DCGM 风格
标签。内置 exporter 的标签集合：

设备级：`gpu`、`UUID`、`pci_bus_id`（8 位大写 domain）、`pci_bus_id_short`、
`device`（`nvidia<N>`）、`modelName`、`hostname`、`NodeName`、`node`、
`node_name`、`DriverVersion`、`gpu_index`、`PodSource`、`__scope__`、
`pod_source`、`SupportDCGM`。

节点级：`gpu=""`、`UUID=""`、`pci_bus_id=""`、`device=""`、`modelName=""`、
`hostname`、`NodeName`、`node`、`node_name`、`PodSource`、`__scope__="node"`、
`pod_source`。

分配相关指标：

| 指标 | 语义 |
|---|---|
| `allocated_num_devices` | 本节点 Pod 已请求的卡数 |
| `ppu_devices_free` | `allocatable - allocated` |
| `DCGM_CUSTOM_ALLOCATE_MODE` | `0` 无分配、`1` 独占；当前不支持共享，`2` 不会出现 |
| `DCGM_CUSTOM_DEV_FB_ALLOCATED` | 显存 used/total 比例（0..1），不是按 Pod 的分配量 |

> 同时启用内置和官方 exporter 时，两边都会输出 `DCGM_FI_DEV_*`，Prometheus
> 会为 8 张卡存 16 条序列。查询/面板请加 `job` 过滤，或把其中一个 exporter
> 的 `state` 设为 `disabled`。

## 7. 回切官方 `thead-ppu`

完整切换与清理步骤见
[`docs/deployment.md`](../deployment.md) 的“切回官方 thead-ppu”一节。要点：

1. 删除 `PPUClusterPolicy`，让 finalizer 清理 Operator 组件和
   `ppu-detection` NodeFeatureRule。
2. 删除 `thead-operator` namespace、CRD、`ppu-agent`/`ppu-operator`
   ClusterRole/Binding；保留 `thead-ppu` 的 `ppu-device-plugin` RBAC。
3. 去掉旧 DaemonSet 上的 `ppu-operator-disabled` nodeSelector。
4. 清理 Operator 写在节点上的 `ppu.alibabacloud.com/*` 标签、
   `ppu.alibabacloud.com/topology` 注解和 `PPUReady` condition。
5. 验证旧插件 `1/1`、`capacity=8`、`allocatable=8`，并用 1 卡 Pod 做一次
   分配验证。

回切后，旧插件不会维护 `gpu.allocated`/`gpu.free`，也不写
`PPUReady`；监控应改用旧 exporter 的指标或直接看 `Allocated resources`。
