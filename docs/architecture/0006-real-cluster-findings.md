# 0006 — 真实集群校准（cluster-c / worker02）

> 状态：已采集（2026-12-13）。所有结论来自只读探测，未修改节点。

## 1. 环境

| 项 | 值 |
|---|---|
| 集群 | `<cluster>`，3 master + 2 worker，K8s v1.35.8，containerd 2.3.5 |
| 节点 | `worker-node` / `<node-ip>` / Ubuntu 24.04.5 / kernel 6.8.0-139 |
| 编排器 | `<installer-container>` 容器 |
| NFD | `nfd-operator/node-feature-discovery-worker`（NFD operator 安装） |
| 既有 PPU 插件 | `thead-ppu/ppu-device-plugin`、`thead-ppu/ppu-exporter` |

## 2. 硬件事实

### 2.1 PCI

```text
4d:00.0 3D controller [0302]: Alibaba [1ded:6005]   -> PPU
4f:00.0 3D controller [0302]: Alibaba [1ded:6005]   -> PPU
55:00.0 Non-Volatile memory [0108]: Alibaba [1ded:3050] -> NVMe
81:00.0 3D controller [0302]: Alibaba [1ded:6005]   -> PPU
...
8 张 PPU + 4 个 NVMe 控制器，同一 vendor 0x1ded。
```

**结论**：只按 vendor 过滤会把 4 个 NVMe 控制器当成 PPU（12 张卡）。必须按
PCI base class `03` 或 device ID `0x6005` 过滤。见 `internal/ppu/sysfs.go` 的
`isPPUFunction`。

### 2.2 驱动与模块

```text
alipci          2.3.1-r684ce111119
alixpu          2.3.1-r684ce111119
alixpu_peermem  1.1.0
```

三个模块都存在且带 version。`MissingModules` 现在区分“模块不存在”与
“模块存在但无 version 属性”。

### 2.3 procfs

`/proc/driver/alixpu/ppus/<BDF>/information` 的真实键：

```text
Model:           ZW-M890P
PPU UUID:        GPU-11d42308-4740-0b08-0000-000000000000
Bus Location:    0000:4d:00.0
Device Minor:    8
PPU Firmware:    1.2.0-re0614070317
```

**结论**：原实现只匹配 `uuid` 和 `pci bus id`，漏掉了真实的
`PPU UUID` 与 `Bus Location`。已补 `"ppu uuid"` 和 `"bus location"`。
真实输出没有 `Device Major`，所以 `resolveDevNode` 增加
“按 rdev minor 验证”的路径。

### 2.4 /dev

```text
crw-rw-rw-  /dev/alixpu       236,0
crw-rw-rw-  /dev/alixpu_ctl   234,0
crw-rw-rw-  /dev/alixpu_ppu0  236,1
...
crw-rw-rw-  /dev/alixpu_ppu7  236,8
crw-rw-rw-  /dev/alixpu_sep   511,0
drwxr-xr-x  /dev/alixpu-caps
drwxr-xr-x  /dev/alixpu-caps-imex-channels
```

**结论**：`/dev/alixpu_ppu<N>` 的 suffix 是 `minor-1`，Rdev minor 与驱动
`Device Minor` 相等。`alixpu_sep`/`alixpu-caps` 不注入（与上游一致）。
`/etc/ppu` **不存在**，所以 driver/devicePlugin 的 hostPath 必须是
`DirectoryOrCreate`，否则 Pod 起不来。

### 2.5 ppu-smi

`/opt/PPU_SDK/bin/ppu-smi` v1.31。可用的基础字段：

```text
index,name,architecture,uuid,minor_number,pci.bus_id
```

可用指标/健康字段：

```text
memory.total,memory.used,memory.free,
utilization.ppu,utilization.memory,
temperature.ppu,temperature.memory,
power.draw,clocks.current.cu,clocks.current.memory,
ecc.errors.uncorrected.volatile.dram,
ecc.errors.uncorrected.aggregate.dram,
retired_pages.pending,remapped_rows.failure,
xid.correctable.ppu_reset,
xid.correctable.os_reboot,
xid.correctable.cold_reboot
```

**结论**：原实现请求的 `ecc.volatile.uncorrected.aggregate.total` 等字段
不存在，`ppu-smi` 会整条查询报错，导致 SMI 增强永远静默失效。已改为上述
真实字段，并保留 base 降级。

`pci.bus_id` 输出为 8 位 domain（`00000000:ED:00.0`），sysfs 为 4 位
（`0000:4d:00.0`）；`normalizeBDF` 统一到 4 位小写。

### 2.6 显存/NUMA

- 显存：147456 MiB = **144 GiB**。
- NUMA：卡分布在 0/2/4/6，每组 2 张；`numactl --hardware` 显示 8 个 NUMA 节点。
- 产品：`ZW-M890P`，架构 `Beethoven`，Compute Capability 8.9，MIG `Disabled`。

## 3. 集群事实

### 3.1 NFD

```text
DS:      nfd-operator/node-feature-discovery-worker
Config:  nfd-operator/node-feature-discovery-worker-conf (nfd-worker.conf: "null")
Rule:    thead-ppu-presence -> thead.com/ppu.present=true
Labels:  feature.node.kubernetes.io/pci-0302_1ded.present=true
         thead.com/ppu.present=true
         board-type=ZW-M890P
```

**结论**：NFD 命名空间是 `nfd-operator`，worker 名是
`node-feature-discovery-worker`；原实现的 `nfd-worker`/`node-feature-discovery`
fallback 找不到它。已补。ConfigMap 不能跨命名空间挂载，所以本 Operator
只创建 `NodeFeatureRule`，不再写一个没人消费的 worker ConfigMap。

### 3.2 既有 PPU 插件

```text
thead-ppu/ppu-device-plugin  -> alibabacloud.com/ppu: 8
thead-ppu/ppu-exporter       -> 9400
```

迁移时必须先 scale 到 0；否则两个插件同时上报同一个扩展资源。Operator 的
`DuplicateResourceOwner` 检测会匹配 DaemonSet 名和镜像名，置 `phase=Error`。

### 3.3 节点资源

```json
{"alibabacloud.com/ppu":"8","cpu":"254400m","memory":"1504458280Ki"}
```

## 4. 已修正的实现假设

| 假设 | 真实情况 | 修正 |
|---|---|---|
| vendor 1ded 都是 PPU | 还有 4 个 NVMe | 按 class `03`/device `6005` 过滤 |
| procfs 键是 `uuid`/`pci bus id` | 真实是 `PPU UUID`/`Bus Location` | 补键名 |
| `Device Major` 存在 | 不存在 | 按 rdev minor 验证 |
| SMI 字段 `ecc.volatile...` | 真实是 `ecc.errors.uncorrected...` | 重写字段与解析 |
| NFD 在 `node-feature-discovery` | `nfd-operator` | 补命名空间/名称 |
| NFD ConfigMap 写 operator ns 即可 | 不能跨命名空间 | 只创建 NodeFeatureRule |
| `/etc/ppu` 一定存在 | 不存在 | `DirectoryOrCreate` |
| agent 可以 `scratch` | `ppu-smi` 需要 glibc | 改 `distroless/cc` |
| 单 label nodeSelector 够用 | 集群有多种 NFD 标签 | 改 nodeAffinity OR |
| 状态每 30s 无条件更新 | 造成 API churn | 去抖 + 保留 UpdatedAt |

## 5. 验证命令

```bash
# 容器 c 内
kubectl get node worker-node -o json | jq .status.allocatable
kubectl -n thead-ppu get ds,ppu-device-plugin -o wide

# 节点上
lspci -nn | grep 1ded
for d in /sys/bus/pci/devices/*; do [ "$(cat $d/vendor)" = "0x1ded" ] && echo $d; done
cat /proc/driver/alixpu/ppus/*/information
/opt/PPU_SDK/bin/ppu-smi -L
/opt/PPU_SDK/bin/ppu-smi --query-ppu=index,uuid,minor_number,pci.bus_id,memory.total,utilization.ppu,temperature.ppu --format=csv,noheader,nounits
```

## 6. 切换验证结果

2026-12-13 已在参考集群完成切换：

- 新 operator 部署在 `thead-operator` 命名空间；`phase=Ready`，8 个组件全部 `Ready`。
- `ppu-agent` 注册 `alibabacloud.com/ppu`，节点 `allocatable=8`；旧 `thead-ppu` 插件
  DaemonSet 已缩容到 0，旧 `ppu.sock` 已消失，只剩
  `alibabacloud-com-ppu-device-plugin.sock`。
- labeler 只调度到 PPU 节点（worker02），master 节点不再运行 labeler。
- `ppu-driver-installer` 以 `mode: auto` 运行，检测到宿主已加载
  `2.3.1-r684ce111119`，直接复用（pre-install 路径）。
- validator Job 申请到 1 张卡，容器内可见
  `/dev/alixpu`、`/dev/alixpu_ctl`、`/dev/alixpu_ppu1`，Job `Complete`。
- 切换过程中修复的真实 bug：labeler 在无 PPU 节点挂载 `/proc/driver/alixpu` 失败、
  common resources 覆盖 validator 的 GPU limit、Job 不可变导致 `ApplyFailed`。

## 7. 剩余风险 / 未做

- **无驱动节点未实测**：参考集群所有 PPU 节点都已安装 KMD；`auto/managed` 的安装分支
  只做了单测与渲染验证。真实安装需要 vendor installer 镜像/脚本，并匹配内核 headers。
- **MIG/软切分**：M890P 无硬件 MIG；`spec.mig` 未实现。
- **DRA/CDI**：平头哥无 runtime hook；不实现。
- **NFD 版本矩阵**：`pci.device` 的 class 值可能是 4 位或 6 位；规则同时
  接受 `0302`/`030200`。若未来 NFD 改成别的格式，需要更新规则。
- **`ppu-smi` 版本矩阵**：字段名按 v1.31 实现；更老 SDK 会走 base 降级，
  但指标列会缺失。
